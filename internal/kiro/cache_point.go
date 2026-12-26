package kiro

import (
	"encoding/json"
	"slices"
	"strings"
)

// Native points are hints, not evidence of a write or a read. Never turn
// marker positions, locally estimated token lengths or credits into usage.
type cachePoint struct {
	Type string `json:"type"`
}

func defaultCachePoint() *cachePoint { return &cachePoint{Type: "default"} }

func ephemeral(raw json.RawMessage) bool {
	var hint struct {
		Type string `json:"type"`
		TTL  string `json:"ttl"`
	}
	return len(raw) != 0 && json.Unmarshal(raw, &hint) == nil && hint.Type == "ephemeral" &&
		(hint.TTL == "" || hint.TTL == "5m" || hint.TTL == "1h")
}

func markedSystemEnd(raw json.RawMessage) bool {
	items := blocks(raw)
	if len(items) == 0 {
		return false
	}
	end := items[len(items)-1]
	return end.Type == "text" && strings.TrimSpace(end.Text) != "" && ephemeral(end.CacheControl)
}

// Kiro's Tool is a union. Insert a separate member, never a fake tool or
// an extra field in a tool specification. Keep history placeholders outside
// the stable declared-tool prefix. Skip ambiguous deduplicated tool lists.
func markToolPrefix(src []claudeTool, tools []kiroTool, declared int) []kiroTool {
	if declared != len(src) {
		return tools
	}
	for i := len(src) - 1; i >= 0; i-- {
		if src[i].Name != "" && ephemeral(src[i].CacheControl) {
			// Some Claude clients omit optional tool descriptions. Kiro rejected
			// the marked tool list with an empty description. Use only the
			// already-visible wire name, never instructions or request content.
			for _, tool := range tools[:declared] {
				spec := tool.ToolSpecification
				if strings.TrimSpace(spec.Description) == "" {
					spec.Description = spec.Name
				}
			}
			return slices.Insert(tools, i+1, kiroTool{CachePoint: defaultCachePoint()})
		}
	}
	return tools
}
