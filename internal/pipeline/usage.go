package pipeline

import (
	"cmp"
	"maps"
	"slices"
	"time"

	"github.com/ericschaal/factory/internal/agentrun"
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
