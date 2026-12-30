package pipeline

import (
	"cmp"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
)

// UsageRun is a single terminal event joined to its launch, before filtering
// by completion time. A review's verdict and a repair are not extra runs.
type UsageRun struct {
	ID      string            `json:"id"`
	Repo    string            `json:"repo"`
	Bead    string            `json:"bead"`
	Title   string            `json:"-"`
	Stage   string            `json:"stage"`
	Time    time.Time         `json:"time"`
	Outcome string            `json:"outcome"`
	Version string            `json:"-"`
	Models  []agentrun.Charge `json:"models"`
	Total   UsageTotals       `json:"total"`
	// stop is why a restart or a usage limit stopped the run, "" for any
	// other end.
	stop events.StopCause
}

func runStage(e events.Event, start events.Event) string {
	switch e.Event {
	case events.PlanEnded:
		return "plan"
	case events.RefineEnded:
		return "refine"
	case events.ReplanEnded:
		return "replan"
	case events.AuditEnded:
		return "audit"
	case events.DigestEnded:
		return "digest"
	case events.RetroEnded:
		return "retro"
	case events.ProbeEnded:
		return "probe"
	}
	// Older journals recorded the mode only in the launch description.
	_, legacy, _ := strings.Cut(start.Detail, " ")
	switch cmp.Or(e.Mode, start.Mode, legacy) {
	case contract.ModeNew:
		return "implement"
	case contract.ModeChanges:
		return "changes"
	case contract.ModeReview:
		return "review"
	}
	return "other"
}

func usageOutcome(e events.Event) string {
	switch e.Event {
	case events.RunCrashed:
		return "crashed"
	case events.RunRetried:
		return "retry"
	case events.RunEnded:
		out, _, _ := strings.Cut(e.Detail, " after ")
		out, _, _ = strings.Cut(out, ": ")
		return cmp.Or(out, "ended")
	}
	if strings.HasPrefix(e.Detail, "failed") {
		return "failed"
	}
	switch e.Detail {
	case "interrupted", "usage limit", "stopped":
		return e.Detail
	}
	return "ended"
}

// stopCause is the cause e records, or the one its outcome names in a
// journal written before events carried it. A "stopped" outcome is not one:
// a lead's drop and a planning session that ended in an error both record it.
func stopCause(e events.Event) events.StopCause {
	if e.Stop != "" {
		return e.Stop
	}
	switch usageOutcome(e) {
	case "interrupted":
		return events.StopInterrupted
	case "usage limit":
		return events.StopUsageLimit
	}
	return ""
}

func isRunEnd(e events.Event) bool {
	switch e.Event {
	case events.RunEnded, events.RunCrashed, events.RefineEnded, events.ReplanEnded, events.AuditEnded,
		events.DigestEnded, events.RetroEnded, events.ProbeEnded, events.PlanEnded:
		return true
	case events.RunRetried:
		return e.Usage != nil || strings.HasSuffix(e.Detail, "→ retry")
	}
	return false
}

// UsageRuns counts a run once per repository, including interrupted and
// failed work. Old events have only a total and the requested model.
func UsageRuns(evs []events.Event) []UsageRun {
	type key struct{ repo, id string }
	starts := map[key]events.Event{}
	seen := map[key]bool{}
	runs := []UsageRun{}
	for _, e := range evs {
		k := key{repo: e.Repo, id: e.Run}
		switch e.Event {
		case events.RunStarted, events.RefineStarted, events.ReplanStarted, events.AuditStarted,
			events.DigestStarted, events.RetroStarted, events.ProbeStarted, events.PlanStarted:
			if e.Run != "" {
				starts[k] = e
			}
			continue
		}
		if !isRunEnd(e) || seen[k] {
			continue
		}
		if e.Run != "" {
			seen[k] = true
		}
		start := starts[k]
		r := UsageRun{
			ID: e.Run, Repo: e.Repo, Bead: cmp.Or(e.Bead, start.Bead), Title: cmp.Or(e.Title, start.Title),
			Stage: runStage(e, start), Time: e.Time, Outcome: usageOutcome(e), Version: e.Version,
			stop: stopCause(e),
		}
		model := cmp.Or(e.Model, start.Model)
		pricing := e.Pricing
		if pricing == nil && e.Usage != nil {
			pricing = agentrun.Result{Usage: *e.Usage}.Price(model)
		}
		if pricing != nil {
			r.Models = pricing.Models
		}
		if len(r.Models) == 0 {
			name, _, _ := strings.Cut(model, "@")
			r.Models = []agentrun.Charge{{Model: cmp.Or(name, "unknown"), Inferred: name != ""}}
		}
		r.Total = runTotals(r.Stage, r.Models)
		if !start.Time.IsZero() && e.Time.After(start.Time) {
			r.Total.Seconds = int64(e.Time.Sub(start.Time).Round(time.Second) / time.Second)
		}
		runs = append(runs, r)
	}
	return runs
}

func runTotals(stage string, models []agentrun.Charge) UsageTotals {
	t := UsageTotals{Runs: 1}
	for _, c := range models {
		t.Usage.Add(c.Usage)
		usd, estimated, known := c.API()
		t.USD += usd
		if estimated {
			t.Estimated += usd
		}
		if !known {
			t.Unknown = 1
		}
		if c.Inferred {
			t.Inferred = 1
		}
	}
	if t.Tokens() == 0 && t.CostUSD == 0 {
		t.Missing = 1
	}
	if stage == "changes" {
		t.Changes = 1
		t.ReworkUSD = t.USD
	}
	return t
}
