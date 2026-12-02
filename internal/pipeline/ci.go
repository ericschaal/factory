package pipeline

import (
	"fmt"
	"strings"

	"github.com/ericschaal/factory/internal/github"
	"github.com/ericschaal/factory/internal/runrec"
)

// CI triage. A red CI at the PR head (judged once nothing is pending) goes
// one of three ways:
//
//   - Infra: every failed job was cancelled, timed out, or never started (a
//     runner that did not come). Nobody's code failed, so the dispatcher
//     reruns the failed jobs, up to MaxInfraReruns times at the same head,
//     then asks the lead. Only reruns since the lead's latest comment count,
//     so the lead's answer reruns the jobs instead of asking again.
//   - A check failed: it goes straight to the author, who knows the change.
//     The author fixes it, or judges it flaky and unrelated to the change and
//     says so in the run record (`flaky:` with the check names, evidence in
//     the handoff), leaving the head as it is.
//   - The author called it flaky at this head: the dispatcher reruns the
//     failed jobs once. If they fail again, the bead goes back to the author,
//     since it may not be a flake. If CI then passes at that head, the flake
//     is confirmed and the dispatcher files a bead to fix each flaky check,
//     with the author's evidence (flakyFollowups).
//
// Every rerun leaves a dispatcher record (mode rerun) with the head, the kind
// and the checks, so counts survive restarts and are per head.

// Rerun kinds.
const (
	RerunInfra = "infra"
	RerunFlaky = "flaky"
)

// MaxInfraReruns bounds automatic reruns of cancelled or timed-out jobs at
// one head before the lead is asked.
const MaxInfraReruns = 2

// Rerun: rerun the failed jobs of the PR's workflow runs at Head.
type Rerun struct {
	Head   string
	Kind   string
	Checks []github.Check
}

// NewBead is a bead the dispatcher files.
type NewBead struct {
	Title, Type, Priority, Description string
	DiscoveredFrom                     string
}

// WithFollowups files beads (skipping one whose title is already open), then
// does Then.
type WithFollowups struct {
	Beads []NewBead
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

// RerunRecord is one rerun at a head, read from the run records.
type RerunRecord struct {
	Kind   string
	Checks []string
	Links  []string // the failed job of each check; absent in older records
}

const checkSep = " | "

// RerunFacts is what the rerun's record keeps.
func RerunFacts(r Rerun) *runrec.Rerun {
	links := make([]string, 0, len(r.Checks))
	for _, c := range r.Checks {
		links = append(links, c.Link())
	}
	return &runrec.Rerun{Kind: r.Kind, Checks: checkNames(r.Checks), Links: links}
}

// RerunsAt returns the reruns of a kind recorded at head, oldest first.
func RerunsAt(h *runrec.History, head, kind string) []RerunRecord {
	var out []RerunRecord
	if h == nil || head == "" {
		return out
	}
	for _, r := range h.Records {
		if r == nil || r.Skill() != runrec.SkillDispatch || r.Mode() != runrec.ModeRerun || r.Head() != head {
			continue
		}
		switch {
		case r.Rerun != nil && r.Rerun.Kind == kind:
			out = append(out, RerunRecord{Kind: kind, Checks: r.Rerun.Checks, Links: r.Rerun.Links})
		case r.Rerun == nil && r.Get("rerun") == kind: // an older text record
			out = append(out, RerunRecord{Kind: kind, Checks: splitChecks(r.Get("checks"))})
		}
	}
	return out
}

func splitChecks(s string) []string {
	var out []string
	for _, c := range strings.Split(s, checkSep) {
		if c = strings.TrimSpace(c); c != "" {
			out = append(out, c)
		}
	}
	return out
}

func checkNames(cs []github.Check) []string {
	var out []string
	for _, c := range cs {
		out = append(out, c.Label())
	}
	return out
}

// FlakyClaim is the author's judgement that failed checks are flaky.
type FlakyClaim struct {
	Checks   []string
	Evidence string // the record's handoff
}

// flakyClaim returns the latest implement-bead record's flaky: claim, if that
// record is at head (a claim is about one head; a new push needs a new one).
func flakyClaim(h *runrec.History, head string) *FlakyClaim {
	if h == nil {
		return nil
	}
	a := h.Author()
	if a == nil || a.Head() != head {
		return nil
	}
	if a.Implement != nil {
		if f := a.Implement.Flaky; f != nil {
			return &FlakyClaim{Checks: f.Checks, Evidence: f.Evidence}
		}
		return nil
	}
	if a.Get("flaky") == "" { // an older text record
		return nil
	}
	return &FlakyClaim{Checks: splitChecks(a.Get("flaky")), Evidence: a.Handoff()}
}

// MainRed is the checks that fail at the default branch's head by their
// code: a job cancelled or timed out on main does not make main red.
func MainRed(main github.CI) []github.Check {
	var out []github.Check
	for _, c := range main.Failed {
		if !c.Infra() {
			out = append(out, c)
		}
	}
	return out
}

// waitForMain says why a red PR waits for the default branch instead of
// going to its author, if it does. It waits when every failed PR check is red
// on main too, or still running there (main moved and its new head has not
// reported yet), and when main's checks were not read this tick: a failed
// read is never a transition. A check main does not report is the PR's own.
func waitForMain(v View, base string) (string, bool) {
	if len(v.CI.Failed) == 0 {
		return "", false
	}
	if v.Main.State == "" {
		return "the checks on " + base + " were not read", true
	}
	const red, running = 1, 2
	on := map[string]int{}
	for _, c := range v.Main.Pending {
		on[c.Label()] = running
	}
	for _, c := range MainRed(v.Main) {
		on[c.Label()] = red
	}
	waitRun := false
	for _, c := range v.CI.Failed {
		switch on[c.Label()] {
		case red:
		case running:
			waitRun = true
		default:
			return "", false
		}
	}
	names := strings.Join(checkNames(v.CI.Failed), ", ")
	if waitRun {
		return names + " still running on " + base, true
	}
	return names + " fail on " + base + " too", true
}

func waitsForMain(v View, p Policy) bool {
	_, ok := waitForMain(v, p.DefaultBranch)
	return ok
}

// TriageCI decides what a failed CI at the PR head means, for a bead at
// stage from. It is called only when CI has failed and nothing is pending.
// When every failed check also fails on main (see waitForMain), it waits: no
// move, no rerun, no flaky bead, since the cause is main's (the lead hears
// once per red main head).
func TriageCI(v View, from string, p Policy) Action {
	if why, ok := waitForMain(v, p.DefaultBranch); ok {
		return Wait{Reason: why}
	}
	head := v.PR.HeadRefOid
	infra, rerunnable := true, true
	var code []github.Check // failed by a check, not by infrastructure
	for _, c := range v.CI.Failed {
		infra = infra && c.Infra()
		rerunnable = rerunnable && c.RunID() != 0
		if !c.Infra() {
			code = append(code, c)
		}
	}
	names := strings.Join(checkNames(v.CI.Failed), ", ")
	if infra {
		// Reruns before the lead's answer do not count: the answer reruns.
		n := len(RerunsAt(v.History.SinceLead(), head, RerunInfra))
		if rerunnable && n < MaxInfraReruns {
			return Rerun{Head: head, Kind: RerunInfra, Checks: v.CI.Failed}
		}
		return Escalate{Mode: runrec.ModeCI, Handoff: "CI jobs keep stopping without a result: " + names,
			Question: question(
				fmt.Sprintf("CI jobs %s were cancelled or timed out again after %d automatic reruns at %s. What should happen?", names, n, short(head)),
				"A, because the code was not the cause.",
				"Fix the runners or CI, then answer: the bead goes back to CI and the jobs are rerun.",
				"Make the jobs optional for this repo, then answer.")}
	}
	claim := flakyClaim(v.History, head)
	if claim == nil || !covers(claim.Checks, code) || !rerunnable {
		return toChanges(from, p.DefaultBranch, runrec.ModeCI, ciHandoff(v.CI), "")
	}
	if len(RerunsAt(v.History, head, RerunFlaky)) > 0 {
		return toChanges(from, p.DefaultBranch, runrec.ModeCI,
			ciHandoff(v.CI)+" It failed again after the rerun you asked for as flaky, so it may not be a flake.", "")
	}
	return Rerun{Head: head, Kind: RerunFlaky, Checks: v.CI.Failed}
}

// flakyFollowups is the beads to file once CI passes at the PR head after a
// flaky rerun there: one per check the author called flaky, with the
// author's evidence. Filing them on the pass, not with the rerun, means a
// rerun that fails again leaves no bead behind. The dispatcher skips a title
// that is already open, so asking again on a later tick files nothing new.
func flakyFollowups(v View) []NewBead {
	if v.PR == nil || v.CI.State != "pass" {
		return nil
	}
	head := v.PR.HeadRefOid
	reruns := RerunsAt(v.History, head, RerunFlaky)
	claim := flakyClaim(v.History, head)
	if len(reruns) == 0 || claim == nil {
		return nil
	}
	claimed := map[string]bool{}
	for _, c := range claim.Checks {
		claimed[c] = true
	}
	r := reruns[len(reruns)-1]
	var bs []NewBead
	for i, c := range r.Checks {
		if !claimed[c] {
			continue // failed with it, but the author did not call it flaky
		}
		job := ""
		if i < len(r.Links) && r.Links[i] != "" {
			job = "\n\nFailed job: " + r.Links[i]
		}
		bs = append(bs, NewBead{
			Title: "Fix flaky CI check: " + c, Type: "bug", Priority: "2", DiscoveredFrom: v.Bead.ID,
			Description: fmt.Sprintf("CI check %q failed on %s at %s, and the author judged it flaky and unrelated to the change:\n\n%s%s\n\nThe dispatcher reran it and it passed. Find the cause and make the check deterministic.",
				c, v.PR.URL, head, claim.Evidence, job),
		})
	}
	return bs
}

// withFlakyFollowups files the confirmed flaky-check beads before then.
func withFlakyFollowups(v View, then Action) Action {
	if bs := flakyFollowups(v); len(bs) > 0 {
		return WithFollowups{Beads: bs, Then: then}
	}
	return then
}

// covers reports whether every check failed by code is in the claim.
func covers(claimed []string, failed []github.Check) bool {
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
