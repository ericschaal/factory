package agentrun

import (
	"encoding/json"
	"math"
	"testing"
)

func TestPrice(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, model string
		want        float64
	}{
		{name: "neon", model: "agy:gemini-4-neon-high", want: 18.15},
		{name: "astra effort", model: "codex:gpt-6.3-astra@high", want: 58.4},
		{name: "astra plan", model: "codex:gpt-6.2-astra@high", want: 58.4},
		{name: "sol", model: "codex:gpt-6.2-sol", want: 14.6},
		{name: "luna", model: "codex:gpt-6-luna", want: .735},
		{name: "opus", model: "claude:claude-opus-5-6", want: 29.2},
		{name: "haiku", model: "claude:claude-haiku-5-5", want: .735},
		{name: "fable", model: "claude:claude-fable-5-2", want: 58.2},
		{name: "different provider", model: "agy:gpt-6.3-astra"},
		{name: "unknown", model: "codex:gpt-unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := Usage{Input: 1e6, Output: 1e6, CacheRead: 1e6, CacheWrite: 1e6, NoPrice: true}
			if tc.name == "neon" {
				u.CacheWrite = 0
			}
			p := Result{Usage: u}.Price(tc.model)
			c := p.Models[0]
			got, est, known := c.API()
			if !c.Inferred || math.Abs(got-tc.want) > 1e-8 || known != (tc.want != 0) || est != known {
				t.Errorf("price = %+v, got %f (estimated %v, known %v)", p, got, est, known)
			}
		})
	}
}

func TestPricePersistsReportedAndEstimated(t *testing.T) {
	t.Parallel()
	var r Result
	r.Record("claude-opus-5-5", Usage{Input: 1e6, CostUSD: 5})
	r.Record("claude-opus-5-5", Usage{Input: 1e6, Unpriced: true})
	r.Record("claude-haiku-5-5", Usage{Input: 1e6, CostUSD: .2})
	raw, err := json.Marshal(r.Price("claude:opus"))
	if err != nil {
		t.Fatal(err)
	}
	var p Pricing
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatal(err)
	}
	if len(p.Models) != 2 || p.Revision == "" {
		t.Fatal(string(raw))
	}
	if usd, est, ok := p.Models[0].API(); !ok || est || usd != .2 {
		t.Error("did not prefer reported price", string(raw))
	}
	if usd, est, ok := p.Models[1].API(); !ok || !est || usd != 8 || p.Models[1].CostUSD != 5 {
		t.Error("partially priced run", string(raw))
	}
}

func TestPriceRejectsInvalidDeltasAndUntrustedProvider(t *testing.T) {
	t.Parallel()
	var r Result
	r.Record("gpt-6.2-sol", Usage{Input: -1, Output: 1e6, NoPrice: true})
	r.Record("line\nbreak", Usage{Input: 1e6})
	if r.Usage.Tokens() != 1e6 || !r.Usage.Unpriced || r.ByModel["unknown"].Input != 1e6 {
		t.Fatal(r.ByModel)
	}
	r = Result{}
	r.Record("codex:gpt-6.2-sol", Usage{Input: 1e6})
	if r.Price("").Models[0].EstimatedUSD != nil {
		t.Fatal("priced a model with no known provider")
	}
}
