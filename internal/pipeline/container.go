package pipeline

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
)

// ---- runs in containers ----

// InfraExit reports whether an agent run that ended with code and no result
// never ran: docker run exits 125 when docker itself fails (no daemon, a
// missing image, network or volume), before the agent starts.
func InfraExit(code int, hasResult bool) bool { return code == 125 && !hasResult }

// infraSigns are what the docker CLI says when the runtime failed.
var infraSigns = []string{
	"failed to connect to the docker api",
	"cannot connect to the docker daemon",
	"is the docker daemon running",
	"no such image",
	"pull access denied",
	"manifest unknown",
	"no such volume",
	"network factory-runs not found",
	"error response from daemon",
}

// InfraFailure reports whether a docker command that runs nothing of a
// run's or a repo's (volume, network and container housekeeping), and that
// exited with code and printed stderr, failed for the runtime's sake: exit
// 125 is docker's, and the daemon's own errors are named in stderr.
func InfraFailure(code int, stderr string) bool {
	if code == 125 {
		return true
	}
	s := strings.ToLower(stderr)
	for _, sign := range infraSigns {
		if strings.Contains(s, sign) {
			return true
		}
	}
	return false
}

// StepInfraFailure reports whether a docker command that runs a step or a
// build, and exited with code, failed for the runtime's sake. Its stderr is
// the step's or the build's too, and they may print anything, so only
// docker's own exit code tells, or the daemon not answering when asked.
func StepInfraFailure(code int, daemonAnswers bool) bool { return code == 125 || !daemonAnswers }

// MaxInfra is how many runs of a bead in a row the container runtime may
// fail before the lead is asked: an interruption is retried on the next
// tick, and a runtime that stays broken would retry it on every tick.
const MaxInfra = 5

// InfraQuestion is what to ask the lead when the runtime has failed a
// bead's runs n times in a row, the latest as why says; nil while it may
// try again.
func InfraQuestion(n int, why string) *contract.Question {
	if n < MaxInfra {
		return nil
	}
	return &contract.Question{
		Proposal: "Docker could not run this bead's runs. Once `factory doctor` passes, I'll try again.",
		Ask:      fmt.Sprintf("The container runtime failed this bead's last %d runs, the latest with: %s", n, why),
		Options: []contract.Option{
			{Choice: "Try again", Consequence: "the next run starts; run `factory doctor` first to see that docker works."},
			{Choice: "Fix docker, then answer", Consequence: "the bead waits until you answer.", Lead: contract.LeadActs},
		},
		Pick: "B", Why: "the runs fail before the agent starts, so a retry fails the same way until docker is fixed.",
	}
}

// Reuse is what to do with a workspace a bead already has before a run.
type Reuse int

const (
	ReuseNew     Reuse = iota // there is none: clone a new one
	ReuseKeep                 // keep it: its branch has everything origin's has
	ReuseForward              // fast-forward its branch to origin's, which moved on from it, as GitHub's update of a branch does
	ReuseRefuse               // neither: it would lose work (WorkspaceFacts.Refusal says why)
)

// WorkspaceFacts is what the host knows of a bead's workspace: its branch's
// head as fetched from it, and how that head relates to origin's branch.
type WorkspaceFacts struct {
	Exists    bool
	RemoteHas bool // origin has the branch
	RemoteIn  bool // origin's branch is in the workspace's head
	HeadIn    bool // the workspace's head is in origin's branch
	Clean     bool // the workspace's hint that nothing is uncommitted
}

// DecideReuse keeps a bead's workspace across runs (a resumed or retried run
// keeps its work and session) unless origin's branch moved past it, as
// GitHub's update of a branch does: then a run would build on a stale branch
// and its push be refused, so a workspace with nothing uncommitted is
// fast-forwarded to origin's branch and one with uncommitted work, or whose
// branch diverged, is refused.
func DecideReuse(f WorkspaceFacts) Reuse {
	switch {
	case !f.Exists:
		return ReuseNew
	case !f.RemoteHas || f.RemoteIn:
		return ReuseKeep
	case f.HeadIn && f.Clean:
		return ReuseForward
	}
	return ReuseRefuse
}

// NoCommitsHead is the head of a run's branch whose bundle from base had no
// commits: base itself, when the workspace says the branch is there. A
// branch the run moved back behind base, or reports anywhere else, is the
// run's to fix: the dispatcher has nothing of it to push.
func NoCommitsHead(branch, base, at string) (string, error) {
	if at != base {
		return "", fmt.Errorf("branch %s is at %s, which has nothing past %s, the commit it is to build on: it was moved back; put it back on top of that commit", branch, at, base)
	}
	return base, nil
}

// RetryHarvest reports whether err, a failure to read a run's work from its
// workspace, is no fault of the run's (the container runtime failed, or the
// dispatcher's context ended), so reading it again later may succeed. Any
// other failure (the branch gone, a step that failed or ran out its time in
// the run's clone, a bundle that fails its checks or is too big) is the
// run's to fix.
func RetryHarvest(err error) bool {
	return errors.Is(err, ErrInfra) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// LeftoverWorkspaces picks, from the beads that have a workspace, those
// whose workspace goes: a closed bead's. A bead keeps its workspace from its
// first run until it closes, through its review and CI rounds, so each
// round's run finds its clone, its setup and its session; the removal on
// merge or drop may fail, and this is its retry. status is as for
// LeftoverBranches: a bead not in it keeps its workspace.
func LeftoverWorkspaces(beads []string, status map[string]string) []string {
	var out []string
	for _, b := range beads {
		if status[b] == beadtype.StatusClosed {
			out = append(out, b)
		}
	}
	return out
}

// Workspace kinds: what follows its repo's prefix in a workspace's id. A
// bead's and a review's go on with the bead they are for, a usage-limit
// probe's with its scope; a repo has one refinement workspace.
const (
	WorkspaceBead   = "bead."
	WorkspaceReview = "review."
	WorkspaceProbe  = "probe."
	WorkspaceRefine = "refine"
)

// workspaceKind reports whether rest, an id with its repo's prefix cut off,
// names a workspace of one of the kinds.
func workspaceKind(rest string) bool {
	if rest == WorkspaceRefine {
		return true
	}
	for _, k := range []string{WorkspaceBead, WorkspaceReview, WorkspaceProbe} {
		if s, ok := strings.CutPrefix(rest, k); ok && s != "" {
			return true
		}
	}
	return false
}

// OwnWorkspaces picks, from the runtime's workspaces with the factory home
// that labels each ("" for none), the ids starting with prefix that home
// owns, sorted. Only those are a dispatcher's to sweep: one runtime may
// serve several homes, and a workspace without a label is no one's.
func OwnWorkspaces(homes map[string]string, home, prefix string) []string {
	var out []string
	for id, h := range homes {
		if home != "" && h == home && strings.HasPrefix(id, prefix) {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

// UnregisteredWorkspaces picks, from the runtime's workspaces with the
// factory home that labels each, those home owns whose repo is no longer
// registered, sorted: to tell the lead of, never to remove, since a repo
// left out of the config for a while, or whose folder was renamed, comes
// back to them. prefixes are the registered repos' prefixes, each ending
// in ".". Only an id shaped like a workspace's, a prefix and a kind, is
// ever picked.
func UnregisteredWorkspaces(homes map[string]string, home string, prefixes []string) []string {
	var out []string
	for _, id := range OwnWorkspaces(homes, home, "") {
		shaped, registered := false, false
		for i := 1; i < len(id); i++ {
			if id[i] == '.' && workspaceKind(id[i+1:]) {
				shaped = true
				if slices.Contains(prefixes, id[:i+1]) {
					registered = true
				}
			}
		}
		if shaped && !registered {
			out = append(out, id)
		}
	}
	return out
}

// Refusal says why DecideReuse refused f.
func (f WorkspaceFacts) Refusal(branch string) string {
	if f.HeadIn {
		return fmt.Sprintf("the bead's workspace cannot fast-forward to origin/%s: it has uncommitted changes", branch)
	}
	return fmt.Sprintf("the bead's workspace cannot fast-forward to origin/%s: they diverged", branch)
}

// AllowWorkflows is the bead label that lets a run's change touch .github/.
const AllowWorkflows = beadtype.AllowWorkflows

// GuardWorkflows returns the files under .github/ in touched, the files a
// PR changes, unless the bead's labels allow it: workflows run with the
// repository's secrets on GitHub, so a change to them is the lead's to allow.
func GuardWorkflows(touched, labels []string) []string {
	if slices.Contains(labels, AllowWorkflows) {
		return nil
	}
	var out []string
	for _, f := range touched {
		if f == ".github" || strings.HasPrefix(f, ".github/") {
			out = append(out, f)
		}
	}
	return out
}

// WorkflowQuestion asks the lead about a change to files under .github/
// that GuardWorkflows held back.
func WorkflowQuestion(files []string) *contract.Question {
	shown := files
	if len(shown) > 5 {
		shown = append(slices.Clone(shown[:5]), fmt.Sprintf("and %d more", len(files)-5))
	}
	return &contract.Question{
		Proposal: "The change edits the repository's CI workflows, which run with its secrets. I'll take those edits out and hand the rest over.",
		Ask:      "The run's commits change " + strings.Join(shown, ", ") + ", and the bead was not queued as one that changes CI workflows. Nothing was pushed.",
		Options: []contract.Option{
			{Choice: "Take the workflow edits out", Consequence: "the next run reverts them and hands over the rest."},
			{Choice: "Allow them", Consequence: "the bead is marked as changing CI workflows, and the next run hands the change over as it is.", Grant: AllowWorkflows},
		},
		Pick: "A",
		Why:  "a workflow change is rarely what a bead is for, and it runs with the repository's secrets.",
	}
}
