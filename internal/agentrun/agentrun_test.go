package agentrun

import "testing"

func TestSplit(t *testing.T) {
	for _, c := range []struct{ id, provider, model string }{
		{"claude:claude-opus-5-5", "claude", "claude-opus-5-5"},
		{"codex:gpt-5:high", "codex", "gpt-5:high"},
		{"opus", "", "opus"},
		{"", "", ""},
	} {
		t.Run(c.id, func(t *testing.T) {
			if p, m := Split(c.id); p != c.provider || m != c.model {
				t.Errorf("Split(%q) = %q, %q; want %q, %q", c.id, p, m, c.provider, c.model)
			}
		})
	}
}

func TestInQuota(t *testing.T) {
	models := []string{"gemini-4-neon", "claude-opus-5-5"}
	for _, c := range []struct {
		model string
		want  bool
	}{
		{"gemini-4-neon", true},
		{"gemini-4-neon-low", true},
		{"claude-opus-5-5-high", true},
		{"gemini-4-neonx", false},
		{"gemini-4", false},
		{"", false},
	} {
		t.Run(c.model, func(t *testing.T) {
			if got := InQuota(c.model, models); got != c.want {
				t.Errorf("InQuota(%q) = %v, want %v", c.model, got, c.want)
			}
		})
	}
}
