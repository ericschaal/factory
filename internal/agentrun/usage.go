package agentrun

import (
	"cmp"
	"maps"
	"slices"
	"strings"
	"unicode"
)

// Record adds one provider delta, retaining the raw total for old journal readers.
// An empty model means we only know what Factory requested.
func (r *Result) Record(model string, u Usage) {
	if u == (Usage{}) {
		return
	}
	if u.Input < 0 || u.Output < 0 || u.CacheRead < 0 || u.CacheWrite < 0 || u.CostUSD < 0 {
		// A counter reset has no reliable delta.
		u = Usage{Unpriced: true, NoPrice: u.NoPrice}
	}
	if len(model) > 200 || strings.IndexFunc(model, unicode.IsControl) >= 0 {
		model = "unknown"
	}
	if r.ByModel == nil {
		r.ByModel = map[string]Usage{}
	}
	part := r.ByModel[model]
	part.Add(u)
	r.ByModel[model] = part
	r.Usage.Add(u)
}

func (u *Usage) Add(v Usage) {
	u.Input += v.Input
	u.Output += v.Output
	u.CacheRead += v.CacheRead
	u.CacheWrite += v.CacheWrite
	u.CostUSD += v.CostUSD
	u.NoPrice = u.NoPrice || v.NoPrice
	u.Unpriced = u.Unpriced || v.Unpriced
}

func (u Usage) Tokens() int64 {
	return u.Input + u.Output + u.CacheRead + u.CacheWrite
}

// Pricing freezes the estimate at run completion. A missing estimate stays
// unknown even if the model appears on a later rate card.
type Pricing struct {
	Revision string   `json:"revision"`
	Models   []Charge `json:"models"`
}

type Charge struct {
	Model    string `json:"model"`
	Inferred bool   `json:"inferred,omitempty"`
	Usage
	EstimatedUSD *float64 `json:"estimated_usd,omitempty"`
}

// API prefers the provider's cost when complete. The estimate covers the
// whole slice, so it must never be added to a partially reported amount.
func (c Charge) API() (usd float64, estimated, known bool) {
	if c.CostUSD > 0 && !c.Unpriced {
		return c.CostUSD, false, true
	}
	if c.EstimatedUSD != nil {
		return *c.EstimatedUSD, true, true
	}
	return c.CostUSD, false, false
}

// Price uses the provider from the launch, never one supplied in agent output.
func (r Result) Price(pinned string) *Pricing {
	if r.Usage == (Usage{}) {
		return nil
	}
	provider, requested := Split(pinned)
	parts := r.ByModel
	if len(parts) == 0 {
		parts = map[string]Usage{r.Model: r.Usage}
	}
	p := &Pricing{Revision: "2026-12-30"}
	for _, model := range slices.Sorted(maps.Keys(parts)) {
		id := cmp.Or(model, requested, "unknown")
		if provider != "" {
			id = provider + ":" + id
		}
		c := Charge{Model: id, Inferred: model == "" && requested != "", Usage: parts[model]}
		if provider != "" {
			c.EstimatedUSD = estimate(c.Model, c.Usage)
		}
		p.Models = append(p.Models, c)
	}
	return p
}

// Standard API USD per million tokens, in provider column order.
// https://platform.claude.com/docs/en/about-claude/pricing
// https://developers.openai.com/api/docs/pricing
// https://aistudio.google.com/docs/pricing#gemini-4-neon
type rates struct{ input, output, read, write float64 }

// shortcut: run counters omit per-request context and cache lifetime, use
// short context and default writes until the CLIs expose request-level data.
func estimate(model string, u Usage) *float64 {
	if u.Input < 0 || u.Output < 0 || u.CacheRead < 0 || u.CacheWrite < 0 || u.Tokens() <= 0 {
		return nil
	}
	var rate rates
	switch strings.TrimSuffix(model, "[1m]") {
	case "claude:claude-fable-5-2":
		rate = rates{input: 8, output: 40, read: .2, write: 10}
	case "claude:claude-opus-5-5", "claude:claude-opus-5-6":
		rate = rates{input: 4, output: 20, read: .2, write: 5}
	case "claude:claude-sonnet-5-5", "claude:claude-sonnet-5-6":
		rate = rates{input: 2, output: 10, read: .1, write: 2.5}
	case "claude:claude-haiku-5-5", "codex:gpt-6-luna":
		rate = rates{input: .1, output: .5, read: .01, write: .125}
	case "codex:gpt-6.2-astra", "codex:gpt-6.3-astra":
		rate = rates{input: 8, output: 40, read: .4, write: 10}
	case "codex:gpt-6.2-sol", "codex:gpt-6.1-sol":
		rate = rates{input: 2, output: 10, read: .1, write: 2.5}
	case "codex:gpt-6.1-terra":
		rate = rates{input: 1, output: 5, read: .05, write: 1.25}
	case "agy:gemini-4-neon", "agy:gemini-4-neon-low", "agy:gemini-4-neon-medium",
		"agy:gemini-4-neon-high", "agy:gemini-4-neon-xhigh":
		if u.CacheWrite != 0 {
			return nil
		}
		rate = rates{input: 3, output: 15, read: .15}
	default:
		return nil
	}
	usd := (float64(u.Input)*rate.input + float64(u.Output)*rate.output +
		float64(u.CacheRead)*rate.read + float64(u.CacheWrite)*rate.write) / 1e6
	return &usd
}
