package agentrun

import "testing"

func TestSplit(t *testing.T) {
	for _, c := range []struct{ id, provider, model, effort string }{
		{"claude:claude-opus-5-5", "claude", "claude-opus-5-5", ""},
		{"codex:gpt-5:high", "codex", "gpt-5:high", ""},
		{"codex:gpt-6.2-sol@high", "codex", "gpt-6.2-sol", "high"},
		{"claude:claude-opus-5-5@", "claude", "claude-opus-5-5", ""},
		{"opus@max", "", "opus", "max"},
		{"opus", "", "opus", ""},
		{"", "", "", ""},
	} {
		t.Run(c.id, func(t *testing.T) {
			if p, m := Split(c.id); p != c.provider || m != c.model {
				t.Errorf("Split(%q) = %q, %q; want %q, %q", c.id, p, m, c.provider, c.model)
			}
			if e := Effort(c.id); e != c.effort {
				t.Errorf("Effort(%q) = %q, want %q", c.id, e, c.effort)
			}
		})
	}
}

func TestSameModel(t *testing.T) {
	for _, c := range []struct {
		name, a, b string
		want       bool
	}{
		{"same id", "codex:gpt-6.2-sol", "codex:gpt-6.2-sol", true},
		{"efforts differ", "codex:gpt-6.2-sol@high", "codex:gpt-6.2-sol", true},
		{"models differ", "codex:gpt-6.2-sol@high", "codex:gpt-6.2-astra@high", false},
		{"providers differ", "claude:m", "codex:m", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := SameModel(c.a, c.b); got != c.want {
				t.Errorf("SameModel(%q, %q) = %v, want %v", c.a, c.b, got, c.want)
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
