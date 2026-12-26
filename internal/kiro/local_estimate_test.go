package kiro

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"strings"
	"testing"

	"github.com/AkkunYo/kiro4cpa-plugin/internal/config"
	"github.com/AkkunYo/kiro4cpa-plugin/internal/models"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func localPNG(t *testing.T, w, h int) string {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewGray(image.Rect(0, 0, w, h))); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

func TestLocalImageEstimate(t *testing.T) {
	for _, tc := range []struct {
		name, data string
		want       int
	}{
		{"tile boundary", localPNG(t, 28, 29), 2},
		{"resize", localPNG(t, 5152, 112), 92 * 2},
		{"minimum side", localPNG(t, 5152, 1), 92},
		{"tile cap", localPNG(t, 1960, 1960), 4784},
		{"webp", "UklGRiIAAABXRUJQVlA4IBYAAAAwAQCdASoBAAEADsD+JaQAA3AAAAAA", 1},
		{"corrupt", "invalid", 4784},
	} {
		if got := estimateImageTokens(tc.data); got != tc.want {
			t.Errorf("%s: image estimate %d, want %d", tc.name, got, tc.want)
		}
	}
}

func TestLocalContentEstimate(t *testing.T) {
	img := `{"type":"image","source":{"media_type":"image/png","data":"` + localPNG(t, 56, 56) + `"}}`
	unknown := `{"type":"image","source":{"media_type":"image/svg+xml","data":"abc"}}`
	tool := `{"type":"tool_result","content":[` + img + `]}`
	for _, tc := range []struct {
		name, content string
		delta         int
	}{
		{"plain", `"hello"`, 0},
		{"malformed", `[`, 0},
		{"not a block", `["example"]`, 0},
		{"mixed", `[ {"type":"text","text":"hi"},` + img + `,` + img + `]`, 2 * (4 - estimateTokens(img))},
		{"unsupported image", `[{"type":"text","text":"ok"},` + unknown + `]`, -estimateTokens(unknown)},
		{"image result", `[` + tool + `]`, 4 - estimateTokens(img)},
		{"nested result", `[{"type":"tool_result","content":[` + tool + `]}]`, 0},
		{"tool input", `[{"type":"tool_use","input":` + img + `}]`, 0},
	} {
		if got, want := estimateContentTokens([]byte(tc.content), true), estimateTokens(tc.content)+tc.delta; got != want {
			t.Errorf("%s: got %d, want %d", tc.name, got, want)
		}
	}
}

func TestLocalRequestFallback(t *testing.T) {
	const model = "claude-opus-5.5"
	payload := `{"model":"` + model + `","messages":[{"role":"user","content":"` + strings.Repeat("a", 4000) + `"}]}`
	catalog := func(limit int64) map[string]any {
		return map[string]any{catalogKey: storedCatalog{APIDomain: config.Get().EffectiveAPIDomain(), Models: []models.UpstreamModel{
			{ModelID: "another-model", TokenLimits: &models.TokenLimits{MaxInputTokens: 1}},
			{ModelID: " CLAUDE-OPUS-5.5 ", TokenLimits: &models.TokenLimits{MaxInputTokens: limit}},
		}}}
	}
	// Empty system contributes one, the JSON-quoted message contributes 1001.
	for _, tc := range []struct {
		fields map[string]any
		want   int
	}{{nil, 1002}, {catalog(0), 1002}, {catalog(1100), 1002}, {catalog(99), 99}} {
		conv, err := convertClaudeRequest([]byte(payload), Credential{}, tc.fields)
		if err != nil || conv.InputTokens != tc.want {
			t.Fatalf("conversion: input=%d, want %d, err=%v", conv.InputTokens, tc.want, err)
		}
	}
	req := execRequest(payload)
	req.StorageJSON, _ = json.Marshal(catalog(99))
	response := callHandler[pluginapi.ExecutorResponse](t, pluginabi.MethodExecutorCountTokens, req)
	var count map[string]int
	if err := json.Unmarshal(response.Payload, &count); err != nil || count["input_tokens"] != 1002 {
		t.Fatalf("count_tokens should remain uncapped: %v, err=%v", count, err)
	}
}
