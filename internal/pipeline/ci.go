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
//   - The author called it flaky at this head: the dispatcher files a bead to
//     fix each flaky check, with the author's evidence, and reruns the failed
//     jobs once. If they fail again, the bead goes back to the author.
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

func (Rerun) action()         {}
func (WithFollowups) action() {}

// RerunRecord is one rerun at a head, read from the run records.
type RerunRecord struct {
	Kind   string
	Checks []string
}

const checkSep = " | "

// RerunFacts is what the rerun's record keeps.
func RerunFacts(r Rerun) *runrec.Rerun {
	return &runrec.Rerun{Kind: r.Kind, Checks: checkNames(r.Checks)}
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
			out = append(out, RerunRecord{Kind: kind, Checks: r.Rerun.Checks})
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

// TriageCI decides what a failed CI at the PR head means, for a bead at
// stage from. It is called only when CI has failed and nothing is pending.
func TriageCI(v View, from string, p Policy) Action {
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
	var bs []NewBead
	for _, c := range code {
		bs = append(bs, NewBead{
			Title: "Fix flaky CI check: " + c.Label(), Type: "bug", Priority: "2", DiscoveredFrom: v.Bead.ID,
			Description: fmt.Sprintf("CI check %q failed on %s at %s, and the author judged it flaky and unrelated to the change:\n\n%s\n\nFailed job: %s\n\nFind the cause and make the check deterministic.",
				c.Label(), v.PR.URL, head, claim.Evidence, c.Link()),
		})
	}
	return WithFollowups{Beads: bs, Then: Rerun{Head: head, Kind: RerunFlaky, Checks: v.CI.Failed}}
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
