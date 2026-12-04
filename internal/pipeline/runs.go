package pipeline

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/runrec"
)

// ---- scheduling ----

// Limited reports whether the usage limit on scope, from limits, still
// holds at now.
func Limited(limits map[string]config.Limit, scope string, now time.Time) bool {
	return now.Before(limits[scope].Until)
}

// InForce are the limits that still hold at now.
func InForce(limits map[string]config.Limit, now time.Time) map[string]config.Limit {
	out := map[string]config.Limit{}
	for s, l := range limits {
		if Limited(limits, s, now) {
			out[s] = l
		}
	}
	return out
}

// ExpiredLimits lists, sorted, the scopes in limits whose usage limit no
// longer holds at now.
func ExpiredLimits(limits map[string]config.Limit, now time.Time) []string {
	var out []string
	for s := range limits {
		if !Limited(limits, s, now) {
			out = append(out, s)
		}
	}
	slices.Sort(out)
	return out
}

// ProbesDue lists, sorted, the scopes in limits whose usage limit still
// holds at now, that have no probe running (probing) and that were last
// probed (probed, by scope; zero if never) at least every ago: a limit can
// end before its reset time, as when the account's limit is reset by hand.
func ProbesDue(limits map[string]config.Limit, probed map[string]time.Time, probing map[string]bool, now time.Time, every time.Duration) []string {
	var out []string
	for s := range limits {
		if Limited(limits, s, now) && !probing[s] && now.Sub(probed[s]) >= every {
			out = append(out, s)
		}
	}
	slices.Sort(out)
	return out
}

// ScopeLimits are the limits that limit, hit by model (a pinned id), sets
// until then: one per used-up quota it names, keyed provider:quota, or one
// keyed by the provider when it names none.
func ScopeLimits(model string, limit *agentrun.LimitError, until time.Time) map[string]config.Limit {
	provider, _ := agentrun.Split(model)
	if len(limit.Quotas) == 0 {
		return map[string]config.Limit{provider: {Until: until, Model: model}}
	}
	out := map[string]config.Limit{}
	for _, q := range limit.Quotas {
		out[provider+":"+q.Name] = config.Limit{Until: until, Model: model, Models: q.Models}
	}
	return out
}

// Covers reports whether the limit l on scope stops model, a pinned id: the
// scope is model's provider, or a quota of it that covers model or that
// model hit.
func Covers(scope string, l config.Limit, model string) bool {
	provider, quota, _ := strings.Cut(scope, ":")
	p, id := agentrun.Split(model)
	if p != provider {
		return false
	}
	return quota == "" || model == l.Model || agentrun.InQuota(id, l.Models)
}

// PausedBy is the scope in paused whose limit stops model, a pinned id; ""
// if none does. When several do, the first in sorted order.
func PausedBy(paused map[string]config.Limit, model string) string {
	scopes := slices.Sorted(maps.Keys(paused))
	for _, s := range scopes {
		if Covers(s, paused[s], model) {
			return s
		}
	}
	return ""
}

// Candidate is a bead that Decide wants to start a run for.
type Candidate struct {
	Bead  *beadtype.Bead
	Start Start
}

// Slots is how many runs may start now.
type Slots struct {
	Global  int // free under the global cap
	Repo    int // free under this repo's cap
	Refined int // live runs on beads refinement made ready
}

// Schedule picks the candidates to start, in order. Work already in flight
// goes first (reviews, then changes), then new work by priority. A new bead
// does not start while another bead with the same area: label is in flight
// (a run holds it, or it has a PR that has not merged): overlapping work
// waits for the first PR to merge, then starts from the new base branch.
// busyAreas are the areas in flight before this tick. A bead with a drop
// request never starts.
func Schedule(cands []Candidate, busyAreas map[string]string, s Slots) []Candidate {
	free := s.Global
	if s.Repo < free {
		free = s.Repo
	}
	if free <= 0 {
		return nil
	}
	rank := func(c Candidate) int {
		switch c.Bead.Stage() {
		case beadtype.StageReview:
			return 0
		case beadtype.StageChanges:
			return 1
		}
		return 2
	}
	slices.SortStableFunc(cands, func(a, b Candidate) int {
		return cmp.Or(
			cmp.Compare(rank(a), rank(b)),
			cmp.Compare(a.Bead.Priority, b.Bead.Priority),
			a.Bead.CreatedAt.Compare(b.Bead.CreatedAt),
			strings.Compare(a.Bead.ID, b.Bead.ID),
		)
	})
	busy := map[string]bool{}
	for a := range busyAreas {
		busy[a] = true
	}
	// While other new work waits, refinement's beads keep one run going and
	// start no more: they fill only slots nothing else wants.
	refined := func(c Candidate) bool { return c.Start.Mode == "new" && c.Bead.Has(Refined) }
	othersWait := slices.ContainsFunc(cands, func(c Candidate) bool { return c.Start.Mode == "new" && !c.Bead.Has(Refined) })
	refinedRuns := s.Refined
	var out []Candidate
	for _, c := range cands {
		if len(out) == free {
			break
		}
		if refined(c) && othersWait && refinedRuns >= 1 {
			continue
		}
		area := c.Bead.Area()
		if c.Start.Mode == "new" && area != "" && busy[area] {
			continue
		}
		if c.Bead.Has(Refined) {
			refinedRuns++
		}
		if area != "" {
			busy[area] = true
		}
		out = append(out, c)
	}
	return out
}

// BusyAreas maps each area with a PR in flight to the lowest ID of a bead
// holding it: beads past stage:implement that are not closed, whatever their
// status. A bead waiting on the lead (blocked) or held by hand (in progress)
// still has an unmerged PR, so its area stays busy until the bead closes.
func BusyAreas(bs []beadtype.Bead) map[string]string {
	busy := map[string]string{}
	for i := range bs {
		b := &bs[i]
		if b.Status == "closed" {
			continue
		}
		if s := b.Stage(); beadtype.InPipeline(s) && s != beadtype.StageImplement {
			Hold(busy, b)
		}
	}
	return busy
}

// AreaHolders is BusyAreas plus the areas of beads a run is working on (in
// progress, assigned to a run): the busy areas as seen from the beads alone,
// without the dispatcher's live runs.
func AreaHolders(bs []beadtype.Bead) map[string]string {
	busy := BusyAreas(bs)
	for i := range bs {
		if b := &bs[i]; b.Status == "in_progress" && strings.HasPrefix(b.Assignee, runrec.RunPrefix) {
			Hold(busy, b)
		}
	}
	return busy
}

// Hold records b as holding its area in busy, keeping the lowest ID when
// several beads hold one area. A bead with no area holds nothing.
func Hold(busy map[string]string, b *beadtype.Bead) {
	a := b.Area()
	if a == "" {
		return
	}
	if h, ok := busy[a]; !ok || b.ID < h {
		busy[a] = b.ID
	}
}

// AreaWait returns the bead holding the area a queued bead b waits on: b
// would start new work (stage:implement), and another bead holds its area.
// It returns "" when b does not wait on its area.
func AreaWait(b *beadtype.Bead, holders map[string]string) string {
	if b.Stage() != beadtype.StageImplement || b.Area() == "" {
		return ""
	}
	if h := holders[b.Area()]; h != b.ID {
		return h
	}
	return ""
}

// ---- run outcomes ----

// Exit is how a run's process ended, as the supervisor saw it.
type Exit struct {
	Result   agentrun.Result
	TimedOut bool // killed at the run timeout
	Lost     bool // the dispatcher restarted or stopped while it ran
	// Infra: the container runtime failed to run the agent (InfraExit), the
	// factory's fault, not the run's.
	Infra bool
}

// Outcome kinds.
const (
	Advanced     = "advanced"      // the run met the contract and moved the bead on
	Escalated    = "escalated"     // the run met the contract and asked the lead
	Failed       = "failed"        // no outcome: crash or timeout
	Interrupted  = "interrupted"   // no outcome, not the run's fault: limit or restart
	ResumeFailed = "resume-failed" // the author's session was gone; start fresh
)

// Outcome is what a finished run means for its bead.
type Outcome struct {
	Kind string
	Mode string // dispatcher record mode for Failed and Interrupted
	// Failures counts this failure and the ones just before it at this stage.
	Failures int
	// Escalate: the second failure in a row; the bead goes to the lead.
	Escalate bool
}

// ErrNetwork marks a launch error from a fetch or another network call: the
// run never started, and a later tick may start it.
var ErrNetwork = errors.New("network call failed")

// ErrHeadNotFetched marks a PR head the local clone does not have: it was
// pushed after this tick's fetch, and a later fetch brings it.
var ErrHeadNotFetched = errors.New("PR head is not fetched yet")

// ErrInfra marks an error of the container runtime (InfraFailure): docker is
// down, or a network, image or volume it needs is missing.
var ErrInfra = errors.New("container runtime failed")

// LaunchFailure is the outcome kind of a run whose launch failed with err:
// Interrupted when a network call or the container runtime failed or the
// dispatcher is stopping, which is not the run's fault and counts no
// failure; else Failed.
func LaunchFailure(err error) string {
	if errors.Is(err, ErrNetwork) || errors.Is(err, ErrInfra) || errors.Is(err, context.Canceled) {
		return Interrupted
	}
	return Failed
}

// Classify judges a finished run from the bead's state after it, never from
// the exit code: the outcome contract is a bd write, so bd is the truth.
func Classify(run string, after *beadtype.Bead, s State, e Exit) Outcome {
	if after.Status == "in_progress" && after.Assignee == run {
		var limit *agentrun.LimitError
		switch {
		case errors.Is(e.Result.Err, agentrun.ErrSessionNotFound):
			return Outcome{Kind: ResumeFailed}
		case errors.As(e.Result.Err, &limit) || e.Lost || e.Infra:
			return Outcome{Kind: Interrupted, Mode: runrec.ModeInterrupted}
		}
		mode := runrec.ModeCrash
		if e.TimedOut {
			mode = runrec.ModeTimeout
		}
		n := s.Failures + 1
		return Outcome{Kind: Failed, Mode: mode, Failures: n, Escalate: n >= 2}
	}
	if after.Has(beadtype.NeedsHuman) && after.Status == "blocked" {
		return Outcome{Kind: Escalated}
	}
	return Outcome{Kind: Advanced}
}

// LostPlans are the headless plan runs in evs, a repo's event log, that a
// restart left behind: started, never ended, not live in this dispatcher, and
// with a running marker still there (marker, by run id). The marker lasts
// until plan.ended is logged rather than only while the agent process runs, so
// a crash after the process exits is still caught, while an old unended start
// with no marker is ignored. It returns their plan.started events, in log
// order.
func LostPlans(evs []events.Event, live, marker map[string]bool) []events.Event {
	ended := map[string]bool{}
	for _, e := range evs {
		if e.Event == events.PlanEnded {
			ended[e.Run] = true
		}
	}
	var out []events.Event
	for _, e := range evs {
		if e.Event == events.PlanStarted && !ended[e.Run] && !live[e.Run] && marker[e.Run] {
			out = append(out, e)
		}
	}
	return out
}

// HeadlessPlan is a headless plan run in a repo's event log.
type HeadlessPlan struct {
	Request string // what the lead asked for: its plan.started detail
	Live    bool   // started, not ended
}

// HeadlessPlans are the headless plan runs in evs, a repo's event log, by
// run id: the conversation their drafts are filed under.
func HeadlessPlans(evs []events.Event) map[string]HeadlessPlan {
	out := map[string]HeadlessPlan{}
	for _, e := range evs {
		switch e.Event {
		case events.PlanStarted:
			out[e.Run] = HeadlessPlan{Request: e.Detail, Live: true}
		case events.PlanEnded:
			if p, ok := out[e.Run]; ok {
				p.Live = false
				out[e.Run] = p
			}
		}
	}
	return out
}
