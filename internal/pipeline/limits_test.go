package pipeline

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/config"
)

// untils are limits on the scopes of m, each reset at its time.
func untils(m map[string]time.Time) map[string]config.Limit {
	out := map[string]config.Limit{}
	for s, t := range m {
		out[s] = config.Limit{Until: t}
	}
	return out
}

// A limit is set on each quota it names, with the model that hit it, or on
// the whole provider when it names none.
func TestScopeLimits(t *testing.T) {
	until := t0.Add(time.Hour)
	for _, c := range []struct {
		name  string
		model string
		limit agentrun.LimitError
		want  map[string]config.Limit
	}{
		{"no quota: the provider", "claude:claude-opus-5-5", agentrun.LimitError{},
			map[string]config.Limit{"claude": {Until: until, Model: "claude:claude-opus-5-5"}}},
		{"a reported model: still the provider", "claude:claude-opus-5-5", agentrun.LimitError{Model: "claude-opus-5-5"},
			map[string]config.Limit{"claude": {Until: until, Model: "claude:claude-opus-5-5"}}},
		{"one quota", "agy:gemini-4-neon-low", agentrun.LimitError{Quotas: []agentrun.Quota{{Name: "Gemini Models", Models: []string{"gemini-4-neon"}}}},
			map[string]config.Limit{"agy:Gemini Models": {Until: until, Model: "agy:gemini-4-neon-low", Models: []string{"gemini-4-neon"}}}},
		{"two quotas", "agy:m", agentrun.LimitError{Quotas: []agentrun.Quota{{Name: "A", Models: []string{"m"}}, {Name: "B", Models: []string{"m", "n"}}}},
			map[string]config.Limit{"agy:A": {Until: until, Model: "agy:m", Models: []string{"m"}}, "agy:B": {Until: until, Model: "agy:m", Models: []string{"m", "n"}}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := ScopeLimits(c.model, &c.limit, until); !reflect.DeepEqual(got, c.want) {
				t.Errorf("ScopeLimits = %+v, want %+v", got, c.want)
			}
		})
	}
}

func TestConfirmedLimit(t *testing.T) {
	t.Parallel()
	incoming := config.Limit{Until: t0, Model: "agy:new", Models: []string{"new"}, Confirmation: "incoming"}
	held := config.Limit{Until: t0, Model: "agy:old", Models: []string{"old", "other"}, Confirmation: "held"}
	earlier, later := held, held
	earlier.Until = t0.Add(-time.Hour)
	later.Until = t0.Add(time.Hour)

	for _, c := range []struct {
		name     string
		held     config.Limit
		incoming config.Limit
		want     config.Limit
	}{
		{name: "earlier held limit", held: earlier, incoming: incoming, want: incoming},
		{name: "equal deadlines", held: held, incoming: incoming, want: held},
		{name: "later held limit", held: later, incoming: incoming, want: later},
		{name: "missing held limit", incoming: incoming, want: incoming},
		{name: "missing held limit ties zero deadline", incoming: config.Limit{Model: "agy:new"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			want := c.want
			want.Confirmation = "fresh"
			if got := ConfirmedLimit(c.held, c.incoming, "fresh"); !reflect.DeepEqual(got, want) {
				t.Errorf("ConfirmedLimit = %+v, want %+v", got, want)
			}
		})
	}
}

func TestProbeCanLift(t *testing.T) {
	t.Parallel()
	probed := config.Limit{Until: t0, Confirmation: "original"}
	for _, c := range []struct {
		name string
		held config.Limit
		want bool
	}{
		{name: "exact match", held: probed, want: true},
		{
			name: "same instant in another zone",
			held: config.Limit{Until: t0.In(time.FixedZone("east", 3600)), Confirmation: "original"},
			want: true,
		},
		{name: "deadline changed", held: config.Limit{Until: t0.Add(time.Hour), Confirmation: "original"}},
		{name: "reconfirmed", held: config.Limit{Until: t0, Confirmation: "fresh"}},
		{name: "scope removed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := ProbeCanLift(c.held, probed); got != c.want {
				t.Errorf("ProbeCanLift = %v, want %v", got, c.want)
			}
		})
	}
}

func TestExpiredLimits(t *testing.T) {
	for _, c := range []struct {
		name   string
		limits map[string]time.Time
		want   []string
	}{
		{"none", nil, nil},
		{"none expired", map[string]time.Time{"claude": t0.Add(time.Hour)}, nil},
		{"one expired", map[string]time.Time{"claude": t0.Add(-time.Hour)}, []string{"claude"}},
		{"one expired, one held", map[string]time.Time{"claude": t0.Add(time.Hour), "codex": t0.Add(-time.Minute)}, []string{"codex"}},
		{"exactly at now", map[string]time.Time{"claude": t0}, []string{"claude"}},
		{"sorted", map[string]time.Time{"codex": t0, "agy": t0, "claude": t0}, []string{"agy", "claude", "codex"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := ExpiredLimits(untils(c.limits), t0); !slices.Equal(got, c.want) {
				t.Errorf("ExpiredLimits = %v, want %v", got, c.want)
			}
		})
	}
}

func TestProbesDue(t *testing.T) {
	every := 5 * time.Minute
	for _, c := range []struct {
		name    string
		limits  map[string]time.Time
		probed  map[string]time.Time
		probing map[string]bool
		want    []string
	}{
		{"none", nil, nil, nil, nil},
		{"never probed", map[string]time.Time{"claude": t0.Add(time.Hour)}, nil, nil, []string{"claude"}},
		{"probed recently", map[string]time.Time{"claude": t0.Add(time.Hour)}, map[string]time.Time{"claude": t0.Add(-time.Minute)}, nil, nil},
		{"probed an interval ago", map[string]time.Time{"claude": t0.Add(time.Hour)}, map[string]time.Time{"claude": t0.Add(-every)}, nil, []string{"claude"}},
		{"already reset", map[string]time.Time{"claude": t0.Add(-time.Minute)}, nil, nil, nil},
		{"sorted", map[string]time.Time{"claude": t0.Add(time.Hour), "agy": t0.Add(time.Hour)}, nil, nil, []string{"agy", "claude"}},
		{"probe running", map[string]time.Time{"claude": t0.Add(time.Hour), "agy:pro": t0.Add(time.Hour)}, map[string]time.Time{"claude": t0.Add(-every)},
			map[string]bool{"claude": true}, []string{"agy:pro"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := ProbesDue(untils(c.limits), c.probed, c.probing, t0, every); !slices.Equal(got, c.want) {
				t.Errorf("ProbesDue = %v, want %v", got, c.want)
			}
		})
	}
}

func TestLimited(t *testing.T) {
	limits := map[string]config.Limit{"claude": {Until: t0.Add(time.Hour)}}
	for _, c := range []struct {
		name, provider string
		now            time.Time
		want           bool
	}{
		{"before the reset", "claude", t0, true},
		{"at the reset", "claude", t0.Add(time.Hour), false},
		{"another provider", "codex", t0, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := Limited(limits, c.provider, c.now); got != c.want {
				t.Errorf("Limited = %v, want %v", got, c.want)
			}
		})
	}
}

// A quota limit holds a model whatever effort either id asks for, and no
// other model of the provider outside the quota.
func TestPausedByEffort(t *testing.T) {
	until := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	paused := map[string]config.Limit{"codex:weekly": {Until: until, Model: "codex:gpt-6.2-sol@high"}}
	for _, c := range []struct{ model, want string }{
		{"codex:gpt-6.2-sol@high", "codex:weekly"},
		{"codex:gpt-6.2-sol", "codex:weekly"},
		{"codex:gpt-6.2-sol@low", "codex:weekly"},
		{"codex:gpt-6.2-astra@high", ""},
	} {
		t.Run(c.model, func(t *testing.T) {
			if got := PausedBy(paused, c.model); got != c.want {
				t.Errorf("PausedBy(%q) = %q, want %q", c.model, got, c.want)
			}
		})
	}
}

func TestProbeModel(t *testing.T) {
	models := []config.Models{
		{
			Plan:      config.ModelList{"claude:opus"},
			Implement: config.ModelList{"agy:first", "agy:second"},
			Review:    config.ModelList{"agy:review"},
		},
		{Plan: config.ModelList{"agy:plan"}},
	}
	for _, c := range []struct {
		name  string
		scope string
		limit config.Limit
		want  string
	}{
		{"recorded model wins even if no longer configured", "agy", config.Limit{Model: "agy:old"}, "agy:old"},
		{"first covered model in repo then role order", "agy", config.Limit{}, "agy:first"},
		{"skip models outside quota", "agy:quota", config.Limit{Models: []string{"review", "plan"}}, "agy:review"},
		{"quota covered only in later repo", "agy:quota", config.Limit{Models: []string{"plan"}}, "agy:plan"},
		{"no covered model", "codex", config.Limit{}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := ProbeModel(c.scope, c.limit, slices.Values(models)); got != c.want {
				t.Errorf("ProbeModel = %q, want %q", got, c.want)
			}
		})
	}
}

func TestLimitEnd(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	hit := now.Add(-3 * time.Hour)
	for name, c := range map[string]struct {
		limit agentrun.LimitError
		want  time.Time
	}{
		"reset":                      {agentrun.LimitError{Reset: now.Add(time.Minute)}, now.Add(time.Minute)},
		"no reset":                   {agentrun.LimitError{}, now.Add(LimitProbe)},
		"reset before it was found":  {agentrun.LimitError{Reset: now.Add(-time.Minute)}, now.Add(LimitProbe)},
		"hit earlier":                {agentrun.LimitError{At: hit, Reset: now.Add(time.Minute)}, now.Add(time.Minute)},
		"hit earlier, over since":    {agentrun.LimitError{At: hit, Reset: now.Add(-time.Minute)}, now.Add(-time.Minute)},
		"hit earlier, with no reset": {agentrun.LimitError{At: hit}, hit.Add(LimitProbe)},
	} {
		if got := LimitEnd(&c.limit, now); !got.Equal(c.want) {
			t.Errorf("%s: LimitEnd = %s, want %s", name, got, c.want)
		}
	}
}
