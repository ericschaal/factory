package pipeline

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/github"
)

// DigestStuckAfter is how long a pipeline bead may go without a run record
// before the digest calls it stuck.
const DigestStuckAfter = 24 * time.Hour

// DigestBead is one open bead as the digest sees it: read from bd now, not
// from the event log, so old escalations and silent beads are not missed.
type DigestBead struct {
	Bead     beads.Bead
	State    State
	PR       *github.PR // for a bead at stage:ci; nil if it has none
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

// Digest is every fact the digest states. The helper model writes prose
// around it and never computes any of it.
type Digest struct {
	Waiting                   []Waiting   // oldest first
	Stuck                     []StuckBead // oldest first
	Closed, Runs, Escalations int
}

// lastActivity is the time of the bead's newest run record, or its creation.
// The second result is false when the bead has no record at all.
func lastActivity(b beads.Bead, s State) (time.Time, bool) {
	if !s.Updated.IsZero() {
		return s.Updated, true
	}
	return b.CreatedAt, false
}

// BuildDigest computes the digest's facts. Waiting and stuck come from the
// current bead state; the counts come from the events of day (local time).
func BuildDigest(open []DigestBead, evs []events.Event, day, now time.Time) Digest {
	var d Digest
	for _, db := range open {
		b := db.Bead
		since, hasRecord := lastActivity(b, db.State)
		switch {
		case b.Has(beads.NeedsHuman):
			q := ""
			if db.State.Question != nil {
				q = db.State.Question.Proposal
			}
			d.Waiting = append(d.Waiting, Waiting{ID: b.ID, Title: b.Title, Stage: b.Stage(), Question: q, Since: since})
		case inPipelineStage(b.Stage()) && b.Status != "in_progress" && hasRecord && now.Sub(since) > DigestStuckAfter:
			d.Stuck = append(d.Stuck, StuckBead{ID: b.ID, Title: b.Title, Stage: b.Stage(), Since: since, Reason: stuckReason(db)})
		}
	}
	sort.SliceStable(d.Waiting, func(i, j int) bool { return d.Waiting[i].Since.Before(d.Waiting[j].Since) })
	sort.SliceStable(d.Stuck, func(i, j int) bool { return d.Stuck[i].Since.Before(d.Stuck[j].Since) })
	date := day.Format("2006-01-02")
	for _, e := range evs {
		if e.Time.Local().Format("2006-01-02") != date {
			continue
		}
		switch e.Event {
		case events.BeadClosed:
			d.Closed++
		case events.RunStarted:
			d.Runs++
		case events.Escalated:
			d.Escalations++
		}
	}
	return d
}

// Unplanned reports whether b is waiting for planning: an open bead with no
// stage that does not wait on the lead. An epic never takes a stage (its
// children do), and an in_progress or blocked bead is someone's work already.
func Unplanned(b *beads.Bead) bool {
	return b.Stage() == "" && !b.Has(beads.NeedsHuman) && b.Type != "epic" && b.Status == "open"
}

func inPipelineStage(s string) bool {
	switch s {
	case beads.StageImplement, beads.StageCI, beads.StageReview, beads.StageChanges, beads.StageMerge:
		return true
	}
	return false
}

func stuckReason(db DigestBead) string {
	switch s := db.Bead.Stage(); s {
	case beads.StageCI:
		if db.PRErr != "" {
			return "could not read the PR: " + db.PRErr
		}
		if db.PR == nil {
			return "at CI with no PR found"
		}
		if m := github.Missing(db.PR.Checks, db.Required); len(m) > 0 {
			return "required checks never reported: " + strings.Join(m, ", ")
		}
		return "CI has not finished"
	case beads.StageReview:
		return "waiting for a review"
	case beads.StageChanges:
		return "waiting for the author to fix review or CI items"
	case beads.StageMerge:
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

// WaitingMarkdown is the body of "Waiting on Eric".
func (d Digest) WaitingMarkdown(now time.Time) string {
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
	return fmt.Sprintf("- Beads closed: %d\n- Runs: %d\n- Escalations: %d", d.Closed, d.Runs, d.Escalations)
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
	return fmt.Sprintf("## Shipped\n%s\n\n## Waiting on Eric\n%s\n\n## Stuck\n%s\n\n## In flight\n%s\n\n## Numbers\n%s",
		or(shipped), d.WaitingMarkdown(now), d.StuckMarkdown(now),
		or(flight), d.NumbersMarkdown())
}
