package pipeline

import (
	"fmt"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/github/ghtype"
	"github.com/ericschaal/factory/internal/runrec"
)

// NoChecksAfter is how long a PR head may wait on checks with nothing running
// (ChecksStalled) before CI is restarted or the lead hears of it, at stage ci
// and in the merge line. GitHub can drop the event that starts CI, and then
// no check ever comes.
const NoChecksAfter = 30 * time.Minute

// ChecksStalled reports whether CI waits on checks with none running: no
// check has reported, or only required checks that never reported are left.
func ChecksStalled(ci ghtype.CI) bool {
	return ci.State == ghtype.CIPending && len(ci.Pending) == 0
}

// stalledChecks names what a stalled CI (ChecksStalled) waits on.
func stalledChecks(ci ghtype.CI) string {
	if len(ci.Missing) > 0 {
		return "required checks that never reported: " + strings.Join(ci.Missing, ", ")
	}
	return "no check has reported"
}

// NoChecksLine is the line that tells the lead a stage-ci bead waits on
// stalled checks (NoChecks), naming the required checks that never reported.
func NoChecksLine(ci ghtype.CI) string {
	return fmt.Sprintf("No check has run on its PR head for %d minutes, so it waits; %s.", int(NoChecksAfter.Minutes()), stalledChecks(ci))
}

// NoChecks reports whether the bead waits at stage ci on a PR head whose
// checks are stalled (ChecksStalled) for longer than NoChecksAfter, timed
// from its latest record or the head's commit, whichever is later (an update
// or a push is a new head). It still waits: a missing check is never green.
func NoChecks(v View, now time.Time) bool {
	since := v.State.Updated
	if v.HeadAt.After(since) {
		since = v.HeadAt
	}
	return v.Bead.Stage() == beadtype.StageCI && v.PR != nil && v.PR.State == ghtype.PROpen && !conflicting(v.PR) &&
		ChecksStalled(v.CI) && !since.IsZero() && now.Sub(since) > NoChecksAfter
}

// How RestartChecks makes a new PR head to start CI.
const (
	RestartUpdate      = "update"
	RestartEmptyCommit = "empty-commit"
)

// RestartCommitMessage is the commit message of the empty commit added to
// start CI again.
const RestartCommitMessage = "Start CI again"

// RestartCI reports whether a PR head with no checks running is restarted to
// start CI, by updating from the base when it is ahead or by adding an empty
// commit otherwise. It is false once a CI restart since the lead's latest
// answer left the PR at this head: the restart did not help, so the lead is
// told instead.
func RestartCI(v View) bool {
	return v.PR != nil && v.State.MergesAt(v.PR.HeadRefOid).Restarts == 0
}

// RestartChecks: restart CI on a PR whose checks stopped reporting at Head,
// by bringing it up to date with the base (RestartUpdate) or adding an empty
// commit on top of Head (RestartEmptyCommit), and record the restart.
type RestartChecks struct {
	Head   string
	Method string // RestartUpdate or RestartEmptyCommit
}

func (RestartChecks) action() {}

// RestartFor returns the RestartChecks action for v: an update from the base
// when the base is ahead, otherwise an empty commit.
func RestartFor(v View) RestartChecks {
	m := RestartEmptyCommit
	if v.BaseAhead {
		m = RestartUpdate
	}
	return RestartChecks{Head: v.PR.HeadRefOid, Method: m}
}

// RestartDetail is the event detail of a restart that worked.
func RestartDetail(a RestartChecks) string {
	if a.Method == RestartEmptyCommit {
		return "empty commit at " + a.Head
	}
	return "update at " + a.Head
}

// RestartHandoff is the record handoff of a restart that worked.
func RestartHandoff(a RestartChecks, base string) string {
	did := "merged " + base + " into the branch"
	if a.Method == RestartEmptyCommit {
		did = "added an empty commit"
	}
	return "no check running at " + a.Head + "; " + did + " to start CI"
}

// RestartRefusedHandoff is the record handoff of a restart that failed with
// err and counts as used (RestartCountAsUsed).
func RestartRefusedHandoff(a RestartChecks, base string, err error) string {
	tried := "updating the branch from " + base
	if a.Method == RestartEmptyCommit {
		tried = "adding an empty commit"
	}
	return "no check running at " + a.Head + "; " + tried + " to start CI failed: " + OneLine(err.Error(), 300)
}

// RestartLogName names the restart's method in the merge line's log.
func RestartLogName(a RestartChecks) string {
	if a.Method == RestartEmptyCommit {
		return "empty commit"
	}
	return "update branch"
}

type RestartFailureAction int

const (
	RestartRetry RestartFailureAction = iota
	RestartRetryAndNotify
	RestartToAuthor
	RestartCountAsUsed
)

// AfterRestartFailure decides what follows a failed attempt to start CI.
// A refusal in the merge line must count so that a stalled PR cannot
// hold up the line indefinitely without the lead hearing about it.
func AfterRestartFailure(method string, mergeLine, conflict, noAnswer bool) RestartFailureAction {
	switch {
	case mergeLine && noAnswer:
		return RestartRetry
	case method == RestartUpdate && conflict:
		return RestartToAuthor
	case mergeLine:
		return RestartCountAsUsed
	default:
		return RestartRetryAndNotify
	}
}

// waitChecks decides for a merge-line PR whose CI is pending: it waits, until
// nothing has been running for NoChecksAfter since the latest of the head's
// commit, a CI restart and the lead's answer (Merges.Since). Then CI is
// restarted once, when RestartCI can, and otherwise the lead is asked, naming
// the required checks that never reported. Only restarts since the lead's
// latest answer count, so the answer starts it all over.
func waitChecks(v View, wait Wait, now time.Time) Action {
	if !ChecksStalled(v.CI) {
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
	if RestartCI(v) {
		return RestartFor(v)
	}
	waited := now.Sub(since).Round(time.Minute)
	missing := stalledChecks(v.CI)
	options := []contract.Option{{Choice: "Start CI on the branch (push to it, or rerun the workflow), then OK", Consequence: "the bead waits for its checks again, with a new deadline."}}
	if len(v.CI.Missing) > 0 {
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
