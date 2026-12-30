package pipeline

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/events"
)

func sampleUsageEvents() []events.Event {
	at := time.Date(2026, 12, 30, 0, 1, 0, 0, time.Local)
	start := events.Event{Repo: "app", Bead: "a", Run: "r", Event: events.RunStarted, Detail: "implement-bead changes", Time: at.Add(-time.Hour)}
	end := events.Event{Repo: "app", Bead: "a", Run: "r", Event: events.RunEnded, Time: at}
	var res agentrun.Result
	res.Record("opus", agentrun.Usage{Input: 1, CostUSD: 2})
	res.Record("other", agentrun.Usage{Output: 2, NoPrice: true})
	end.Measure("claude:opus", res)
	return []events.Event{
		start, {Repo: "app", Run: "r", Event: events.RunRetried}, end, end,
		{Repo: "app", Run: "r", Event: events.ReviewVerdict},
		{Repo: "site", Run: "r", Event: events.RefineStarted, Model: "codex:gpt-6.2-sol@high"},
		{Repo: "site", Run: "r", Event: events.RefineEnded, Time: at, Usage: &agentrun.Usage{Input: 1e6, NoPrice: true}},
		{Repo: "site", Run: "lost", Event: events.RunCrashed, Time: at},
	}
}

func TestUsageRuns(t *testing.T) {
	t.Parallel()
	runs := UsageRuns(sampleUsageEvents())
	if len(runs) != 3 || runs[0].Stage != "changes" || runs[0].Total.Seconds != 3600 || runs[1].Stage != "refine" {
		t.Fatalf("runs = %+v", runs)
	}
}

// Journal lines as they were written before events carried a stop cause, and
// one as written since.
func TestUsageRunsStopCause(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, line, outcome string
		want                events.StopCause
	}{
		{"legacy restart", `{"event":"run.ended","run":"r","detail":"interrupted: the dispatcher stopped while it ran"}`, "interrupted", events.StopInterrupted},
		{"legacy run usage limit", `{"event":"run.ended","run":"r","detail":"interrupted: usage limit: Claude usage limit reached"}`, "interrupted", events.StopInterrupted},
		{"legacy replan restart", `{"event":"replan.ended","run":"r","detail":"interrupted"}`, "interrupted", events.StopInterrupted},
		{"legacy replan usage limit", `{"event":"replan.ended","run":"r","detail":"usage limit"}`, "usage limit", events.StopUsageLimit},
		{"legacy lead drop", `{"event":"run.ended","run":"r","detail":"stopped: the lead asked to drop it"}`, "stopped", ""},
		{"legacy planning error", `{"event":"plan.ended","run":"r","detail":"stopped"}`, "stopped", ""},
		{"legacy refinement not applied", `{"event":"refine.ended","run":"r","detail":"not applied"}`, "ended", ""},
		{"refinement usage limit", `{"event":"refine.ended","run":"r","detail":"not applied","stop":"usage limit"}`, "ended", events.StopUsageLimit},
		{"finished", `{"event":"run.ended","run":"r","detail":"stage:ci after 9m"}`, "stage:ci", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var e events.Event
			if err := json.Unmarshal([]byte(tt.line), &e); err != nil {
				t.Fatal(err)
			}
			runs := UsageRuns([]events.Event{e})
			if len(runs) != 1 || runs[0].stop != tt.want || runs[0].Outcome != tt.outcome {
				t.Errorf("UsageRuns = %+v, want one run with stop %q and outcome %q", runs, tt.want, tt.outcome)
			}
		})
	}
}

func TestUsageFrozen(t *testing.T) {
	t.Parallel()
	e := events.Event{Event: events.AuditEnded}
	e.Measure("codex:gpt-6.3-astra", agentrun.Result{Usage: agentrun.Usage{Input: 1e6, NoPrice: true}})
	e.Pricing.Revision = "earlier"
	*e.Pricing.Models[0].EstimatedUSD = 7
	if got := TotalUsage(UsageRuns([]events.Event{e})); got.USD != 7 {
		t.Fatalf("historical rate changed: %+v", got)
	}
}
