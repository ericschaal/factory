package pipeline

import (
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/events"
)

func TestUsageRuns(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 30, 0, 1, 0, 0, time.Local)
	start := events.Event{Repo: "app", Bead: "a", Run: "r", Event: events.RunStarted, Detail: "implement-bead changes", Time: at.Add(-time.Hour)}
	end := events.Event{Repo: "app", Bead: "a", Run: "r", Event: events.RunEnded, Time: at}
	var res agentrun.Result
	res.Record("opus", agentrun.Usage{Input: 1, CostUSD: 2})
	res.Record("other", agentrun.Usage{Output: 2, NoPrice: true})
	end.Measure("claude:opus", res)
	evs := []events.Event{
		start, {Repo: "app", Run: "r", Event: events.RunRetried}, end, end,
		{Repo: "app", Run: "r", Event: events.ReviewVerdict},
		{Repo: "site", Run: "r", Event: events.RefineStarted, Model: "codex:gpt-6.2-sol@high"},
		{Repo: "site", Run: "r", Event: events.RefineEnded, Time: at, Usage: &agentrun.Usage{Input: 1e6, NoPrice: true}},
		{Repo: "site", Run: "lost", Event: events.RunCrashed, Time: at},
	}
	runs := UsageRuns(evs)
	if len(runs) != 3 || runs[0].Stage != "changes" || runs[0].Total.Seconds != 3600 || runs[1].Stage != "refine" {
		t.Fatalf("runs = %+v", runs)
	}
	tot := TotalUsage(runs)
	if tot.Runs != 3 || tot.USD != 4 || tot.Estimated != 2 || tot.ReworkUSD != 2 || tot.Unknown != 2 || tot.Missing != 1 {
		t.Fatalf("totals = %+v", tot)
	}
	for by, count := range map[string]int{"repo": 2, "stage": 3, "bead": 2, "day": 1, "model": 4} {
		t.Run(by, func(t *testing.T) {
			rows := GroupUsage(runs, by)
			var sum UsageTotals
			for _, row := range rows {
				sum.Add(row.UsageTotals)
			}
			if len(rows) != count || sum.Tokens() != 1000003 || sum.USD != 4 {
				t.Errorf("%+v", rows)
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

func TestDeliveryOutcomes(t *testing.T) {
	t.Parallel()
	now := time.Now()
	eventsToday := []events.Event{
		{Bead: "1", Event: events.ReviewVerdict, Time: now.Add(-time.Hour), Detail: "changes"},
		{Bead: "1", Event: events.ReviewVerdict, Time: now, Detail: "merge"},
		{Bead: "2", Event: events.ReviewVerdict, Time: now, Detail: "merge"},
		{Bead: "1", Event: events.PRMerged, Time: now},
		{Bead: "1", Event: events.PRMerged, Time: now},
		{Bead: "3", Event: events.Escalated, Time: now},
		{Bead: "4", Event: events.BugEscaped, Time: now},
	}
	want := Outcomes{Merged: 1, Escapes: 1, Escalated: 1, Reviewed: 1, Accepted: 1}
	if got := DeliveryOutcomes(eventsToday, now, now.Add(time.Hour)); got != want {
		t.Errorf("%+v", got)
	}
}
