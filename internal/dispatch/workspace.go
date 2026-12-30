package dispatch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/pipeline"
)

// Workspace is where unconfined runs work: a clone of the repo's mirror that
// only the run and the workspace's own steps touch. The dispatcher's git
// never runs in one. It reads what a run made from a bundle the workspace
// writes, fetched into the host repo as hostile input, and pushes from there.
// DockerWorkspace is the real one: a run volume per workspace, each step in a
// container. Tests use a folder per workspace.
type Workspace interface {
	// Exists reports whether workspace id exists.
	Exists(ctx context.Context, id string) (bool, error)
	// Make makes workspace id, if need be, with no clone in it: for an agent
	// command that needs no repo, such as a usage-limit probe.
	Make(ctx context.Context, id string) error
	// Clone gives workspace id, made if need be, a clone of r.Mirror on
	// branch, which starts at the mirror's base branch when the mirror lacks
	// it, and reports whether it made the clone: one that exists is kept.
	Clone(ctx context.Context, r *Repo, id, branch, base string) (bool, error)
	// Merge merges baseCommit, the head of base in the mirror, into the
	// workspace's branch, as name <email>: container.MergeClean,
	// MergeConflicts (left for the run to resolve) or MergeUpToDate.
	Merge(ctx context.Context, r *Repo, id, base, baseCommit, name, email string) (string, error)
	// Prepare readies spec to run an agent in workspace id, signed in to
	// providers, with the host files inputs delivered where InputPath says
	// the run sees them.
	Prepare(ctx context.Context, r *Repo, id string, providers []string, spec *agent.Spec, inputs []string) error
	// PinRules puts the rules the agents load by themselves as they are on
	// base in place of the clone's (container.PinRulesScript).
	PinRules(ctx context.Context, r *Repo, id, base string) error
	// RepoDir is where a run in workspace id sees its clone.
	RepoDir(id string) string
	// InputPath is where a run in workspace id sees the input file, a host path.
	InputPath(id, file string) string
	// Clean is the workspace's hint that its clone has nothing uncommitted:
	// the run's own config decides what git shows, so it is never a fact.
	Clean(ctx context.Context, r *Repo, id string) (bool, error)
	// Bundle writes a git bundle of baseCommit..branch from workspace id to
	// file, which it creates, and reports true; when branch has no commits
	// past baseCommit it writes none and returns branch's head, as the
	// workspace has it.
	Bundle(ctx context.Context, r *Repo, id, branch, baseCommit, file string) (bool, string, error)
	// Remove removes workspace id; one that is gone is fine.
	Remove(ctx context.Context, id string) error
	// List lists this dispatcher's workspaces (pipeline.OwnWorkspaces) whose
	// ids start with prefix.
	List(ctx context.Context, prefix string) ([]string, error)
	// Homes lists every workspace on the runtime, any factory home's, with
	// the home that labels it, "" for none.
	Homes(ctx context.Context) (map[string]string, error)
	// Owner is the factory home that labels this dispatcher's workspaces.
	Owner() string
	// Sweep removes what this dispatcher's runs left going when it stopped
	// without cleaning up, and readies what runs share.
	Sweep(ctx context.Context) error
}

// Workspace ids: one per bead for implement runs, kept until the bead closes
// (pipeline.LeftoverWorkspaces); one per review and one shared by planning
// rounds (refinement and replan), fresh each time. Each starts with the repo,
// since docker volumes are shared by every repo, and goes on with its kind.
func wsPrefix(r *Repo) string              { return config.WorkspaceName(r.Name) + "." }
func beadWS(r *Repo, bead string) string   { return wsPrefix(r) + pipeline.WorkspaceBead + bead }
func reviewWS(r *Repo, bead string) string { return wsPrefix(r) + pipeline.WorkspaceReview + bead }
func planningWS(r *Repo) string            { return wsPrefix(r) + pipeline.WorkspacePlanning }
func sessionWS(r *Repo) string             { return wsPrefix(r) + pipeline.WorkspaceSession }
func probeWS(r *Repo, scope string) string {
	return wsPrefix(r) + pipeline.WorkspaceProbe + config.WorkspaceName(scope)
}

// Host refs of a bead's workspace: headRef holds its branch's head as last
// fetched from it; baseRef what a bundle of its branch starts from, a commit
// its clone has: the base branch's head in the mirror it was just cloned
// from, then each head pushed from it. A run that pruned that commit makes
// the bundle step fail, and is told so.
func headRef(bead string) string { return "refs/factory/head/" + bead }
func baseRef(bead string) string { return "refs/factory/base/" + bead }

// syncMirror brings r's mirror up to date with what r last fetched.
func (r *Repo) syncMirror(ctx context.Context) error {
	if r.Mirror == "" {
		return errors.New("the repo has no mirror folder")
	}
	return r.Git.SyncMirror(ctx, r.Mirror)
}

// harvestErr is a failure to read a run's work from its workspace. One
// pipeline.RetryHarvest finds no fault of the run's is tried again later;
// any other, the run's branch gone or unreadable, goes back to the run.
type harvestErr struct{ error }

func (h harvestErr) Unwrap() error { return h.error }

// harvest fetches the branch of bead's workspace into headRef and returns
// its head, read from the host repo, or pipeline.NoCommitsHead when it has
// no commits past the workspace's base.
func (d *Dispatcher) harvest(ctx context.Context, r *Repo, bead, branch string) (string, error) {
	base, err := r.Git.Head(ctx, baseRef(bead))
	if err != nil {
		return "", fmt.Errorf("the base of %s's workspace: %w", bead, err)
	}
	tmp, err := os.MkdirTemp("", "factory-bundle-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	file := filepath.Join(tmp, "run.bundle")
	commits, at, err := d.Workspace.Bundle(ctx, r, beadWS(r, bead), branch, base, file)
	if err != nil {
		return "", fmt.Errorf("bundling %s's work: %w", bead, err)
	}
	if !commits {
		head, err := pipeline.NoCommitsHead(branch, base, at)
		if err != nil {
			return "", err
		}
		return head, r.Git.UpdateRef(ctx, headRef(bead), head)
	}
	if err := r.Git.FetchBundle(ctx, file, branch, headRef(bead)); err != nil {
		return "", fmt.Errorf("fetching %s's work: %w", bead, err)
	}
	return r.Git.Head(ctx, headRef(bead))
}

// removeBeadWorkspace removes bead's workspace and its host refs.
func (d *Dispatcher) removeBeadWorkspace(ctx context.Context, r *Repo, bead string) error {
	if err := d.Workspace.Remove(ctx, beadWS(r, bead)); err != nil {
		return err
	}
	return errors.Join(r.Git.DeleteRef(ctx, headRef(bead)), r.Git.DeleteRef(ctx, baseRef(bead)))
}

// removeBead removes what a bead that is done with has left: its workspace,
// its host refs and its branches (gitx.Repo.RemoveBranch).
func (d *Dispatcher) removeBead(ctx context.Context, r *Repo, bead, branch string) error {
	return errors.Join(d.removeBeadWorkspace(ctx, r, bead), r.Git.RemoveBranch(ctx, branch))
}

// prepareSpec readies spec to run in workspace ws with the run's input files,
// named in runDir, on the provider of the run's model.
func (d *Dispatcher) prepareSpec(ctx context.Context, r *Repo, id, ws, model string, spec *agent.Spec, inputs []string) error {
	provider, _ := agentrun.Split(model)
	return d.prepareSignedIn(ctx, r, id, ws, []string{provider}, spec, inputs)
}

// prepareSignedIn is prepareSpec for a run signed in to providers.
func (d *Dispatcher) prepareSignedIn(ctx context.Context, r *Repo, id, ws string, providers []string, spec *agent.Spec, inputs []string) error {
	var files []string
	for _, name := range inputs {
		files = append(files, filepath.Join(runDir(r, id), name))
	}
	name, email := r.Git.Identity(ctx)
	spec.Env = append(spec.Env, "GIT_AUTHOR_NAME="+name, "GIT_AUTHOR_EMAIL="+email,
		"GIT_COMMITTER_NAME="+name, "GIT_COMMITTER_EMAIL="+email)
	return d.Workspace.Prepare(ctx, r, ws, providers, spec, files)
}

// probeSpec readies spec to probe the usage limit on scope in a new
// workspace with no clone, of the first repo whose image it gets: any
// repo's image has the agents, and one repo's may fail to build. It returns
// what removes the workspace.
func (d *Dispatcher) probeSpec(ctx context.Context, scope, provider string, spec *agent.Spec) (func(), error) {
	errs := []error{errors.New("no repo to probe in")}
	for _, r := range d.Repos {
		remove, err := d.probeIn(ctx, r, scope, provider, spec)
		if err == nil {
			return remove, nil
		}
		errs = append(errs, fmt.Errorf("%s: %w", r.Name, err))
	}
	if len(errs) > 1 {
		errs = errs[1:]
	}
	return nil, errors.Join(errs...)
}

// probeIn readies spec to probe the usage limit on scope in a new workspace
// of r's.
func (d *Dispatcher) probeIn(ctx context.Context, r *Repo, scope, provider string, spec *agent.Spec) (func(), error) {
	ws := probeWS(r, scope)
	remove := func() {
		if err := d.Workspace.Remove(context.WithoutCancel(ctx), ws); err != nil {
			d.logf("limit probe %s: removing its workspace: %v", scope, err)
		}
	}
	if err := d.Workspace.Remove(ctx, ws); err != nil {
		return nil, err
	}
	if err := d.Workspace.Make(ctx, ws); err != nil {
		return nil, err
	}
	if err := d.Workspace.Prepare(ctx, r, ws, []string{provider}, spec, nil); err != nil {
		remove()
		return nil, err
	}
	return remove, nil
}

// sweepWorkspaces removes, at the dispatcher's start, what its stopped runs
// left: agent containers, and every repo's review, planning and probe
// workspaces, which no run resumes. It logs, and keeps, its workspaces of
// repos no longer registered (pipeline.UnregisteredWorkspaces).
func (d *Dispatcher) sweepWorkspaces(ctx context.Context) error {
	if err := d.Workspace.Sweep(ctx); err != nil {
		return err
	}
	homes, err := d.Workspace.Homes(ctx)
	if err != nil {
		return err
	}
	own, err := d.Workspace.List(ctx, "")
	if err != nil {
		return err
	}
	var prefixes, gone []string
	for _, r := range d.Repos {
		prefixes = append(prefixes, wsPrefix(r))
		for _, id := range own {
			if strings.HasPrefix(id, wsPrefix(r)+pipeline.WorkspaceReview) || strings.HasPrefix(id, wsPrefix(r)+pipeline.WorkspaceProbe) || id == planningWS(r) {
				gone = append(gone, id)
			}
		}
	}
	var errs []error
	for _, id := range gone {
		errs = append(errs, d.Workspace.Remove(ctx, id))
	}
	if left := pipeline.UnregisteredWorkspaces(homes, d.Workspace.Owner(), prefixes); len(left) > 0 {
		d.logf("workspaces of repos no longer registered, kept: %s (remove one with docker volume rm run-<id> once its repo is gone for good)", strings.Join(left, ", "))
	}
	return errors.Join(errs...)
}

// leftoverWorkspaces is pipeline.LeftoverWorkspaces of the repo's bead
// workspaces. lookUp reads a bead's status into status.
func (d *Dispatcher) leftoverWorkspaces(ctx context.Context, r *Repo, status map[string]string, lookUp func(string)) []string {
	prefix := wsPrefix(r) + pipeline.WorkspaceBead
	ids, err := d.Workspace.List(ctx, prefix)
	if err != nil {
		d.logf("%s: list workspaces: %v", r.Name, err)
		return nil
	}
	var beadsWith []string
	for _, id := range ids {
		b := strings.TrimPrefix(id, prefix)
		lookUp(b)
		beadsWith = append(beadsWith, b)
	}
	return pipeline.LeftoverWorkspaces(beadsWith, status)
}
