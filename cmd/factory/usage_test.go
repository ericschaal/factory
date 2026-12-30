package main

import (
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/events"
)

func TestUsageSince(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 30, 1, 2, 3, 0, time.Local)
	for _, tc := range []struct{ name, since, want string }{
		{name: "default", want: "2026-12-24"},
		{name: "day", since: "1d", want: "2026-12-30"},
		{name: "date", since: "2026-11-09", want: "2026-11-09"},
		{name: "invalid", since: "0d"},
		{name: "overflow", since: "99999999999999999d"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := (usageCmd{Since: tc.since}).since(now)
			if (err != nil) != (tc.want == "") || err == nil && got.Format(time.DateOnly) != tc.want {
				t.Errorf("%v, %v", got, err)
			}
		})
	}
}

func TestUsageBead(t *testing.T) {
	t.Parallel()
	now := time.Now()
	c := usageCmd{Bead: "b1", By: "model"}
	start, err := c.since(now)
	if err != nil || !start.IsZero() {
		t.Fatal("bead did not include whole history")
	}
	evs := []events.Event{
		{Time: now.Add(-time.Hour), Event: events.RunStarted, Run: "r", Bead: "b1", Model: "codex:gpt-6.2-sol@high", Detail: "review-pr review"},
		{Time: now.Add(-time.Minute), Event: events.RunEnded, Run: "r", Bead: "b1", Usage: &agentrun.Usage{Input: 1e6, NoPrice: true}},
		{Time: now.Add(-time.Minute), Event: events.RunCrashed, Run: "s", Model: "agy:other", Bead: "b1"},
	}
	var b strings.Builder
	if err := c.write(&b, evs, start, now); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"2 runs", "$2.00+", "$2.00 estimated", "1 missing usage", "codex:gpt-6.2-sol*", "review", "59m0s", "unknown", "crashed"} {
		if !strings.Contains(b.String(), want) {
			t.Fatalf("missing %q in %s", want, b.String())
		}
	}
}
