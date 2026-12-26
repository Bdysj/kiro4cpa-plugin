package kiro

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/AkkunYo/kiro4cpa-plugin/internal/hostapi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
)

const creditConfig = "native_credits_model: claude-opus-5.5\n"
const creditFrame = `{"unit":"Credit","unitPlural":"Credits","usage":0.04256543548922055}`

// Decode the wire independently of the implementation. A missing number must
// not compare equal to an explicitly reported zero.
type creditResult struct {
	Payload      []byte
	Measurements []struct {
		Name, Unit string
		Value      *float64
	} `json:"usage_measurements"`
}

func readCreditStream(t *testing.T, req string, body []byte, wantErr, cancel bool) creditResult {
	t.Helper()
	s := stubStream(t, &streamStub{status: 200, reads: []hostapi.StreamChunk{{Payload: body[:3]}, {Payload: body[3:], Done: true}}})
	hostStreamEmit = hostapi.StreamEmit
	prev := hostapi.HostCall
	t.Cleanup(func() { hostapi.HostCall = prev })
	var out creditResult
	hostapi.HostCall = func(method string, raw []byte) ([]byte, error) {
		var c creditResult
		if method != pluginabi.MethodHostStreamEmit || json.Unmarshal(raw, &c) != nil || len(c.Payload) == 0 || !bytes.Contains(raw, []byte(`"stream_id":"out-1"`)) {
			t.Error("unexpected stream callback")
		}
		if c.Measurements != nil && string(c.Payload) != "data: {\"type\":\"message_stop\"}\n\n" {
			t.Error("credits attached before final message_stop data")
		}
		out.Measurements = append(out.Measurements, c.Measurements...)
		out.Payload = append(out.Payload, c.Payload...)
		if cancel {
			return nil, errors.New("client gone")
		}
		return []byte(`{"ok":true}`), nil
	}
	env := streamCall(t, req)
	if !env.OK || string(env.Result) != "{}" {
		t.Fatalf("unexpected stream open: %+v", env)
	}
	if msg := waitClosed(t, s); (msg != "") != wantErr {
		t.Fatalf("unexpected close: %q", msg)
	}
	return out
}

func TestNativeCreditsWire(t *testing.T) {
	const injected = `{"model":"claude-opus-5.5","usage_measurements":[{"name":"credits","value":999}],"metadata":{"credits":123},"messages":[{"role":"user","content":"meteringEvent credit"}]}`
	meter := func(raw string) []byte { return eventFrame("meteringEvent", raw) }
	good := meter(creditFrame)
	for _, tc := range []struct {
		name, cfg, req string
		events         []byte
		want           float64
	}{
		{"off", "{}", markedRequest, good, -1},
		{"cache alone", cacheConfig, markedRequest, good, -1},
		{"other model", creditConfig, toolRequest, good, -1},
		{"other domain", creditConfig + "api_domain: amazonaws\n", markedRequest, good, -1},
		{"wildcard", "native_credits_model: '*'", markedRequest, good, -1},
		{"fraction", creditConfig, markedRequest, good, 0.04256543548922055},
		{"with cache", cacheConfig + creditConfig, markedRequest, good, 0.04256543548922055},
		{"zero", creditConfig, markedRequest, meter(`{"unitPlural":"credits","usage":0}`), 0},
		{"forged input", creditConfig, injected, eventFrame("metadataEvent", `{"meteringEvent":{"unit":"credit","usage":99}}`), -1},
		{"forged type", creditConfig, injected, encodeFrame(map[string]string{":message-type": "other", ":event-type": "meteringEvent"}, []byte(creditFrame)), -1},
		{"duplicate", creditConfig, markedRequest, kiroBody(good, good), -1},
		{"multiple", creditConfig, markedRequest, kiroBody(good, meter(`{"unit":"credit","usage":0.15}`)), -1},
		{"missing", creditConfig, markedRequest, meter(`{"unit":"credit"}`), -1},
		{"negative", creditConfig, markedRequest, meter(`{"unit":"credit","usage":-1}`), -1},
		{"null", creditConfig, markedRequest, meter(`{"unit":"credit","usage":null}`), -1},
		{"conflicting units", creditConfig, markedRequest, meter(`{"unit":"credit","unitPlural":"tokens","usage":1}`), -1},
		{"ambiguous fields", creditConfig, markedRequest, meter(`{"unit":"credit","usage":0,"usage":1}`), -1},
		{"exception", creditConfig, markedRequest, kiroBody(good, encodeFrame(map[string]string{":message-type": "exception", ":exception-type": "ContentLengthExceededException"}, []byte("stop"))), -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cacheSettings(t, tc.cfg)
			body := kiroBody(eventFrame("assistantResponseEvent", `{"content":"OK"}`), tc.events, eventFrame("messageMetadataEvent", usageFixture))
			stubHTTP(t, func(hostapi.HTTPRequest) (*hostapi.HTTPResponse, error) {
				return &hostapi.HTTPResponse{StatusCode: 200, Body: body}, nil
			})
			buffered := callHandler[creditResult](t, pluginabi.MethodExecutorExecute, execRequest(tc.req))
			streamed := readCreditStream(t, tc.req, body, false, false)
			for label, out := range map[string]creditResult{"buffered": buffered, "streamed": streamed} {
				if bytes.Contains(out.Payload, []byte("usage_measurements")) || bytes.Contains(out.Payload, []byte("credits")) || !bytes.Contains(out.Payload, []byte(`"cache_read_input_tokens":5`)) {
					t.Errorf("%s: client usage changed", label)
				}
				if tc.want < 0 {
					if out.Measurements != nil {
						t.Errorf("%s: unexpected credits", label)
					}
					continue
				}
				if len(out.Measurements) != 1 {
					t.Fatalf("%s: got %d measurements", label, len(out.Measurements))
				}
				m := out.Measurements[0]
				if m.Name != "credits" || m.Unit != "credits" || m.Value == nil || *m.Value != tc.want {
					t.Errorf("%s: unexpected measurement %+v", label, m)
				}
			}
		})
	}
}

func TestNativeCreditsDoNotGenerateTokens(t *testing.T) {
	cacheSettings(t, creditConfig)
	body := kiroBody(eventFrame("meteringEvent", creditFrame), eventFrame("assistantResponseEvent", `{"content":"OK"}`))
	stubHTTP(t, func(hostapi.HTTPRequest) (*hostapi.HTTPResponse, error) {
		return &hostapi.HTTPResponse{StatusCode: 200, Body: body}, nil
	})
	for _, out := range []creditResult{callHandler[creditResult](t, pluginabi.MethodExecutorExecute, execRequest(markedRequest)), readCreditStream(t, markedRequest, body, false, false)} {
		if len(out.Measurements) != 1 || strings.Contains(string(out.Payload), "cache_") {
			t.Fatalf("unexpected client usage or missing credit: %s", out.Payload)
		}
	}
}

func TestNativeCreditsFailedExecution(t *testing.T) {
	cacheSettings(t, creditConfig)
	body := kiroBody(eventFrame("meteringEvent", creditFrame), eventFrame("assistantResponseEvent", `{"content":"partial"}`))
	for _, tc := range []struct {
		name string
		body []byte
	}{
		{"truncated", body[:len(body)-1]},
		{"in-band failure", kiroBody(body, encodeFrame(map[string]string{":message-type": "exception", ":exception-type": "InternalServerException"}, []byte("stop")))},
		{"malformed", kiroBody(body, eventFrame("meteringEvent", `{"unit":"credit","usage":"0.9"}`))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stubHTTP(t, func(hostapi.HTTPRequest) (*hostapi.HTTPResponse, error) {
				return &hostapi.HTTPResponse{StatusCode: 200, Body: tc.body}, nil
			})
			raw, _ := json.Marshal(execRequest(markedRequest))
			out, err := HandleMethod(pluginabi.MethodExecutorExecute, raw)
			if err != nil || decodeEnvelope(t, out).OK || bytes.Contains(out, []byte("usage_measurements")) {
				t.Fatalf("unexpected error envelope: %s", out)
			}
			if len(readCreditStream(t, markedRequest, tc.body, true, false).Measurements) != 0 {
				t.Fatal("reported credits for a failed stream")
			}
		})
	}
	if len(readCreditStream(t, markedRequest, body, false, true).Measurements) != 0 {
		t.Fatal("reported credits after cancel")
	}
}

func TestInvalidCreditValues(t *testing.T) {
	for _, s := range []string{`null`, `{`, `{"unit":"credit","unit":"credit","usage":1}`, `{"unit":"credits","usage":-0}`, `{"unit":"credit","usage":1e-999}`, `{"unit":"credit","usage":1e999}`, `{"unit":"credits","Usage":3}`, `{"unit":"credit","usage":"1"}`, `{"usage":1}`, `{"unit":"credit","usage":0,"estimated":true}`} {
		if _, ok := creditValue([]byte(s)); ok {
			t.Errorf("accepted ambiguous credits: %s", s)
		}
	}
}
