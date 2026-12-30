package pipeline

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/events"
)

// Pick a counter present in the evidence. The model may name the relevant
// one, but cannot supply a baseline, a query, or a result.
func retroMetric(requested string, cited []RetroItem) string {
	counts := map[string]int{}
	for _, it := range cited {
		for event, n := range it.Counts {
			if friction[event] && n > 0 {
				counts[event]++
			}
		}
		if it.Rounds > 0 {
			counts["changes-requested"]++
		}
		if it.Changes > 0 {
			counts["rework"]++
		}
		if it.USD >= RetroCostly {
			counts["cost"]++
		}
	}
	if counts[requested] > 0 {
		return requested
	}
	var best string
	for k, n := range counts {
		if n > counts[best] || n == counts[best] && k < best {
			best = k
		}
	}
	return best
}

// Improvement ties a retro's check to a Factory merge, then to the first
// observed running build known to include that commit.
type Improvement struct {
	RetroBead
	Commit           string
	Merged, Deployed time.Time
}

func Improvements(beads []RetroBead, log []events.Event) []Improvement {
	pending := map[string]Improvement{}
	for _, b := range beads {
		if !b.Open && b.Metric != "" {
			pending[b.ID] = Improvement{RetroBead: b}
		}
	}
	for _, e := range log {
		c, ok := pending[e.Bead]
		if !ok {
			continue
		}
		switch e.Event {
		case events.PRMerged:
			if revision.MatchString(e.Detail) {
				c.Commit, c.Merged = e.Detail, e.Time
			}
		case events.ImprovementDeployed:
			if e.Detail == c.Commit {
				c.Deployed = e.Time
			}
		case events.ImprovementChecked:
			delete(pending, e.Bead)
			continue
		}
		pending[e.Bead] = c
	}
	out := []Improvement{}
	for _, b := range beads {
		if c := pending[b.ID]; c.Commit != "" {
			out = append(out, c)
		}
	}
	return out
}

// Versions lists clean builds to check with git. After deployment, exclude
// rollbacks and unidentifiable builds from the comparison.
func (c Improvement) Versions(repos []RetroRepo, build string, now time.Time) []string {
	if c.Deployed.IsZero() {
		if revision.MatchString(build) {
			return []string{build}
		}
		return nil
	}
	if now.Sub(c.Deployed) < RetroWindow {
		return nil
	}
	var versions []string
	for _, r := range repos {
		if !c.includes(r) {
			continue
		}
		for _, e := range r.Events {
			if e.Time.Before(c.Deployed) || !revision.MatchString(e.Version) || slices.Contains(versions, e.Version) {
				continue
			}
			versions = append(versions, e.Version)
		}
	}
	return versions
}

type sample struct {
	runs    int
	value   float64
	missing int
}

// Use only the repositories the finding cited. They may contribute counts,
// never private titles, ids, prompts or raw journal entries.
func (c Improvement) includes(r RetroRepo) bool {
	for id := range c.Cited {
		if r.Public && !strings.HasPrefix(id, "private-") {
			return true
		}
		name := retroRepoName(r)
		if strings.HasPrefix(id, name+"/") || strings.HasPrefix(id, name+":") {
			return true
		}
	}
	return false
}

func (c Improvement) sample(repos []RetroRepo, start, end time.Time, versions map[string]bool) sample {
	var s sample
	for _, r := range repos {
		if !c.includes(r) {
			continue
		}
		for _, e := range r.Events {
			if e.Time.Before(start) || !e.Time.Before(end) {
				continue
			}
			if versions != nil && !versions[e.Version] {
				continue
			}
			if e.Event == c.Metric || c.Metric == "changes-requested" && isChangesVerdict(e) {
				s.value++
			}
		}
		for _, run := range UsageWindow(UsageRuns(r.Events), start, end) {
			if run.Bead == "" || (versions != nil && !versions[run.Version]) {
				continue
			}
			s.runs++
			switch c.Metric {
			case "cost":
				s.value += run.Total.USD
				s.missing += run.Total.Unknown
			case "rework":
				s.value += float64(run.Total.Changes)
			}
		}
	}
	return s
}

// Check compares equal spans on either side of rollout, excluding the gap
// between merge and deployment. Sparse evidence gets up to four weeks.
func (c Improvement) Check(repos []RetroRepo, versions map[string]bool, now time.Time) (events.Event, bool) {
	e := events.Event{Time: now, Bead: c.ID, Title: c.Title}
	if c.Deployed.IsZero() {
		for v, confirmed := range versions {
			if confirmed && revision.MatchString(v) {
				e.Event, e.Detail, e.Version = events.ImprovementDeployed, c.Commit, v
				return e, true
			}
		}
		return e, false
	}
	const limit = 4 * RetroWindow
	span := min(now.Sub(c.Deployed), limit)
	if span < RetroWindow {
		return events.Event{}, false
	}
	before := c.sample(repos, c.Merged.Add(-span), c.Merged, nil)
	if versions == nil {
		versions = map[string]bool{}
	}
	after := c.sample(repos, c.Deployed, c.Deployed.Add(span), versions)
	e.Event = events.ImprovementChecked
	if min(before.runs, after.runs) < 10 || before.missing+after.missing > 0 {
		e.Detail = fmt.Sprintf("%s inconclusive (%d runs before, %d after, %d missing prices)",
			c.Metric, before.runs, after.runs, before.missing+after.missing)
		return e, span == limit
	}
	value := func(s sample) string {
		avg := s.value / float64(s.runs)
		if c.Metric == "cost" {
			return fmt.Sprintf("$%.3f API equivalent per run", avg)
		}
		return fmt.Sprintf("%.1f per 100 runs", avg*100)
	}
	e.Detail = fmt.Sprintf("%s before merge %s (%d runs), after deployment %s (%d runs)",
		c.Metric, value(before), before.runs, value(after), after.runs)
	return e, true
}

// ImprovementChecks returns the latest observation per retro bead, newest first.
func ImprovementChecks(evs []events.Event, since, until time.Time) []string {
	var checks []string
	seen := map[string]bool{}
	for _, e := range slices.Backward(evs) {
		if e.Time.Before(since) || !e.Time.Before(until) || seen[e.Bead] {
			continue
		}
		var status string
		switch e.Event {
		case events.ImprovementDeployed:
			status = "observing from build " + e.Version
		case events.ImprovementChecked:
			status = e.Detail
		default:
			continue
		}
		checks = append(checks, e.Bead+" · "+e.Title+" · "+status)
		seen[e.Bead] = true
	}
	return checks
}
