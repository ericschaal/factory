package pipeline

import (
	"fmt"
	"strings"

	"github.com/ericschaal/factory/internal/github"
	"github.com/ericschaal/factory/internal/runrec"
)

// CI triage. A red check is not always the code's fault, and only the code's
// fault goes back to the author:
//
//   - Infra: every failed job was cancelled, timed out, or never started (a
//     runner that did not come). Rerun the failed jobs, up to MaxInfraReruns
//     times at the same head, then ask the lead.
//   - A real failure gets one rerun at the same head, to tell a flake from a
//     break. If the check passes on the rerun it was flaky: the PR moves on,
//     and a bead is filed to fix the flake. If it fails again, it is real: the
//     author reworks the branch.
//
// Every rerun leaves a dispatcher record (mode rerun) with the head, the kind
// and the checks, so the count survives restarts and is per head: a new push
// starts fresh.

// Rerun kinds.
const (
	RerunInfra  = "infra"
	RerunVerify = "verify"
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

// RerunExtra is the record's extra keys for a rerun.
func RerunExtra(r Rerun) [][2]string {
	return [][2]string{{"rerun", r.Kind}, {"checks", strings.Join(checkNames(r.Checks), checkSep)}}
}

// RerunsAt returns the reruns recorded at head, oldest first.
func RerunsAt(h *runrec.History, head string) []RerunRecord {
	var out []RerunRecord
	if h == nil || head == "" {
		return out
	}
	for _, r := range h.Records {
		if r != nil && r.Skill() == runrec.SkillDispatch && r.Mode() == runrec.ModeRerun && r.Head() == head {
			var checks []string
			if c := r.Get("checks"); c != "" {
				checks = strings.Split(c, checkSep)
			}
			out = append(out, RerunRecord{Kind: r.Get("rerun"), Checks: checks})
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

// TriageCI decides what a failed CI at the PR head means, for a bead at
// stage from. It is called only when CI has failed and nothing is pending.
func TriageCI(v View, from string, p Policy) Action {
	head := v.PR.HeadRefOid
	prev := RerunsAt(v.History, head)
	infra, rerunnable := true, true
	for _, c := range v.CI.Failed {
		infra = infra && c.Infra()
		rerunnable = rerunnable && c.RunID() != 0
	}
	names := strings.Join(checkNames(v.CI.Failed), ", ")
	if infra {
		if rerunnable && len(prev) < MaxInfraReruns {
			return Rerun{Head: head, Kind: RerunInfra, Checks: v.CI.Failed}
		}
		return Escalate{Mode: runrec.ModeCI, Handoff: "CI jobs keep stopping without a result: " + names,
			Question: question(
				fmt.Sprintf("CI jobs %s were cancelled or timed out again after %d automatic reruns at %s. What should happen?", names, len(prev), short(head)),
				"Fix the runners or CI, then answer: the bead goes back to CI and the jobs are rerun.",
				"Make the jobs optional for this repo, then answer.",
				"A, because the code was not the cause.")}
	}
	for _, r := range prev {
		if r.Kind == RerunVerify {
			// It failed again after a rerun at the same head: a real break.
			return toChanges(from, p.DefaultBranch, runrec.ModeCI, ciHandoff(v.CI)+" It failed again after a rerun, so it is not a flake.", "")
		}
	}
	if !rerunnable {
		return toChanges(from, p.DefaultBranch, runrec.ModeCI, ciHandoff(v.CI), "")
	}
	return Rerun{Head: head, Kind: RerunVerify, Checks: v.CI.Failed}
}

// Flaky returns the checks that failed at the PR head, were rerun to verify,
// and now pass: flakes to file.
func Flaky(v View) []string {
	if v.PR == nil || v.CI.State != "pass" {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for _, r := range RerunsAt(v.History, v.PR.HeadRefOid) {
		if r.Kind != RerunVerify {
			continue
		}
		for _, c := range r.Checks {
			if !seen[c] {
				seen[c] = true
				out = append(out, c)
			}
		}
	}
	return out
}

// withFlakes wraps a passing bead's next action with a bead per flaky check.
func withFlakes(v View, then Action) Action {
	flaky := Flaky(v)
	if len(flaky) == 0 {
		return then
	}
	var bs []NewBead
	for _, c := range flaky {
		bs = append(bs, NewBead{
			Title: "Fix flaky CI check: " + c, Type: "bug", Priority: "2", DiscoveredFrom: v.Bead.ID,
			Description: fmt.Sprintf("CI check %q failed on %s at %s and passed when rerun with no code change, so it is flaky. Find the cause and make it deterministic.",
				c, v.PR.URL, v.PR.HeadRefOid),
		})
	}
	return WithFollowups{Beads: bs, Then: then}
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
