package kiro

import (
	"bytes"
	"encoding/json"
	"maps"
	"reflect"
	"strings"
	"testing"

	"github.com/AkkunYo/kiro4cpa-plugin/internal/config"
	"github.com/AkkunYo/kiro4cpa-plugin/internal/hostapi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const cacheConfig = "native_cache_model: claude-opus-5.5\n"
const markedRequest = `{
 "model":"claude-opus-5-5",
 "tools":[{"name":"Read","input_schema":{"type":"object"},"cache_control":{"type":"ephemeral"}}],
 "system":[{"type":"text","text":"stable","cache_control":{"type":"ephemeral","ttl":"1h"}}],
 "messages":[
  {"role":"user","content":[{"type":"text","text":"start","cache_control":{"type":"ephemeral"}}]},
  {"role":"assistant","content":[{"type":"tool_use","id":"a","name":"OldTool","input":{}}]},
  {"role":"user","content":[{"type":"tool_result","tool_use_id":"a","content":"ok","cache_control":{"type":"ephemeral","ttl":"5m"}}]}
 ]}`

func cacheSettings(t *testing.T, yaml string) {
	t.Helper()
	t.Cleanup(func() { _ = config.UpdateFromYAML([]byte("{}")) })
	callHandler[registration](t, pluginabi.MethodPluginReconfigure, map[string]any{"config_yaml": []byte(yaml)})
}

func cacheWire(t *testing.T, body string) []byte {
	t.Helper()
	c, err := convertClaudeRequest([]byte(body), Credential{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	c.Payload.ConversationState.ConversationID = "session"
	c.Payload.ConversationState.AgentContinuationID = "call"
	w, err := json.Marshal(c.Payload)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func TestNativeCacheScopes(t *testing.T) {
	for _, tc := range []struct{ name, cfg, model string }{
		{"off", "{}", "claude-opus-5-5"},
		{"other Kiro model", cacheConfig, "claude-sonnet-4-5"},
		{"no wildcard", "native_cache_model: '*'", "claude-opus-5-5"},
		{"other domain", cacheConfig + "api_domain: amazonaws", "claude-opus-5-5"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cacheSettings(t, tc.cfg)
			body := strings.Replace(markedRequest, "claude-opus-5-5", tc.model, 1)
			if w := cacheWire(t, body); bytes.Contains(w, []byte("cachePoint")) || bytes.Contains(w, []byte("cache_control")) {
				t.Fatalf("out of scope: %s", w)
			}
		})
	}
}

func TestNativeCacheWireAndUsage(t *testing.T) {
	cacheSettings(t, cacheConfig)
	for _, tc := range []struct {
		name, meta          string
		wantRead, wantWrite int
		reported            bool
	}{
		{"credits only", `{"stopReason":"END_TURN"}`, 0, 0, false},
		{"explicit zero", `{"tokenUsage":{"cacheReadInputTokens":0,"cacheWriteInputTokens":0}}`, 0, 0, true},
		{"reported counts fixture", usageFixture, 5, 3, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			frames := kiroBody(
				eventFrame("assistantResponseEvent", `{"content":"OK"}`),
				eventFrame("metadataEvent", tc.meta),
				eventFrame("contextUsageEvent", `{"contextUsagePercentage":1.25}`),
				eventFrame("meteringEvent", `{"unit":"credit","usage":0.04}`))
			seen := stubHTTP(t, func(hostapi.HTTPRequest) (*hostapi.HTTPResponse, error) {
				return &hostapi.HTTPResponse{StatusCode: 200, Body: frames}, nil
			})
			out := callHandler[pluginapi.ExecutorResponse](t, pluginabi.MethodExecutorExecute, execRequest(markedRequest))
			var msg struct {
				Usage map[string]int `json:"usage"`
			}
			if err := json.Unmarshal(out.Payload, &msg); err != nil || msg.Usage == nil {
				t.Fatalf("missing usage: %v", err)
			}
			r, rok := msg.Usage["cache_read_input_tokens"]
			w, wok := msg.Usage["cache_creation_input_tokens"]
			if r != tc.wantRead || w != tc.wantWrite || rok != tc.reported || wok != tc.reported {
				t.Fatalf("incorrect usage: %v", msg.Usage)
			}
			if len(*seen) != 1 {
				t.Fatalf("unexpected sends: %d", len(*seen))
			}
			wire := (*seen)[0].Body
			if bytes.Count(wire, []byte(`"cachePoint":{"type":"default"}`)) != 4 || bytes.Contains(wire, []byte("cache_control")) || bytes.Contains(wire, []byte(`"ttl"`)) {
				t.Fatalf("unexpected cache format: %s", wire)
			}
			var p kiroPayload
			if err := json.Unmarshal(wire, &p); err != nil {
				t.Fatal(err)
			}
			st := p.ConversationState
			cur := st.CurrentMessage.UserInputMessage
			if st.History[0].UserInputMessage.CachePoint == nil || st.History[2].UserInputMessage.CachePoint == nil || cur.CachePoint == nil {
				t.Fatal("wrong message boundaries")
			}
			tools := cur.UserInputMessageContext.Tools
			if len(tools) != 3 || tools[0].ToolSpecification.Name != "Read" || tools[1].ToolSpecification != nil || tools[1].CachePoint == nil || tools[2].ToolSpecification.Name != "OldTool" {
				t.Fatalf("incorrect tool union: %s", wire)
			}
			checkNativeCacheStream(t, frames, p, msg.Usage)
		})
	}
}

// Exercise the host streaming callbacks, not just the SSE formatter. Fragments
// split both the EventStream prelude and the final metering frame's checksum.
func checkNativeCacheStream(t *testing.T, frames []byte, buffered kiroPayload, usage map[string]int) {
	t.Helper()
	s := stubStream(t, &streamStub{status: 200, reads: []hostapi.StreamChunk{
		{Payload: frames[:3]}, {Payload: frames[3 : len(frames)-1]}, {Payload: frames[len(frames)-1:], Done: true},
	}})
	open := hostHTTPDoStream
	var requests [][]byte
	hostHTTPDoStream = func(r hostapi.HTTPRequest) (*hostapi.HTTPStreamResponse, error) {
		requests = append(requests, r.Body)
		return open(r)
	}
	if !streamCall(t, markedRequest).OK {
		t.Fatal("stream did not open")
	}
	if msg := waitClosed(t, s); msg != "" {
		t.Fatalf("stream failed: %s", msg)
	}
	if len(requests) != 1 {
		t.Fatalf("expected one stream request, got %d", len(requests))
	}
	var streamed kiroPayload
	if err := json.Unmarshal(requests[0], &streamed); err != nil {
		t.Fatal(err)
	}
	streamed.ConversationState.ConversationID = buffered.ConversationState.ConversationID
	streamed.ConversationState.AgentContinuationID = buffered.ConversationState.AgentContinuationID
	if !reflect.DeepEqual(streamed, buffered) {
		t.Fatal("stream and buffered wire requests differ beyond the generated IDs")
	}
	deltas := 0
	for _, line := range s.emitted {
		raw, ok := strings.CutPrefix(line, "data: ")
		if !ok {
			continue
		}
		var event struct {
			Type  string         `json:"type"`
			Usage map[string]int `json:"usage"`
		}
		if err := json.Unmarshal([]byte(raw), &event); err != nil {
			t.Fatal(err)
		}
		if event.Type == "message_delta" {
			deltas++
			if !maps.Equal(event.Usage, usage) {
				t.Fatalf("stream usage %v, buffered %v", event.Usage, usage)
			}
		}
	}
	if deltas != 1 {
		t.Fatalf("expected exactly one final usage delta, got %d", deltas)
	}
}

func TestNativeCacheDoesNotBroadenBoundary(t *testing.T) {
	cacheSettings(t, cacheConfig)
	const user = `{"role":"user","content":[{"type":"text","text":"q","cache_control":{"type":"ephemeral"}}]}`
	const next = `,{"role":"assistant","content":"a"},`
	for _, msgs := range []string{
		user + `,{"role":"user","content":"dynamic"}`,
		strings.Replace(user, `}]`, `},{"type":"text","text":"dynamic"}]`, 1),
		strings.Replace(user, `"ephemeral"`, `"permanent"`, 1),
		strings.Replace(user, `"ephemeral"`, `"ephemeral","ttl":"1d"`, 1),
		strings.Replace(user, `"q"`, `" "`, 1),
		`{"role":"user","content":[{"type":"tool_result","tool_use_id":"missing","cache_control":{"type":"ephemeral"}}]}`,
	} {
		if w := cacheWire(t, `{"model":"claude-opus-5.5","messages":[`+msgs+`]}`); bytes.Contains(w, []byte(`"cachePoint"`)) {
			t.Fatalf("unexpected boundary: %s", w)
		}
	}
	chain := user + next + user + next + user
	w := cacheWire(t, `{"model":"claude-opus-5.5","messages":[`+chain+`]}`)
	var p kiroPayload
	if err := json.Unmarshal(w, &p); err != nil {
		t.Fatal(err)
	}
	if bytes.Count(w, []byte(`"cachePoint"`)) != 2 || p.ConversationState.History[0].UserInputMessage.CachePoint != nil {
		t.Fatal("keep only two newest marked user boundaries")
	}
	cacheSettings(t, "{}")
	if bytes.Contains(cacheWire(t, markedRequest), []byte(`"cachePoint"`)) {
		t.Fatal("reconfigure did not disable native points")
	}
}

func TestNativeCacheToolDescriptionScope(t *testing.T) {
	for _, tc := range []struct{ name, cfg, hint, description, want string }{
		{"disabled", "{}", `,"cache_control":{"type":"ephemeral"}`, "", ""},
		{"no tool mark", cacheConfig, "", "", ""},
		{"missing", cacheConfig, `,"cache_control":{"type":"ephemeral"}`, "", "Read"},
		{"blank", cacheConfig, `,"cache_control":{"type":"ephemeral"}`, " ", "Read"},
		{"preserve", cacheConfig, `,"cache_control":{"type":"ephemeral"}`, "Read a file", "Read a file"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cacheSettings(t, tc.cfg)
			body := `{"model":"claude-opus-5.5","tools":[{"name":"Read","description":"` + tc.description + `"` + tc.hint + `}],"messages":[{"role":"user","content":"ok"}]}`
			var p kiroPayload
			if err := json.Unmarshal(cacheWire(t, body), &p); err != nil {
				t.Fatal(err)
			}
			got := p.ConversationState.CurrentMessage.UserInputMessage.UserInputMessageContext.Tools[0].ToolSpecification.Description
			if got != tc.want {
				t.Fatalf("description %q, want %q", got, tc.want)
			}
		})
	}
}
