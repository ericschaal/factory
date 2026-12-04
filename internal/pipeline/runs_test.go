package pipeline

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/events"
)

func TestLaunchFailure(t *testing.T) {
	for _, c := range []struct {
		name string
		err  error
		want string
	}{
		{"fetch failed", fmt.Errorf("git fetch: %w: %w", ErrNetwork, errors.New("exit status 128")), Interrupted},
		{"network, wrapped twice", fmt.Errorf("prepare: %w", fmt.Errorf("find PR: %w", ErrNetwork)), Interrupted},
		{"dispatcher stopping", fmt.Errorf("git fetch: %w", context.Canceled), Interrupted},
		{"docker down", fmt.Errorf("clone step: %w: %w", ErrInfra, errors.New("exit status 125")), Interrupted},
		{"setup failed", errors.New(`setup "make" failed: exit status 2`), Failed},
		{"unknown provider", errors.New(`unknown provider "missing"`), Failed},
		{"deadline is no network mark", context.DeadlineExceeded, Failed},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := LaunchFailure(c.err); got != c.want {
				t.Errorf("LaunchFailure(%v) = %s, want %s", c.err, got, c.want)
			}
		})
	}
}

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

func TestLostPlans(t *testing.T) {
	started := func(run string) events.Event { return events.Event{Event: events.PlanStarted, Run: run} }
	ended := func(run string) events.Event { return events.Event{Event: events.PlanEnded, Run: run} }
	for _, c := range []struct {
		name   string
		evs    []events.Event
		live   map[string]bool
		marker map[string]bool
		want   []string
	}{
		{"in flight at a crash", []events.Event{started("p1")}, nil, map[string]bool{"p1": true}, []string{"p1"}},
		{"process ended with marker still there", []events.Event{started("p1")}, nil, map[string]bool{"p1": true}, []string{"p1"}},
		{"ended", []events.Event{started("p1"), ended("p1")}, nil, map[string]bool{"p1": true}, nil},
		{"live here", []events.Event{started("p1")}, map[string]bool{"p1": true}, map[string]bool{"p1": true}, nil},
		{"old start with no end and no marker", []events.Event{started("p1")}, nil, nil, nil},
		{"several, in log order", []events.Event{started("p2"), started("p1"), started("p3"), ended("p3")}, nil,
			map[string]bool{"p1": true, "p2": true, "p3": true}, []string{"p2", "p1"}},
		{"a marker of another run", []events.Event{started("p1")}, nil, map[string]bool{"run-x": true}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			var got []string
			for _, e := range LostPlans(c.evs, c.live, c.marker) {
				got = append(got, e.Run)
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("lost %v, want %v", got, c.want)
			}
		})
	}
}

func TestHeadlessPlans(t *testing.T) {
	started := events.Event{Event: events.PlanStarted, Run: "run-plan-1", Detail: "add CSV export"}
	ended := events.Event{Event: events.PlanEnded, Run: "run-plan-1", Detail: "id title"}
	lost := events.Event{Event: events.PlanEnded, Run: "run-plan-1", Detail: "lost: the dispatcher stopped while it ran"}
	other := events.Event{Event: events.PlanSettled, Run: "plan-20261204", Detail: "go"}
	for _, c := range []struct {
		name string
		evs  []events.Event
		want map[string]HeadlessPlan
	}{
		{"started only: live", []events.Event{started}, map[string]HeadlessPlan{"run-plan-1": {Request: "add CSV export", Live: true}}},
		{"started and ended", []events.Event{started, ended}, map[string]HeadlessPlan{"run-plan-1": {Request: "add CSV export"}}},
		{"ended as lost", []events.Event{started, lost}, map[string]HeadlessPlan{"run-plan-1": {Request: "add CSV export"}}},
		{"a terminal conversation is none", []events.Event{other}, map[string]HeadlessPlan{}},
		{"an end with no start is none", []events.Event{ended}, map[string]HeadlessPlan{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := HeadlessPlans(c.evs); !reflect.DeepEqual(got, c.want) {
				t.Errorf("HeadlessPlans = %+v, want %+v", got, c.want)
			}
		})
	}
}
