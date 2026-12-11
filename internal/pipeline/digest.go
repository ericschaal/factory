package pipeline

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/github/ghtype"
)

// DigestStuckAfter is how long a pipeline bead may go without a run record
// before the digest calls it stuck.
const DigestStuckAfter = 24 * time.Hour

// DigestBead is one open bead as the digest sees it: read from bd now, not
// from the event log, so old escalations and silent beads are not missed.
type DigestBead struct {
	Bead     beadtype.Bead
	State    State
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
	// NoPrice counts the runs on agents that report no cost; they are in no
	// share, so their $0 is not read as their cost.
	NoPrice int
}

// Share is the cost of one kind of run, or of one bead.
type Share struct {
	Label string
	USD   float64
}

// runKind names a run by its run.started detail, "<skill> <mode>".
func runKind(detail string) string {
	switch detail {
	case "implement-bead new":
		return "new work"
	case "implement-bead changes":
		return "fixes"
	case "review-pr review":
		return "reviews"
	}
	return detail
}

// buildSpend adds up the usage on date's events (local time). evs is the
// whole log, so a run that started the day before keeps its kind.
func buildSpend(evs []events.Event, date string) Spend {
	var sp Spend
	kind := map[string]string{}
	byKind, byBead := map[string]float64{}, map[string]float64{}
	var order []string // beads in first-seen order, so ties are stable
	for _, e := range evs {
		if e.Event == events.RunStarted {
			kind[e.Run] = runKind(e.Detail)
		}
		if e.Usage == nil || e.Time.Local().Format("2006-01-02") != date {
			continue
		}
		if e.Usage.NoPrice {
			sp.NoPrice++
			continue
		}
		usd := e.Usage.CostUSD
		sp.USD += usd
		k := kind[e.Run]
		if e.Event == events.RefineEnded {
			k = "refinement"
		}
		if k == "" {
			k = "other"
		}
		byKind[k] += usd
		if e.Bead != "" {
			label := fmt.Sprintf("%s %q", e.Bead, e.Title)
			if _, ok := byBead[label]; !ok {
				order = append(order, label)
			}
			byBead[label] += usd
		}
		if e.Event == events.RunEnded && strings.HasPrefix(e.Detail, "interrupted") {
			sp.Stopped += usd
		}
		if e.Usage.Unpriced && usd == 0 {
			sp.Unpriced++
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
	return !b.Has(beadtype.NeedsHuman) && Dispatchable(&b) && b.Status == beadtype.StatusOpen && now.Sub(since) > DigestStuckAfter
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
		since, _ := lastActivity(b, db.State)
		switch {
		case b.Has(beadtype.NeedsHuman):
			q := ""
			if db.State.Question != nil {
				q = db.State.Question.Proposal
			}
			d.Waiting = append(d.Waiting, Waiting{ID: b.ID, Title: b.Title, Stage: b.Stage(), Question: q, Since: since})
		case DigestStuck(b, db.State, now):
			d.Stuck = append(d.Stuck, StuckBead{ID: b.ID, Title: b.Title, Stage: b.Stage(), Since: since, Reason: stuckReason(db)})
		}
	}
	slices.SortStableFunc(d.Waiting, func(a, b Waiting) int { return a.Since.Compare(b.Since) })
	slices.SortStableFunc(d.Stuck, func(a, b StuckBead) int { return a.Since.Compare(b.Since) })
	date := day.Format("2006-01-02")
	d.Spend = buildSpend(evs, date)
	for _, e := range evs {
		if e.Time.Local().Format("2006-01-02") != date {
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

func stuckReason(db DigestBead) string {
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

// Age renders a duration as days and hours, or hours.
func Age(d time.Duration) string {
	h := int(d.Hours())
	if h >= 48 {
		return fmt.Sprintf("%dd %dh", h/24, h%24)
	}
	return fmt.Sprintf("%dh", h)
}

func (d Digest) beadsErrLine() string {
	if msg := strings.Join(strings.Fields(d.BeadsErr), " "); msg != "" {
		return "Could not read the beads: " + msg
	}
	return "Could not read the beads."
}

// WaitingMarkdown is the body of "Waiting on you".
func (d Digest) WaitingMarkdown(now time.Time) string {
	if d.BeadsErr != "" {
		return d.beadsErrLine()
	}
	if len(d.Waiting) == 0 {
		return "None."
	}
	var b strings.Builder
	for _, w := range d.Waiting {
		fmt.Fprintf(&b, "- %s %q (%s), waiting %s", w.ID, w.Title, w.Stage, Age(now.Sub(w.Since)))
		if w.Question != "" {
			fmt.Fprintf(&b, ": %s", w.Question)
		}
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// StuckMarkdown is the body of "Stuck".
func (d Digest) StuckMarkdown(now time.Time) string {
	if d.BeadsErr != "" {
		return d.beadsErrLine()
	}
	if len(d.Stuck) == 0 {
		return "None."
	}
	var b strings.Builder
	for _, s := range d.Stuck {
		fmt.Fprintf(&b, "- %s %q (%s), no record for %s: %s\n", s.ID, s.Title, s.Stage, Age(now.Sub(s.Since)), s.Reason)
	}
	return strings.TrimRight(b.String(), "\n")
}

// NumbersMarkdown is the body of "Numbers".
func (d Digest) NumbersMarkdown() string {
	advanced := fmt.Sprintf("%d", d.Advanced)
	if d.BeadsErr != "" {
		advanced = "unknown"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "- Beads closed: %d\n", d.Closed)
	if len(d.CannotReproduce) > 0 {
		names := make([]string, len(d.CannotReproduce))
		for i, c := range d.CannotReproduce {
			names[i] = fmt.Sprintf("%s %q", c.ID, c.Title)
		}
		fmt.Fprintf(&b, "- Closed as cannot reproduce: %d (%s)\n", len(names), strings.Join(names, ", "))
	}
	fmt.Fprintf(&b, "- Bugs traced to merged PRs: %d\n", len(d.Escapes))
	for _, e := range d.Escapes {
		fmt.Fprintf(&b, "  - %s %q, from %s\n", e.ID, e.Title, e.PR)
	}
	fmt.Fprintf(&b, "- Runs: %d\n- Escalations: %d\n- Hand-ups to the advanced models: %d (open beads on them: %s)\n- Token cost: %s",
		d.Runs, d.Escalations, d.HandUps, advanced, d.Spend.Line())
	return b.String()
}

// Line is the spend in one line: the total at API prices, by kind of run,
// the bead that cost the most, what stopped runs cost, and the runs with no
// cost to show.
func (sp Spend) Line() string {
	if sp.USD == 0 && sp.Unpriced == 0 && sp.NoPrice == 0 {
		return "none reported"
	}
	var parts []string
	if len(sp.ByKind) > 0 {
		var kinds []string
		for _, k := range sp.ByKind {
			kinds = append(kinds, fmt.Sprintf("%s $%.2f", k.Label, k.USD))
		}
		parts = append(parts, fmt.Sprintf("$%.2f at API prices (%s)", sp.USD, strings.Join(kinds, ", ")))
	}
	if sp.Top.Label != "" {
		parts = append(parts, fmt.Sprintf("Most on %s, $%.2f", sp.Top.Label, sp.Top.USD))
	}
	if sp.Stopped > 0 {
		parts = append(parts, fmt.Sprintf("$%.2f on runs that were stopped", sp.Stopped))
	}
	switch {
	case sp.Unpriced == 1:
		parts = append(parts, "1 stopped run reported no cost")
	case sp.Unpriced > 1:
		parts = append(parts, fmt.Sprintf("%d stopped runs reported no cost", sp.Unpriced))
	}
	switch {
	case sp.NoPrice == 1:
		parts = append(parts, "1 run on a model that reports no cost")
	case sp.NoPrice > 1:
		parts = append(parts, fmt.Sprintf("%d runs on models that report no cost", sp.NoPrice))
	}
	return strings.Join(parts, ". ")
}

var atxHeading = regexp.MustCompile(`^(#{1,6})\s+(.*)$`)

// Section returns the body of the section whose ATX heading ("#" to "######"
// and a space) starts with name, ignoring case and trailing text, or "" if
// there is none. The section ends at the next heading of the same or a higher
// level; deeper headings stay inside it. A line like "#17 merged" is text.
func Section(text, name string) string {
	var out []string
	in, level := false, 0
	for _, ln := range strings.Split(text, "\n") {
		if m := atxHeading.FindStringSubmatch(strings.TrimSpace(ln)); m != nil {
			if in && len(m[1]) <= level {
				in = false
			}
			if !in && len(m[2]) >= len(name) && strings.EqualFold(m[2][:len(name)], name) {
				in, level = true, len(m[1])
				continue
			}
			if !in {
				continue
			}
		}
		if in {
			out = append(out, ln)
		}
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

// Markdown assembles the digest: the model's prose for Shipped and In flight
// (from prose, which holds those two sections), and the computed sections.
func (d Digest) Markdown(prose string, now time.Time) string {
	or := func(s string) string {
		if s == "" {
			return "None."
		}
		return s
	}
	shipped, flight := Section(prose, "Shipped"), Section(prose, "In flight")
	if shipped == "" && flight == "" {
		shipped = strings.TrimSpace(prose) // keep what the model wrote rather than lose it
	}
	return fmt.Sprintf("## Shipped\n%s\n\n## Waiting on you\n%s\n\n## Stuck\n%s\n\n## In flight\n%s\n\n## Numbers\n%s",
		or(shipped), d.WaitingMarkdown(now), d.StuckMarkdown(now),
		or(flight), d.NumbersMarkdown())
}
