package pipeline

import (
	"fmt"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/github"
	"github.com/ericschaal/factory/internal/runrec"
)

// NoChecksAfter is how long a PR head may wait on checks with nothing running
// before CI is restarted or the lead hears of it: at stage ci, with no check
// at all; in the merge line, with any check still to report. GitHub can drop
// the event that starts CI, and then no check ever comes.
const NoChecksAfter = 30 * time.Minute

// NoChecks reports whether the bead waits at stage ci on a PR head with no
// checks at all for longer than NoChecksAfter, timed from its latest record
// or the head's commit, whichever is later (an update or a push is a new
// head). It still waits: no checks is never green.
func NoChecks(v View, now time.Time) bool {
	since := v.State.Updated
	if v.HeadAt.After(since) {
		since = v.HeadAt
	}
	return v.Bead.Stage() == beads.StageCI && v.PR != nil && v.PR.State == github.PROpen && !conflicting(v.PR) &&
		len(v.PR.Checks) == 0 && !since.IsZero() && now.Sub(since) > NoChecksAfter
}

// RestartCI reports whether a head with no checks (NoChecks) is brought up
// to date with the base: the new head starts CI. With nothing to update, no
// generic trigger keeps the head, so the lead is told instead.
func RestartCI(v View) bool {
	return v.BaseAhead
}

// RestartChecks: bring the PR, whose checks stopped reporting at Head, up to
// date with the base, so the new head starts CI, and record the restart.
type RestartChecks struct{ Head string }

func (RestartChecks) action() {}

// waitChecks decides for a merge-line PR whose CI is pending: it waits, until
// nothing has been running for NoChecksAfter since the latest of the head's
// commit, a CI restart and the lead's answer (Merges.Since). Then CI is
// restarted once, when RestartCI can, and otherwise the lead is asked, naming
// the required checks that never reported. Only restarts since the lead's
// latest answer count, so the answer starts it all over.
func waitChecks(v View, wait Wait, now time.Time) Action {
	if v.CI.State != github.CIPending || len(v.CI.Pending) > 0 {
		return wait
	}
	head := v.PR.HeadRefOid
	m := v.State.MergesAt(head)
	since := v.HeadAt
	if m.Since.After(since) {
		since = m.Since
	}
	if since.IsZero() || now.Sub(since) <= NoChecksAfter {
		return wait
	}
	if m.Restarts == 0 && RestartCI(v) {
		return RestartChecks{Head: head}
	}
	waited := now.Sub(since).Round(time.Minute)
	missing := "no check has reported"
	options := []contract.Option{{Choice: "Start CI on the branch (push to it, or rerun the workflow), then OK", Consequence: "the bead waits for its checks again, with a new deadline."}}
	if len(v.CI.Missing) > 0 {
		missing = "required checks that never reported: " + strings.Join(v.CI.Missing, ", ")
		options = append(options, contract.Option{Choice: "Take them out of required_checks in the repo's config and restart the factory, then OK",
			Consequence: "the bead merges once the checks that still report pass."})
	}
	options = append(options, contract.Option{Choice: "Merge the PR by hand, then OK", Consequence: "the bead is closed as merged."})
	return Escalate{Mode: runrec.ModeStalled,
		Handoff: fmt.Sprintf("waited %s at %s with no check running, after %d CI restarts; %s", waited, head, m.Restarts, missing),
		Question: &contract.Question{
			Proposal: "I'll wait for its checks again once you have started CI, since none is running and every PR behind it waits.",
			Ask:      fmt.Sprintf("The PR heads the merge line and has waited %s at %s with no check running; %s.", waited, short(head), missing),
			Options:  options,
			Pick:     "A", Why: "GitHub most likely dropped the event that starts CI."}}
}
