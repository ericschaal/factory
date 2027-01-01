package pipeline

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/github/ghtype"
)

const (
	// DigestStuckAfter is how long a pipeline bead may go without a run record
	// before the digest calls it stuck.
	DigestStuckAfter = 24 * time.Hour

	// DigestRetry is how long a failed digest attempt waits before trying again.
	DigestRetry = time.Hour
)

// DigestNow is what decides whether a repo's daily digest should be attempted.
type DigestNow struct {
	Enabled bool      // digest scheduling is enabled
	At      time.Time // today's scheduled digest time
	Exists  bool      // today's digest file already exists
	Last    time.Time // last digest attempt for the repo; zero if none
	Now     time.Time
}

// Scheduled reports whether today's digest window has opened at d.Now:
// false means no repo's digest is due, so the caller can skip checking files.
func (d DigestNow) Scheduled() bool {
	return d.Enabled && !d.At.IsZero() && !d.Now.Before(d.At)
}

// DigestDue reports whether a repo's daily digest is eligible now: the
// schedule is open, today's file does not exist, and no attempt ran within
// DigestRetry.
func DigestDue(d DigestNow) bool {
	if !d.Scheduled() || d.Exists {
		return false
	}
	return d.Last.IsZero() || d.Now.Sub(d.Last) >= DigestRetry
}

// DigestBead is one open bead as the digest sees it: read from bd now, not
// from the event log, so old escalations and silent beads are not missed.
type DigestBead struct {
	Bead     beadtype.Bead
	State    State
	StateErr string     // why the state could not be read, if it could not
	PR       *ghtype.PR // for a stuck bead at stage:ci; nil otherwise
	PRErr    string     // why the PR could not be read, if it could not
	Required []string   // the repo's required checks
}

// Waiting is a needs-human bead.
type Waiting struct {
	ID, Title, Stage, Question string
	Since                      time.Time
}

// StuckBead is a pipeline bead with no record for DigestStuckAfter.
type StuckBead struct {
	ID, Title, Stage, Reason string
	Since                    time.Time
}

// ClosedBead is a bead closed on the digest's day.
type ClosedBead struct{ ID, Title string }

// Escape is a bug bead filed on the digest's day that Trace traced to the
// PR the factory merged that let it through.
type Escape struct{ ID, Title, PR string }

// Digest is every fact the digest states. The helper model writes prose
// around it and never computes any of it.
type Digest struct {
	Checks                    []string
	Waiting                   []Waiting   // oldest first
	Stuck                     []StuckBead // oldest first
	BeadsErr                  string      // why the open beads could not be read, if they could not
	Closed, Runs, Escalations int
	// CannotReproduce are the day's beads closed because an implement run
	// could not reproduce the bug, in the order they closed.
	CannotReproduce []ClosedBead
	// Escapes are the day's escapes, in the order they were filed.
	Escapes []Escape
	// HandUps are the day's hand-ups to the advanced models; Advanced counts
	// the open beads labelled tier:advanced.
	HandUps, Advanced int
	Spend             Spend
	Usage             UsageTotals
	Models            []UsageGroup
	Outcomes          Outcomes
}

// Spend is what the day's runs used, from the usage on the events that end
// them.
type Spend struct {
	USD    float64
	ByKind []Share // largest first
	Top    Share   // the bead that cost the most; Label "" if none
	// Stopped is the cost of runs a restart or a usage limit stopped, and
	// Unpriced counts the runs stopped before they reported any cost.
	Stopped  float64
	Unpriced int
	NoPrice  int // counters without a known rate
	Missing  int // no counters or cost
}

// Share is the cost of one kind of run, or of one bead.
type Share struct {
	Label string
	USD   float64
}

func buildSpend(runs []UsageRun) Spend {
	var sp Spend
	kinds := map[string]string{"implement": "new work", "changes": "fixes", "review": "reviews", "refine": "refinement"}
	titles := map[string]string{}
	byKind, byBead := map[string]float64{}, map[string]float64{}
	var order []string
	for _, r := range runs {
		t := r.Total
		if t.Unknown > 0 {
			switch {
			case t.Missing > 0:
				sp.Missing++
			case t.Unpriced && !t.NoPrice:
				sp.Unpriced++
			default:
				sp.NoPrice++
			}
			if t.USD == 0 {
				continue
			}
		}
		k := cmp.Or(kinds[r.Stage], r.Stage)
		sp.USD += t.USD
		byKind[k] += t.USD
		if r.Bead != "" {
			if _, ok := byBead[r.Bead]; !ok {
				order = append(order, r.Bead)
			}
			byBead[r.Bead] += t.USD
			titles[r.Bead] = cmp.Or(r.Title, titles[r.Bead])
		}
		if r.stop != "" {
			sp.Stopped += t.USD
		}
	}
	for k, usd := range byKind {
		sp.ByKind = append(sp.ByKind, Share{k, usd})
	}
	slices.SortFunc(sp.ByKind, func(a, b Share) int {
		return cmp.Or(cmp.Compare(b.USD, a.USD), strings.Compare(a.Label, b.Label))
	})
	for _, label := range order {
		if byBead[label] > sp.Top.USD {
			sp.Top = Share{label, byBead[label]}
		}
	}
	if title := titles[sp.Top.Label]; title != "" {
		sp.Top.Label += fmt.Sprintf(" %q", title)
	}
	return sp
}

// lastActivity is the time of the bead's newest run record, or its creation.
// The second result is false when the bead has no record at all.
func lastActivity(b beadtype.Bead, s State) (time.Time, bool) {
	if !s.Updated.IsZero() {
		return s.Updated, true
	}
	return b.CreatedAt, false
}

// DigestStuck reports whether the digest lists b as stuck at now: an open,
// dispatchable bead not waiting on the lead whose last activity is older
// than DigestStuckAfter. A bead at ci, review or merge with no run record,
// such as an adopted PR, is timed from its creation; any other bead without
// a record has simply not started, and is never stuck.
func DigestStuck(b beadtype.Bead, s State, now time.Time) bool {
	since, hasRecord := lastActivity(b, s)
	if !hasRecord && !slices.Contains([]string{beadtype.StageCI, beadtype.StageReview, beadtype.StageMerge}, b.Stage()) {
		return false
	}
	return activeInQueue(&b) && b.Status == beadtype.StatusOpen && now.Sub(since) > DigestStuckAfter
}

// sameDigestDay reports whether at falls on day's calendar date in local time.
func sameDigestDay(at, day time.Time) bool {
	ay, am, ad := at.Local().Date()
	dy, dm, dd := day.Date()
	return ay == dy && am == dm && ad == dd
}

// DigestPromptEvents returns copies of the events on day's local calendar date
// for the digest prose prompt, omitting usage and pricing so the helper model
// never computes or repeats numbers that code owns.
func DigestPromptEvents(evs []events.Event, day time.Time) []events.Event {
	var out []events.Event
	for _, e := range evs {
		if !sameDigestDay(e.Time, day) {
			continue
		}
		e.Usage, e.Pricing = nil, nil
		out = append(out, e)
	}
	return out
}

// BuildDigest computes the digest's facts. Waiting and stuck come from the
// current bead state; the counts come from the events of day (local time).
func BuildDigest(open []DigestBead, evs []events.Event, day, now time.Time) Digest {
	var d Digest
	for _, db := range open {
		b := db.Bead
		if b.Has(beadtype.TierAdvanced) {
			d.Advanced++
		}
		state := db.State
		if db.StateErr != "" {
			state = State{}
		}
		since, _ := lastActivity(b, state)
		switch {
		case b.Has(beadtype.NeedsHuman):
			q := ""
			if db.StateErr != "" {
				q = stateErrReason(db.StateErr)
			} else if state.Question != nil {
				q = state.Question.Proposal
			}
			d.Waiting = append(d.Waiting, Waiting{ID: b.ID, Title: b.Title, Stage: b.Stage(), Question: q, Since: since})
		case DigestStuck(b, state, now):
			d.Stuck = append(d.Stuck, StuckBead{ID: b.ID, Title: b.Title, Stage: b.Stage(), Since: since, Reason: stuckReason(db)})
		}
	}
	slices.SortStableFunc(d.Waiting, func(a, b Waiting) int { return a.Since.Compare(b.Since) })
	slices.SortStableFunc(d.Stuck, func(a, b StuckBead) int { return a.Since.Compare(b.Since) })
	start := DayStart(day)
	end := start.AddDate(0, 0, 1)
	runs := UsageWindow(UsageRuns(evs), start, end)
	d.Spend = buildSpend(runs)
	d.Usage = TotalUsage(runs)
	d.Models = GroupUsage(runs, "model")
	d.Outcomes = DeliveryOutcomes(evs, start, end)
	d.Checks = ImprovementChecks(evs, start, end)
	for _, e := range evs {
		if !sameDigestDay(e.Time, day) {
			continue
		}
		switch e.Event {
		case events.BeadClosed:
			d.Closed++
			if e.Detail == ClosedCannotReproduce {
				d.CannotReproduce = append(d.CannotReproduce, ClosedBead{ID: e.Bead, Title: e.Title})
			}
		case events.RunStarted:
			d.Runs++
		case events.Escalated:
			d.Escalations++
		case events.HandedUp:
			d.HandUps++
		case events.BugEscaped:
			d.Escapes = append(d.Escapes, Escape{ID: e.Bead, Title: e.Title, PR: e.Link})
		}
	}
	return d
}

// Unplanned reports whether b is waiting for planning: an open bead with no
// stage that does not wait on the lead's answer or Queue it. An epic
// never takes a stage (its children do), and an in_progress or blocked bead
// is someone's work already.
func Unplanned(b *beadtype.Bead) bool {
	return b.Stage() == "" && !b.Has(beadtype.NeedsHuman) && !b.Has(beadtype.Ready) && b.Type != "epic" && b.Status == beadtype.StatusOpen
}

func stateErrReason(err string) string {
	if msg := strings.Join(strings.Fields(err), " "); msg != "" {
		return "could not read the state: " + msg
	}
	return "could not read the state"
}

func stuckReason(db DigestBead) string {
	if db.StateErr != "" {
		return stateErrReason(db.StateErr)
	}
	switch s := db.Bead.Stage(); s {
	case beadtype.StageCI:
		if db.PRErr != "" {
			return "could not read the PR: " + db.PRErr
		}
		if db.PR == nil {
			return "at CI with no PR found"
		}
		ci := ghtype.Evaluate(db.PR.Checks, db.Required)
		if len(ci.Missing) > 0 {
			return "required checks never reported: " + strings.Join(ci.Missing, ", ")
		}
		var parts []string
		if len(ci.Failed) > 0 {
			parts = append(parts, "checks failed: "+strings.Join(checkNames(ci.Failed), ", "))
		}
		if len(ci.Pending) > 0 {
			parts = append(parts, "checks still running: "+strings.Join(checkNames(ci.Pending), ", "))
		}
		if len(parts) > 0 {
			return strings.Join(parts, "; ")
		}
		return "CI has not finished"
	case beadtype.StageReview:
		return "waiting for a review"
	case beadtype.StageChanges:
		return "waiting for the author to fix review or CI items"
	case beadtype.StageMerge:
		return "waiting in the merge line"
	default:
		return "waiting for a run to implement it"
	}
}
