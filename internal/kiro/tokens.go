package kiro

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"strings"

	_ "golang.org/x/image/webp"
)

// estimateTokens follows kiro.rs: about 1.5 CJK characters or 4 other characters per token.
func estimateTokens(s string) int {
	cjk, other := 0, 0
	for _, r := range s {
		if r >= 0x4E00 && r <= 0x9FFF {
			cjk++
		} else {
			other++
		}
	}
	n := (cjk*2+2)/3 + (other+3)/4
	if n < 1 {
		return 1
	}
	return n
}

func estimateRequestTokens(r claudeRequest) int {
	total := estimateTokens(r.systemText())
	for _, m := range r.Messages {
		total += estimateContentTokens(m.Content, true)
	}
	for _, t := range r.Tools {
		total += estimateTokens(t.Name + t.Description + string(t.InputSchema))
	}
	return total
}

// Preserve the text estimate, including JSON framing, replacing only image
// blocks actually handled by the converter. Tool results may nest them once.
func estimateContentTokens(raw json.RawMessage, allowToolResult bool) int {
	total := estimateTokens(string(raw))
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return total
	}
	var parts []json.RawMessage
	if json.Unmarshal(trimmed, &parts) != nil {
		return total
	}
	for _, part := range parts {
		var block claudeBlock
		if json.Unmarshal(part, &block) != nil {
			continue
		}
		switch block.Type {
		case "image":
			total -= estimateTokens(string(part))
			if img, ok := toKiroImage(block.Source); ok {
				total += estimateImageTokens(img.Source.Bytes)
			}
		case "tool_result":
			if allowToolResult && len(block.Content) > 0 {
				total += estimateContentTokens(block.Content, false) - estimateTokens(string(block.Content))
			}
		}
	}
	return max(1, total)
}

// Match the local plugin's 28-pixel tile estimate without decoding pixels.
func estimateImageTokens(data string) int {
	const longSide, tile, maximum = 2576, 28, 4784
	r := base64.NewDecoder(base64.StdEncoding, strings.NewReader(data))
	cfg, _, err := image.DecodeConfig(io.LimitReader(r, 1<<20))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return maximum
	}
	w, h := cfg.Width, cfg.Height
	if side := max(w, h); side > longSide {
		scale := longSide / float64(side)
		w, h = max(1, int(float64(w)*scale)), max(1, int(float64(h)*scale))
	}
	return min(maximum, ((w+tile-1)/tile)*((h+tile-1)/tile))
}

// Only the execution fallback is capped. count_tokens reports the full
// estimate and upstream token metadata takes precedence in usageFields.
func requestFallbackInputTokens(req claudeRequest, fields map[string]any, modelID string) int {
	estimate := estimateRequestTokens(req)
	catalog, _ := catalogFrom(fields)
	for _, model := range catalog {
		if strings.EqualFold(strings.TrimSpace(model.ModelID), modelID) && model.TokenLimits != nil {
			if limit := model.TokenLimits.MaxInputTokens; limit > 0 && int64(estimate) > limit {
				return int(limit)
			}
			break
		}
	}
	return estimate
}

// tokenEstimate rounds once over all fragments, so chunk sizes cannot inflate usage.
type tokenEstimate struct{ cjk, other int }

func (e *tokenEstimate) add(s string) {
	for _, r := range s {
		if r >= 0x4E00 && r <= 0x9FFF {
			e.cjk++
		} else {
			e.other++
		}
	}
}
func (e *tokenEstimate) tokens() int { return max(1, (e.cjk*2+2)/3+(e.other+3)/4) }
