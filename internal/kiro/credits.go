package kiro

import (
	"bytes"
	"encoding/json"
	"math"
	"strings"

	"github.com/AkkunYo/kiro4cpa-plugin/internal/config"
	"github.com/AkkunYo/kiro4cpa-plugin/internal/hostapi"
)

// creditMeter belongs to one successful upstream attempt. Only the actual
// HTTP response stream is observed, never client metadata or assistant text.
type creditMeter struct {
	enabled bool
	seen    bool
	value   float64
}

func newCreditMeter(cfg config.PluginConfig, model string) creditMeter {
	return creditMeter{enabled: cfg.Enabled && cfg.EffectiveAPIDomain() == "kiro" &&
		cfg.NativeCreditsModel != "" && cfg.NativeCreditsModel == model}
}

func (m *creditMeter) observe(f Frame, ev Event) {
	if !m.enabled {
		return
	}
	if ev.Err != nil {
		// Some upstream exceptions translate to a normal max_tokens stop.
		m.enabled = false
		return
	}
	if ev.Metering == nil {
		return
	}
	// No unique line-item ID exists to distinguish retries from additive
	// charges. Fail closed on multiple frames rather than risk double billing.
	if m.seen || f.MessageType() != "event" || f.EventType() != "meteringEvent" {
		m.enabled = false
		return
	}
	m.seen = true
	m.value, m.enabled = creditValue(f.Payload)
}

// DecodeEvent has already validated the frame's JSON. Inspect the tokens as
// well: the legacy struct cannot distinguish omitted/null usage from zero,
// and encoding/json normally accepts duplicate and case-folded keys.
func creditValue(payload []byte) (float64, bool) {
	d := json.NewDecoder(bytes.NewReader(payload))
	d.UseNumber()
	if start, err := d.Token(); err != nil || start != json.Delim('{') {
		return 0, false
	}
	var value float64
	var usage, unit, plural bool
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return 0, false
		}
		v, err := d.Token()
		if err != nil {
			return 0, false
		}
		switch key {
		case "unit", "unitPlural":
			s, ok := v.(string)
			if !ok || !(strings.EqualFold(s, "credit") || strings.EqualFold(s, "credits")) {
				return 0, false
			}
			if (key == "unit" && unit) || (key == "unitPlural" && plural) {
				return 0, false
			}
			unit = unit || key == "unit"
			plural = plural || key == "unitPlural"
		case "usage":
			n, ok := v.(json.Number)
			if !ok || usage {
				return 0, false
			}
			value, err = n.Float64()
			if err != nil || math.Signbit(value) || math.IsInf(value, 0) || math.IsNaN(value) {
				return 0, false
			}
			// A tiny nonzero number rounded to zero is not a free request.
			mantissa, _, _ := strings.Cut(strings.ToLower(n.String()), "e")
			if value == 0 && strings.ContainsAny(mantissa, "123456789") {
				return 0, false
			}
			usage = true
		default:
			return 0, false
		}
	}
	end, err := d.Token()
	return value, err == nil && end == json.Delim('}') && usage && (unit || plural)
}

func (m creditMeter) measurements() []hostapi.UsageMeasurement {
	if !m.enabled || !m.seen {
		return nil
	}
	return []hostapi.UsageMeasurement{{Name: "credits", Value: m.value, Unit: "credits"}}
}
