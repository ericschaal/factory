package dispatch

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/ericschaal/factory/internal/container"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/github"
	"github.com/ericschaal/factory/internal/pipeline"
)

// prepareImplement readies the bead's workspace on its branch (the
// dispatcher runs none of the repo's code), and gathers what the run needs:
// the bead, what the factory knows is broken (the checks red on the base
// branch and the beads that own a breakage), and in changes mode why it is back (the review's items, the
// failed checks with their logs, or an update from the base, which the
// workspace starts merging here).
func (d *Dispatcher) prepareImplement(ctx context.Context, lr *liveRun, s pipeline.State) (*implementJob, map[string]string, error) {
	r := lr.repo
	b, err := r.BD.Show(ctx, lr.bead.ID)
	if err != nil {
		return nil, nil, err
	}
	var pr *github.PR
	if lr.start.Mode == contract.ModeChanges {
		if pr, err = r.findPR(ctx, b, s.PR); err != nil {
			return nil, nil, err
		}
	}
	branch := "bead/" + b.ID
	if pr != nil {
		branch = pr.HeadRefName
	}
	if err := r.fetch(ctx); err != nil {
		return nil, nil, err
	}
	if err := r.syncMirror(ctx); err != nil {
		return nil, nil, err
	}
	base := r.Branch()
	baseAt, err := r.Git.Head(ctx, "refs/remotes/origin/"+base)
	if err != nil {
		return nil, nil, err
	}
	start, isNew, err := d.readyWorkspace(ctx, r, b.ID, branch, base, baseAt)
	if err != nil {
		return nil, nil, err
	}
	// A session is resumed only in the workspace it ran in, which holds it:
	// a new one has none.
	if isNew {
		lr.start.Session = ""
	}
	rules, _, err := r.Git.Show(ctx, start, "AGENTS.md")
	if err != nil {
		return nil, nil, err
	}
	notClosed, err := r.BD.List(ctx, "", "")
	if err != nil {
		return nil, nil, err
	}
	answers, err := r.answers(b.ID, s)
	if err != nil {
		return nil, nil, err
	}
	d.mu.Lock()
	mainRed := slices.Clone(d.mainFailed[r.Name])
	d.mu.Unlock()
	in := contract.ImplementInput{
		Bead:     contract.Bead{ID: b.ID, Title: b.Title, Type: b.Type, Description: b.Description, Design: b.Design},
		Criteria: contract.ParseCriteria(b.AcceptanceCriteria),
		Mode:     lr.start.Mode, Branch: branch, Base: base, Worktree: d.jobWorkspace(r).RepoDir(beadWS(r, b.ID)),
		Answer: s.Answer, Answers: answers, Test: r.Config().Test, Rules: rules,
		HandUp: pipeline.CanHandUp(b, r.Config().Models, lr.start.Model), HandedUp: s.HandedUp,
		StoppedModel: pipeline.StoppedModel(isNew, s.Stopped, lr.start.Session),
		Start:        start, Limit: d.Timeout,
		MainRed: mainRed, Known: pipeline.KnownBroken(notClosed, b.ID),
	}
	if pr != nil && pr.State == github.PROpen {
		in.PR = &contract.PR{Number: pr.Number, URL: pr.URL, Title: pr.Title, Body: pr.Body, Base: base, Head: pr.HeadRefOid}
	}
	if in.Mode == contract.ModeChanges {
		if err := d.changesInputs(ctx, r, b.ID, pr, s, base, baseAt, &in); err != nil {
			return nil, nil, err
		}
	}
	return &implementJob{In: in}, map[string]string{"brief.md": in.Brief()}, nil
}

// changesInputs gathers, into in, why bead is back in changes mode as
// s.Changes says: the review's items on pr, the failed checks with their
// logs, or the base branch at baseAt merged into its workspace.
func (d *Dispatcher) changesInputs(ctx context.Context, r *Repo, bead string, pr *github.PR, s pipeline.State, base, baseAt string, in *contract.ImplementInput) error {
	switch s.Changes {
	case pipeline.ChangesReview:
		if pr != nil {
			in.Items = pipeline.Reviews(s, pr.URL, d.reviewRounds).Earlier
		}
	case pipeline.ChangesCI:
		if pr != nil {
			in.Failed = d.failedChecks(ctx, r, pr)
		}
		// The checks may have failed on a base that has moved on, fixed
		// since: the author works on the base as it is now, so it never
		// has to wait for main or ask the lead to update the branch.
		merged, err := d.mergeBase(ctx, r, bead, base, baseAt)
		if err != nil {
			return err
		}
		if merged != container.MergeUpToDate {
			in.Merge = merged
		}
	case pipeline.ChangesUpdate:
		merged, err := d.mergeBase(ctx, r, bead, base, baseAt)
		if err != nil {
			return err
		}
		in.Merge = container.MergeClean
		if merged == container.MergeConflicts {
			in.Merge = container.MergeConflicts
		}
	}
	return nil
}

// mergeBase merges the base branch, at baseAt, into the bead's workspace,
// committing as the repo's git identity: container.MergeClean,
// MergeConflicts (left for the run to resolve) or MergeUpToDate.
func (d *Dispatcher) mergeBase(ctx context.Context, r *Repo, bead, base, baseAt string) (string, error) {
	name, email := r.Git.Identity(ctx)
	return d.jobWorkspace(r).Merge(ctx, r, beadWS(r, bead), base, baseAt, name, email)
}

// readyWorkspace makes sure bead has a workspace with branch checked out,
// keeping the one it has as pipeline.DecideReuse says, and returns the
// branch's head there, read on the host, and whether the workspace is new:
// one without an earlier run's work or session. A new one starts at origin's
// branch, else at baseAt, the base branch's head, which its baseRef records.
func (d *Dispatcher) readyWorkspace(ctx context.Context, r *Repo, bead, branch, base, baseAt string) (string, bool, error) {
	ws := beadWS(r, bead)
	_, previous, err := d.previousWorkspace(ctx, r, ws)
	if err != nil {
		return "", false, err
	}
	if slices.Contains(previous, ws) {
		return "", false, fmt.Errorf("%s has a saved workspace on the previous runtime, recover its work before switching", ws)
	}
	exists, err := d.jobWorkspace(r).Exists(ctx, ws)
	if err != nil {
		return "", false, err
	}
	ref := "refs/remotes/origin/" + branch
	remoteHead, remoteHas, err := r.Git.LookupRef(ctx, ref)
	if err != nil {
		return "", false, fmt.Errorf("read %s: %w", ref, err)
	}
	// A workspace whose clone step stopped halfway has none: the step makes
	// one then, as for a new workspace.
	made, err := d.jobWorkspace(r).Clone(ctx, r, ws, branch, base)
	if err != nil {
		return "", false, err
	}
	if exists && !made {
		head, err := d.reuseWorkspace(ctx, r, bead, branch, remoteHead, remoteHas)
		return head, false, err
	}
	// The clone came from the mirror just synced, whose base branch is at
	// baseAt.
	if err := r.Git.UpdateRef(ctx, baseRef(bead), baseAt); err != nil {
		return "", false, err
	}
	if remoteHas {
		return remoteHead, true, nil
	}
	return baseAt, true, nil
}

// reuseWorkspace readies bead's existing workspace for a run as
// pipeline.DecideReuse says, given origin's branch head remoteHead, if
// remoteHas, and returns the branch's head there.
func (d *Dispatcher) reuseWorkspace(ctx context.Context, r *Repo, bead, branch, remoteHead string, remoteHas bool) (string, error) {
	ws := beadWS(r, bead)
	head, err := d.harvest(ctx, r, bead, branch)
	if err != nil {
		return "", err
	}
	f := pipeline.WorkspaceFacts{Exists: true, RemoteHas: remoteHas}
	if f.RemoteHas {
		if f.RemoteIn, err = r.Git.IsAncestor(ctx, remoteHead, head); err != nil {
			return "", err
		}
		if f.HeadIn, err = r.Git.IsAncestor(ctx, head, remoteHead); err != nil {
			return "", err
		}
		if !f.RemoteIn && f.HeadIn {
			if f.Clean, err = d.jobWorkspace(r).Clean(ctx, r, ws); err != nil {
				return "", err
			}
		}
	}
	switch pipeline.DecideReuse(f) {
	case pipeline.ReuseRefuse:
		return "", errors.New(f.Refusal(branch))
	case pipeline.ReuseForward:
		name, email := r.Git.Identity(ctx)
		merged, err := d.jobWorkspace(r).Merge(ctx, r, ws, branch, remoteHead, name, email)
		if err != nil {
			return "", err
		}
		if merged == container.MergeConflicts {
			return "", fmt.Errorf("the bead's workspace did not fast-forward to origin/%s", branch)
		}
		return d.harvest(ctx, r, bead, branch)
	}
	return head, nil
}
