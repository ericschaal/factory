package pipeline

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/github/ghtype"
	"github.com/ericschaal/factory/internal/runrec"
)

// CI triage. A red CI at the PR head (judged once nothing is pending) goes
// one of three ways:
//
//   - Infra: the jobs stopped without testing the change, for instance
//     when a runner never came or could not pull its image. The dispatcher
//     reruns the failed jobs, up to MaxInfraReruns times at the same head,
//     then asks the lead. Only reruns since the lead's latest answer count,
//     so the lead's answer reruns the jobs instead of asking again.
//   - A check failed: if main is green and ahead of the PR, the branch is
//     updated from main so CI reruns against green main first. Otherwise it
//     goes straight to the author, who knows the change. The author fixes it,
//     or judges it flaky and unrelated to the change and says so in the run
//     record (`flaky:` with the check names, evidence in the handoff), leaving
//     the head as it is.
//   - The author called it flaky at this head: the dispatcher reruns the
//     failed jobs once. If they fail again, the bead goes back to the author,
//     since it may not be a flake. If GitHub refused the rerun (the failed
//     jobs keep their links), it asks again, up to MaxInfraReruns times,
//     then asks the lead. If CI then passes at that head, the flake
//     is confirmed: a bead to fix each flaky check, with the author's
//     evidence, goes into the bead's state (flakyFollowups), and the
//     dispatcher files it from there.
//
// Every rerun leaves a dispatcher record (mode rerun) with the head, the kind
// and the checks, so counts survive restarts and are per head.

// Rerun kinds.
const (
	RerunInfra = "infra"
	RerunFlaky = "flaky"
)

// MaxInfraReruns bounds automatic reruns of infrastructure failures at
// one head before the lead is asked.
const MaxInfraReruns = 2

// Rerun: rerun the failed jobs of the PR's workflow runs at Head.
type Rerun struct {
	Head   string
	Kind   string
	Checks []ghtype.Check
}

// WithFollowups records Beads in the bead's state (State.Found), then does
// Then whether or not filing them works: the dispatcher files them from the
// state, on this tick or a later one, whatever the bead does meanwhile.
type WithFollowups struct {
	Head  string // the PR head the beads were found at
	Beads []runrec.Bead
	Then  Action
}

// Final is the action a ends in: Then for WithFollowups, else a itself. A
// reader that asks what happens to the bead (not what to file) uses it.
func Final(a Action) Action {
	for {
		f, ok := a.(WithFollowups)
		if !ok {
			return a
		}
		a = f.Then
	}
}

func (Rerun) action()         {}
func (WithFollowups) action() {}

// RerunFacts is what the rerun's record keeps.
func RerunFacts(r Rerun) *runrec.Rerun {
	links := make([]string, 0, len(r.Checks))
	for _, c := range r.Checks {
		links = append(links, c.Link())
	}
	return &runrec.Rerun{Kind: r.Kind, Checks: checkNames(r.Checks), Links: links}
}

func checkNames(cs []ghtype.Check) []string {
	var out []string
	for _, c := range cs {
		out = append(out, c.Label())
	}
	return out
}

// MainRedNotice is the checks to name when telling the lead the default
// branch is red, or nil when there is nothing to tell: main is red once
// nothing is still running there and a check failed by its code.
func MainRedNotice(main ghtype.CI) []string {
	if main.State != ghtype.CIFail {
		return nil
	}
	return checkNames(mainRed(main))
}

// MainFailed is the checks that have failed by their code at the default
// branch's head, whether or not others still run there.
func MainFailed(main ghtype.CI) []string { return checkNames(mainRed(main)) }

// mainRed is the checks that fail at the default branch's head by their
// code: a job cancelled or timed out on main does not make main red.
func mainRed(main ghtype.CI) []ghtype.Check {
	var out []ghtype.Check
	for _, c := range main.Failed {
		if !c.Infra() {
			out = append(out, c)
		}
	}
	return out
}

// MainChecksAfter is how long after the dispatcher first saw main's head, or
// after its commit if that is later (MainHeadAge), a check it has not
// reported may still come. Past it, a check main does not report is taken
// to run only on PRs, or never on main, so red PRs stop waiting for it.
const MainChecksAfter = 30 * time.Minute

// MainRunLimit is how long after the dispatcher first saw main's head, or
// after its commit if that is later (MainHeadAge), a check may still run
// there. Past it, the check is taken to be stuck: red PRs stop waiting for
// it, and the lead hears of it (MainStalledNotice).
const MainRunLimit = time.Hour

// MainHead is the sha at main's head and when the dispatcher first saw it
// there.
type MainHead struct {
	Sha  string
	Seen time.Time
}

// MainHeadAge is the age of main's head sha, committed at committed, counted
// from when the dispatcher first saw it at the head or from its commit if
// that is later: a commit pushed long after it was made has had no time to
// get checks. prev is the record from the last read; it returns the record
// to keep, which restarts at now when the sha changed (or prev is zero).
func MainHeadAge(prev MainHead, sha string, committed, now time.Time) (time.Duration, MainHead) {
	if prev.Sha != sha {
		prev = MainHead{Sha: sha, Seen: now}
	}
	return now.Sub(later(committed, prev.Seen)), prev
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// MainStalledNotice is the checks to name when telling the lead that checks
// at the default branch's head still run past MainRunLimit, or nil when
// there is nothing to tell. age is the head's MainHeadAge.
func MainStalledNotice(main ghtype.CI, age time.Duration) []string {
	if age <= MainRunLimit {
		return nil
	}
	return checkNames(main.Pending)
}

// waitForMain says why a red PR waits for the default branch instead of
// going to its author, if it does. It waits when every failed PR check is red
// on main too, or may still be: running there on a head younger than
// MainRunLimit, or not reported while main's CI is pending and its head is
// younger than MainChecksAfter (a new head whose checks GitHub has not
// created yet). It also waits when main's checks
// were not read this tick: a failed read is never a transition. A check main
// does not report once its CI has settled, or by MainChecksAfter, is the PR's
// own: some checks never run on main. allRed: every failed check was seen
// failing on main, rather than still running there or not read.
func waitForMain(v View, base string) (why string, allRed, ok bool) {
	if len(v.CI.Failed) == 0 {
		return "", false, false
	}
	if v.Main.State == "" {
		return "the checks on " + base + " were not read", false, true
	}
	const red, running = 1, 2
	on := map[ghtype.CheckKey]int{}
	for _, c := range v.Main.Pending {
		on[c.Key()] = running
	}
	for _, c := range mainRed(v.Main) {
		on[c.Key()] = red
	}
	waitRun := false
	for _, c := range v.CI.Failed {
		switch on[c.Key()] {
		case red:
		case running:
			if v.MainAge > MainRunLimit {
				return "", false, false
			}
			waitRun = true
		default:
			if v.Main.State != ghtype.CIPending || v.MainAge > MainChecksAfter {
				return "", false, false
			}
			waitRun = true
		}
	}
	names := strings.Join(checkNames(v.CI.Failed), ", ")
	if waitRun {
		return names + " still running on " + base, false, true
	}
	return names + " fail on " + base + " too", true, true
}

func waitsForMain(v View, p Policy) bool {
	_, _, ok := waitForMain(v, p.DefaultBranch)
	return ok
}

// CheckToInspect identifies an Actions job whose log can distinguish
// a check failure from a registry outage. A workflow log covers all its
// failed jobs, so don't attribute a transport error to a different job.
func CheckToInspect(v View, p Policy) (ghtype.Check, bool) {
	if v.PR == nil || v.PR.State != ghtype.PROpen || v.CI.State != ghtype.CIFail || len(v.CI.Failed) != 1 {
		return ghtype.Check{}, false
	}
	if v.Bead.Stage() == beadtype.StageChanges && v.State.Changes != ChangesCI {
		return ghtype.Check{}, false
	}
	c := v.CI.Failed[0]
	return c, c.Conclusion == "FAILURE" && c.RunID() != 0 && !awaitingRerun(v) && !waitsForMain(v, p) && v.State.FlakyAt(v.PR.HeadRefOid) == nil
}

var registryError = regexp.MustCompile(`(?m)^(?:\S+Z )?docker: Error response from daemon: (Head|Get) "https?://[^"\n]+/v2/[^"\n]*": .*` +
	`(context deadline exceeded|i/o timeout|TLS handshake timeout|connection reset by peer|unexpected HTTP status: 5[0-9]{2}\b)`)

func registryOutage(v View) bool {
	if len(v.CI.Failed) != 1 || v.FailedLog == "" {
		return false
	}
	job := strings.TrimSpace(v.FailedLog)
	return strings.HasPrefix(job, "== "+v.CI.Failed[0].Label()+"\n") &&
		!strings.Contains(job, "\n== ") &&
		strings.HasSuffix(job, "##[error]Process completed with exit code 125.") &&
		registryError.MatchString(job)
}

// A rerun may have overtaken the CI handoff, including while the bead
// waited for a lead's answer. Only start an author if it still needs one.
func recheckCI(v View, p Policy) Action {
	if v.State.Changes != ChangesCI || v.PR == nil || v.PR.State != ghtype.PROpen {
		return nil
	}
	switch v.CI.State {
	case ghtype.CIPass, ghtype.CIPending:
		return Move{From: beadtype.StageChanges, To: beadtype.StageCI}
	case ghtype.CIFail:
		a := TriageCI(v, beadtype.StageChanges, p)
		if m, ok := a.(Move); !ok || m.To != beadtype.StageChanges {
			return a
		}
	}
	return nil
}

// TriageCI decides what a failed CI at the PR head means, for a bead at
// stage from. It is called only when CI has failed and nothing is pending.
// When every failed check also fails on main (see waitForMain), it waits: no
// move, no rerun, no flaky bead, since the cause is main's (the lead hears
// once per red main head). So does a PR whose checks the author showed the
// base fails too (OnBase), once they cannot be rerun or failed again after
// a rerun.
func TriageCI(v View, from string, p Policy) Action {
	if why, _, ok := waitForMain(v, p.DefaultBranch); ok {
		return Wait{Reason: why}
	}
	if awaitingRerun(v) {
		return Wait{Reason: "waiting for GitHub to report the rerun"}
	}
	head := v.PR.HeadRefOid
	rerunnable := true
	var code []ghtype.Check // failed by a check, not by infrastructure
	for _, c := range v.CI.Failed {
		rerunnable = rerunnable && c.RunID() != 0
		if !c.Infra() {
			code = append(code, c)
		}
	}
	infra := len(code) == 0 || registryOutage(v)
	if !infra && v.Main.State == ghtype.CIPass && v.BaseAhead {
		return UpdateBranch{
			Head:   head,
			Reason: fmt.Sprintf("red on a head behind green %s: merged %s into the branch; CI reruns", p.DefaultBranch, p.DefaultBranch),
		}
	}
	names := strings.Join(checkNames(v.CI.Failed), ", ")
	if infra {
		// Reruns before the lead's answer do not count (State.Reruns): the answer reruns.
		n := v.State.RerunsAt(head).Infra
		if rerunnable && n < MaxInfraReruns {
			return Rerun{Head: head, Kind: RerunInfra, Checks: v.CI.Failed}
		}
		return Escalate{Mode: runrec.ModeCI, Handoff: "CI jobs keep stopping without a result: " + names,
			Question: &contract.Question{
				Proposal: "I'll rerun the checks once you have looked at why they keep stopping, since the change itself is not the cause.",
				Ask:      fmt.Sprintf("CI jobs %s stopped without a result after %d automatic reruns at %s.", names, n, short(head)),
				Options: []contract.Option{
					{Choice: "Fix the runners or CI, then OK", Consequence: "the bead goes back to CI and the jobs are rerun."},
					{Choice: "Make the jobs optional for this repo, then OK", Consequence: "the bead goes back to CI without them required."},
				},
				Pick: "A", Why: "the code was not the cause."}}
	}
	claim := v.State.FlakyAt(head)
	// The author showed the base fails every failed check too: when they cannot be
	// rerun, or failed again after the rerun, another round would only say
	// so again, so the PR waits for the base to move.
	onBase := claim != nil && covers(claim.OnBase, v.CI.Failed)
	if onBase && !rerunnable {
		return waitOnBase(v.CI.Failed, p)
	}
	if claim == nil || !covers(claim.Checks, code) || !rerunnable {
		return toChanges(from, runrec.ModeCI, ciHandoff(v.CI), "")
	}
	reruns := v.State.RerunsAt(head)
	if reruns.Flaky != nil && !sameJobs(reruns.Flaky.Links, code) {
		if onBase {
			return waitOnBase(v.CI.Failed, p)
		}
		return toChanges(from, runrec.ModeCI,
			ciHandoff(v.CI)+" It failed again after the rerun you asked for as flaky, so it may not be a flake.", "")
	}
	// The first flaky rerun, or a retry of one GitHub refused: MaxInfraReruns
	// retries since the lead's latest answer, then the lead is asked.
	if reruns.Flakies <= MaxInfraReruns {
		return Rerun{Head: head, Kind: RerunFlaky, Checks: v.CI.Failed}
	}
	return Escalate{Mode: runrec.ModeCI, Handoff: "GitHub did not rerun the checks called flaky: " + names,
		Question: &contract.Question{
			Proposal: "I'll ask GitHub to rerun the checks again once you have looked at why it refuses, since they have not run again yet.",
			Ask:      fmt.Sprintf("GitHub refused %d reruns of %s at %s, which the author called flaky; the checks never ran again.", reruns.Flakies, names, short(head)),
			Options: []contract.Option{
				{Choice: "Wait until GitHub is up again, then OK", Consequence: "the bead goes back to CI and the checks are rerun."},
				{Choice: "Fix the dispatcher's GitHub access, then OK", Consequence: "the bead goes back to CI and the checks are rerun."},
			},
			Pick: "A", Why: "the checks were never rerun, so nothing says they are not flaky."}}
}

// waitOnBase holds a PR whose failed checks the author all showed fail the
// same on the base branch.
func waitOnBase(failed []ghtype.Check, p Policy) Action {
	return Wait{Reason: strings.Join(checkNames(failed), ", ") + " fail on " + p.DefaultBranch + " too, as the author showed; waiting for " + p.DefaultBranch + " to move"}
}

// A tick can run before GitHub replaces the failed jobs. Give it a minute
// to do so without spending another retry. A new job link ends the wait.
func awaitingRerun(v View) bool {
	r := v.State.RerunsAt(v.PR.HeadRefOid)
	age := v.Now.Sub(r.Requested)
	return !r.Requested.IsZero() && age >= 0 && age < time.Minute && sameJobs(r.Links, v.CI.Failed)
}

func sameJobs(links []string, checks []ghtype.Check) bool {
	old := map[string]bool{}
	for _, l := range links {
		if l != "" {
			old[l] = true
		}
	}
	for _, c := range checks {
		if !old[c.Link()] {
			return false
		}
	}
	return len(checks) > 0
}

// flakyFollowups is the beads to file once CI passes at the PR head after a
// flaky rerun there: one per check the author called flaky, with the
// author's evidence. Finding them on the pass, not with the rerun, means a
// rerun that fails again leaves no bead behind. Once found they are in the
// state and the rerun is confirmed, so a later tick finds nothing new.
func flakyFollowups(v View) []runrec.Bead {
	if v.PR == nil || v.CI.State != ghtype.CIPass {
		return nil
	}
	head := v.PR.HeadRefOid
	reruns := v.State.RerunsAt(head)
	r := reruns.Flaky
	claim := v.State.FlakyAt(head)
	if r == nil || claim == nil || reruns.Confirmed {
		return nil
	}
	claimed := map[string]bool{}
	for _, c := range claim.Checks {
		claimed[c] = !slices.Contains(claim.OnBase, c) // the base fails it too: its owner is not a flake
	}
	var bs []runrec.Bead
	for i, c := range r.Checks {
		if !claimed[c] {
			continue // failed with it, but the author did not call it flaky, or showed the base fails it too
		}
		job := ""
		if i < len(r.Links) && r.Links[i] != "" {
			job = "\n\nFailed job: " + r.Links[i]
		}
		bs = append(bs, runrec.Bead{
			Title: "Fix flaky CI check: " + c, Type: "bug", Priority: 2, DiscoveredFrom: v.Bead.ID,
			Description: fmt.Sprintf("CI check %q failed on %s at %s, and the author judged it flaky and unrelated to the change:\n\n%s%s\n\nThe dispatcher reran it and it passed. Find the cause and make the check deterministic.",
				c, v.PR.URL, head, claim.Evidence, job),
		})
	}
	return bs
}

// withFlakyFollowups records the confirmed flaky-check beads before then.
func withFlakyFollowups(v View, then Action) Action {
	if bs := flakyFollowups(v); len(bs) > 0 {
		return WithFollowups{Head: v.PR.HeadRefOid, Beads: bs, Then: then}
	}
	return then
}

// FoundSpec is what bd files for a bead found to file.
func FoundSpec(b runrec.Bead) beadtype.Spec {
	sp := beadtype.Spec{Source: beadtype.FollowUp, Title: b.Title, Type: b.Type, Priority: b.Priority, Description: b.Description}
	if b.DiscoveredFrom != "" {
		sp.Deps = []string{beadtype.DiscoveredFrom(b.DiscoveredFrom)}
	}
	return sp
}

// covers reports whether every check failed by code is in the claim.
func covers(claimed []string, failed []ghtype.Check) bool {
	in := map[string]bool{}
	for _, c := range claimed {
		in[c] = true
	}
	for _, c := range failed {
		if !in[c.Label()] {
			return false
		}
	}
	return len(failed) > 0
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

// ciFailed is what a red CI leads to at a stage.
func ciFailed(v View, from string, p Policy) Action {
	if v.PR == nil {
		return Wait{Reason: "no PR"}
	}
	return TriageCI(v, from, p)
}
