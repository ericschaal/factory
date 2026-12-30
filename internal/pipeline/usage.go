package pipeline

import (
	"cmp"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
)

// UsageTotals keeps observed counters, CLI-reported costs and the portion
// filled in from the rate card separate. USD is the known API equivalent.
type UsageTotals struct {
	agentrun.Usage
	Runs      int     `json:"runs"`
	Seconds   int64   `json:"seconds"`
	USD       float64 `json:"usd"`
	Estimated float64 `json:"estimated"`
	Unknown   int     `json:"unknown"`  // runs with any unpriced model
	Missing   int     `json:"missing"`  // runs without counters
	Inferred  int     `json:"inferred"` // runs attributed to a configured model
	Changes   int     `json:"changes"`
	ReworkUSD float64 `json:"reworkUSD"`
}

func (t *UsageTotals) Add(v UsageTotals) {
	t.Usage.Add(v.Usage)
	t.Runs += v.Runs
	t.Seconds += v.Seconds
	t.USD += v.USD
	t.Estimated += v.Estimated
	t.Unknown += v.Unknown
	t.Missing += v.Missing
	t.Inferred += v.Inferred
	t.Changes += v.Changes
	t.ReworkUSD += v.ReworkUSD
}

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

type UsageGroup struct {
	Label string `json:"label"`
	UsageTotals
}

func TotalUsage(runs []UsageRun) UsageTotals {
	var t UsageTotals
	for _, r := range runs {
		t.Add(r.Total)
	}
	return t
}

// GroupUsage attributes shared planning work to its repository. Model groups
// count runs touching each model, without duplicating tokens or assigning a
// multi-model run's wall time to any single model.
func GroupUsage(runs []UsageRun, by string) []UsageGroup {
	groups := map[string]UsageTotals{}
	add := func(label string, t UsageTotals) {
		v := groups[label]
		v.Add(t)
		groups[label] = v
	}
	for _, r := range runs {
		switch by {
		case "repo":
			add(r.Repo, r.Total)
		case "bead":
			add(r.Repo+"/"+cmp.Or(r.Bead, "(shared)"), r.Total)
		case "stage":
			add(r.Stage, r.Total)
		case "day":
			add(r.Time.Local().Format(time.DateOnly), r.Total)
		case "model":
			if len(r.Models) == 1 {
				add(r.Models[0].Model, r.Total)
				continue
			}
			parts := map[string][]agentrun.Charge{}
			for _, m := range r.Models {
				parts[m.Model] = append(parts[m.Model], m)
			}
			for model, charges := range parts {
				add(model, runTotals(r.Stage, charges))
			}
		}
	}
	rows := make([]UsageGroup, 0, len(groups))
	for _, key := range slices.Sorted(maps.Keys(groups)) {
		rows = append(rows, UsageGroup{Label: key, UsageTotals: groups[key]})
	}
	if by != "day" {
		slices.SortStableFunc(rows, func(a, b UsageGroup) int { return cmp.Compare(b.USD, a.USD) })
	}
	return rows
}

// Outcomes counts distinct delivered beads and first verdicts in the window.
// Only a bead's first review ever can contribute to first-pass acceptance.
type Outcomes struct {
	Merged    int `json:"merged"`
	Escapes   int `json:"escapes"`
	Escalated int `json:"escalated"`
	Reviewed  int `json:"reviewed"`
	Accepted  int `json:"accepted"`
}

func DeliveryOutcomes(evs []events.Event, since, until time.Time) Outcomes {
	var out Outcomes
	merged, reviewed := map[string]bool{}, map[string]bool{}
	for _, e := range evs {
		if e.Bead == "" || !e.Time.Before(until) {
			continue
		}
		id := e.Repo + "\x00" + e.Bead
		in := !e.Time.Before(since)
		switch e.Event {
		case events.ReviewVerdict:
			if in && !reviewed[id] {
				out.Reviewed++
				if strings.HasPrefix(e.Detail, "merge") {
					out.Accepted++
				}
			}
			reviewed[id] = true
		case events.PRMerged:
			if in && !merged[id] {
				out.Merged++
			}
			merged[id] = true
		case events.BugEscaped:
			if in {
				out.Escapes++
			}
		case events.Escalated:
			if in {
				out.Escalated++
			}
		}
	}
	return out
}

// UsageWindow selects completions, leaving launches on earlier days available
// for model, stage and duration attribution.
func UsageWindow(runs []UsageRun, since, until time.Time) []UsageRun {
	out := []UsageRun{}
	for _, r := range runs {
		if !r.Time.Before(since) && r.Time.Before(until) {
			out = append(out, r)
		}
	}
	return out
}

func DayStart(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
}

type UsageSummary struct {
	Checks   []string     `json:"checks,omitempty"`
	Total    UsageTotals  `json:"total"`
	Stages   []UsageGroup `json:"stages"`
	Models   []UsageGroup `json:"models"`
	Days     []UsageGroup `json:"days"`
	Outcomes Outcomes     `json:"outcomes"`
}

type UsageReport struct {
	Week  UsageSummary           `json:"week"`
	All   UsageSummary           `json:"all"`
	Beads map[string]UsageTotals `json:"-"`
}

func ReportUsage(evs []events.Event, now time.Time) UsageReport {
	runs := UsageRuns(evs)
	through := DayStart(now).AddDate(0, 0, 1)
	summary := func(since time.Time) UsageSummary {
		window := UsageWindow(runs, since, through)
		return UsageSummary{
			Checks: ImprovementChecks(evs, since, through), Total: TotalUsage(window), Stages: GroupUsage(window, "stage"), Models: GroupUsage(window, "model"),
			Days: GroupUsage(window, "day"), Outcomes: DeliveryOutcomes(evs, since, through),
		}
	}
	report := UsageReport{Week: summary(through.AddDate(0, 0, -7)), All: summary(time.Time{}), Beads: map[string]UsageTotals{}}
	for _, r := range runs {
		if r.Bead == "" {
			continue
		}
		t := report.Beads[r.Bead]
		t.Add(r.Total)
		report.Beads[r.Bead] = t
	}
	return report
}
