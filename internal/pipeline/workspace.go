package pipeline

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/ericschaal/factory/internal/beads/beadtype"
)

// DependencyFile selects cache invalidators across package managers,
// including nested workspaces. Setup itself can read the entire project.
func DependencyFile(name string) bool {
	base := path.Base(name)
	switch base {
	case "package.json", "npm-shrinkwrap.json", "Gemfile", "Podfile", "Cargo.toml",
		"go.mod", "go.sum", "go.work", "go.work.sum", "pyproject.toml", "requirements.txt",
		"gradle-wrapper.properties", "libs.versions.toml", "build.gradle", "build.gradle.kts",
		".tool-versions", "mise.toml", ".mise.toml", "Package.resolved":
		return true
	}
	return strings.HasSuffix(base, ".lock") || strings.HasSuffix(base, ".lockb") ||
		strings.HasSuffix(base, ".lockfile") || strings.HasSuffix(base, "-lock.json") ||
		strings.HasSuffix(base, "-lock.yaml") || strings.HasPrefix(base, ".") && strings.HasSuffix(base, "-version")
}

var (
	templateDigest = regexp.MustCompile(`^[a-f0-9]{64}$`)
	templateBuild  = regexp.MustCompile(`^build\.[a-f0-9]{64}-[a-f0-9]{64}$`)
)

// SupersededTemplate only matches stopped copies in this repo's cache.
func SupersededTemplate(name, prefix, current string, running bool) bool {
	digest, ok := strings.CutPrefix(name, prefix)
	return !running && ok && templateDigest.MatchString(digest) && name != current
}

// TemplateBuild distinguishes an interrupted build from a bead in a repo named build.
func TemplateBuild(id string) bool { return templateBuild.MatchString(id) }

// LeftoverBranches picks, from the local branch names, the beads whose
// bead/<id> branch to clean up: a closed bead's branch, left behind when the
// cleanup on drop or merge failed. status holds the status of each bead that
// could be read; a bead not in it is kept.
func LeftoverBranches(branches []string, status map[string]string) []string {
	var out []string
	for _, br := range branches {
		id, ok := strings.CutPrefix(br, "bead/")
		if ok && id != "" && status[id] == beadtype.StatusClosed {
			out = append(out, id)
		}
	}
	return out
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
// probe's with its scope; a repo has one workspace that its planning rounds
// (refinement and replan) share.
const (
	WorkspaceBead     = "bead."
	WorkspaceReview   = "review."
	WorkspaceProbe    = "probe."
	WorkspacePlanning = "refine" // value kept so existing workspaces are still recognised and swept
	// WorkspaceSession is the live plan session's: no dispatcher's, so not
	// one of workspaceKind's, and removed by the next session.
	WorkspaceSession = "plan"
)

// workspaceKind reports whether rest, an id with its repo's prefix cut off,
// names a workspace of one of the kinds.
func workspaceKind(rest string) bool {
	if rest == WorkspacePlanning {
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

// WorkspacesToSweep selects owned workspaces that no run resumes at startup,
// in registered repo order and then in the order listed for each repo.
func WorkspacesToSweep(owned, prefixes []string) []string {
	var out []string
	for _, prefix := range prefixes {
		for _, id := range owned {
			if strings.HasPrefix(id, prefix+WorkspaceReview) ||
				strings.HasPrefix(id, prefix+WorkspaceProbe) ||
				id == prefix+WorkspacePlanning {
				out = append(out, id)
			}
		}
	}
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
