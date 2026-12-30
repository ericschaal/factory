package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/container"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/github"
	"github.com/ericschaal/factory/internal/gitx"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
	"github.com/ericschaal/factory/internal/schema"
)

// An implement run (new or changes) edits, commits and tests in the bead's
// workspace and returns a contract.Implement. The dispatcher fetches the
// branch from the workspace as a bundle into its own repository, checks it
// against the result, pushes it from there, opens the PR or answers the
// review on it, files the discovered beads, writes the record and moves the
// bead to CI.

var implementSchema = schema.For[contract.Implement]()

// implementJob is an implement run: its input, and its result once checked.
type implementJob struct {
	In  contract.ImplementInput `json:"input"`
	out contract.Implement
	wt  contract.Worktree
}

func (j *implementJob) skill() string            { return runrec.SkillImplement }
func (j *implementJob) mode() string             { return j.In.Mode }
func (j *implementJob) workdir() string          { return j.In.Worktree }
func (j *implementJob) schema() string           { return implementSchema }
func (j *implementJob) workspace(r *Repo) string { return beadWS(r, j.In.Bead.ID) }
func (j *implementJob) inputs() []string         { return []string{"brief.md"} }

// cleanup keeps the workspace: the bead keeps it until it closes.
func (j *implementJob) cleanup(*Dispatcher, *Repo) {}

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
	var stoppedModel string
	if !isNew && s.Stopped != nil {
		if m := strings.TrimSpace(s.Stopped.Model); m != "" {
			resumingStopped := s.Stopped.Session != "" && lr.start.Session == s.Stopped.Session
			if !resumingStopped {
				stoppedModel = m
			}
		}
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
		Mode:     lr.start.Mode, Branch: branch, Base: base, Worktree: d.Workspace.RepoDir(beadWS(r, b.ID)),
		Answer: s.Answer, Answers: answers, Test: r.Config().Test, Rules: rules,
		HandUp: pipeline.CanHandUp(b, r.Config().Models, lr.start.Model), HandedUp: s.HandedUp,
		StoppedModel: stoppedModel, Start: start, Limit: d.Timeout,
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
	return d.Workspace.Merge(ctx, r, beadWS(r, bead), base, baseAt, name, email)
}

// readyWorkspace makes sure bead has a workspace with branch checked out,
// keeping the one it has as pipeline.DecideReuse says, and returns the
// branch's head there, read on the host, and whether the workspace is new:
// one without an earlier run's work or session. A new one starts at origin's
// branch, else at baseAt, the base branch's head, which its baseRef records.
func (d *Dispatcher) readyWorkspace(ctx context.Context, r *Repo, bead, branch, base, baseAt string) (string, bool, error) {
	ws := beadWS(r, bead)
	exists, err := d.Workspace.Exists(ctx, ws)
	if err != nil {
		return "", false, err
	}
	remoteHead, remoteErr := r.Git.Head(ctx, "refs/remotes/origin/"+branch)
	// A workspace whose clone step stopped halfway has none: the step makes
	// one then, as for a new workspace.
	made, err := d.Workspace.Clone(ctx, r, ws, branch, base)
	if err != nil {
		return "", false, err
	}
	if exists && !made {
		head, err := d.reuseWorkspace(ctx, r, bead, branch, remoteHead, remoteErr == nil)
		return head, false, err
	}
	// The clone came from the mirror just synced, whose base branch is at
	// baseAt.
	if err := r.Git.UpdateRef(ctx, baseRef(bead), baseAt); err != nil {
		return "", false, err
	}
	if remoteErr == nil {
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
			if f.Clean, err = d.Workspace.Clean(ctx, r, ws); err != nil {
				return "", err
			}
		}
	}
	switch pipeline.DecideReuse(f) {
	case pipeline.ReuseRefuse:
		return "", errors.New(f.Refusal(branch))
	case pipeline.ReuseForward:
		name, email := r.Git.Identity(ctx)
		merged, err := d.Workspace.Merge(ctx, r, ws, branch, remoteHead, name, email)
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

func (j *implementJob) check(ctx context.Context, d *Dispatcher, r *Repo, raw []byte) error {
	out, err := schema.Decode[contract.Implement](raw)
	if err != nil {
		return err
	}
	wt, err := j.state(ctx, d, r)
	if err != nil {
		return harvestErr{err}
	}
	if err := out.Check(j.In, wt); err != nil {
		return err
	}
	j.out, j.wt = out, wt
	return nil
}

// state is what the run left: its branch's head and how far it is ahead of
// the base, from what the host fetched, and the workspace's hint that
// nothing is uncommitted.
func (j *implementJob) state(ctx context.Context, d *Dispatcher, r *Repo) (contract.Worktree, error) {
	var wt contract.Worktree
	head, err := d.harvest(ctx, r, j.In.Bead.ID, j.In.Branch)
	if err != nil {
		return wt, err
	}
	ahead, err := r.Git.Ahead(ctx, "refs/remotes/origin/"+j.In.Base, head)
	if err != nil {
		return wt, err
	}
	clean, err := d.Workspace.Clean(ctx, r, beadWS(r, j.In.Bead.ID))
	if err != nil {
		return wt, err
	}
	return contract.Worktree{Head: head, Clean: clean, Ahead: ahead}, nil
}

// apply files the discovered beads and acts on the result as
// pipeline.DecideImplement says; a done result moving on is pushed first,
// and opens the PR or rewrites its body and answers the review on it.
func (j *implementJob) apply(ctx context.Context, d *Dispatcher, lr *liveRun, b *beads.Bead, s pipeline.State) error {
	r, in, out := lr.repo, j.In, j.out
	filed, discovered, err := d.fileDiscovered(ctx, r, lr.bead.ID, out.Discovered, s.Discovered)
	if err != nil {
		return err
	}
	prURL := ""
	if in.PR != nil {
		prURL = in.PR.URL
	}
	var held, touched []string
	if out.Outcome.Kind == contract.OutcomeDone {
		from, err := r.Git.PRBase(ctx, j.wt.Head, "refs/remotes/origin/"+in.Base)
		if err != nil {
			return err
		}
		touched, err = r.Git.Touched(ctx, from, j.wt.Head)
		if err != nil {
			return err
		}
		held = pipeline.GuardWorkflows(touched, lr.bead.Labels)
	}
	act, handoff := pipeline.DecideImplement(lr.bead.Stage(), s, out, held)
	var u beads.Update
	outcome := beads.StatusClosed
	if _, closeBead := act.(pipeline.Close); !closeBead {
		u, outcome, err = actionUpdate(b, s, act)
		if rs, reshape := act.(pipeline.Reshape); reshape && err != nil {
			act, handoff = pipeline.ReshapeRefused(rs.Reason, err)
			u, outcome, err = actionUpdate(b, s, act)
		}
		if err != nil {
			return err
		}
	}
	question := out.Outcome.Question
	if e, ok := act.(pipeline.Escalate); ok {
		question = e.Question
	}
	var published []string
	if _, moves := act.(pipeline.Move); moves {
		if out.Outcome.Kind == contract.OutcomeDone {
			published, err = j.publicationPaths(lr, touched)
			if err != nil {
				return err
			}
		}
		if prURL, err = j.handOver(ctx, lr, filed, prURL); err != nil {
			return err
		}
	}
	w := runrec.Write{Run: lr.id, Skill: runrec.SkillImplement, Mode: in.Mode, Model: lr.start.Model, Session: lr.session,
		Started: lr.started, Ended: d.Now(), Outcome: outcome, PR: prURL, Head: j.wt.Head, ObservedPaths: published,
		Handoff: handoff, Question: question, Implement: &out, Discovered: discovered}
	if c, ok := act.(pipeline.Close); ok {
		return d.closeAfterImplement(ctx, lr, s, c, w)
	}
	if released, err := d.releaseTo(ctx, lr, s, u, &w); !released {
		return err
	}
	if out.Outcome.Kind == contract.OutcomeAdvanced {
		_ = r.Log.Add(events.Event{Bead: lr.bead.ID, Title: lr.bead.Title, Run: lr.id, Model: lr.start.Model, Event: events.HandedUp, Detail: pipeline.OneLine(out.Outcome.Advanced, 300)})
	}
	if a, ok := act.(pipeline.Reshape); ok {
		if err := d.removeBeadWorkspace(ctx, r, lr.bead.ID); err != nil {
			d.logf("%s %s: removing reshaped bead's workspace: %v", r.Name, lr.bead.ID, err)
		}
		_ = r.Log.Add(events.Event{Bead: lr.bead.ID, Title: lr.bead.Title, Run: lr.id, Model: lr.start.Model, Event: events.BeadReshaped, Detail: pipeline.OneLine(a.Reason, 300)})
	}
	d.ended(ctx, lr, w, "")
	return nil
}

func (d *Dispatcher) closeAfterImplement(ctx context.Context, lr *liveRun, s pipeline.State, c pipeline.Close, w runrec.Write) error {
	r := lr.repo
	// Guard on the run still holding the claim, keeping the claim until
	// Close succeeds so a failed close retries on the next tick or after
	// a restart.
	u := beads.Update{IfStatus: beads.StatusInProgress, IfAssignee: beads.Ptr(lr.id), Status: beads.StatusInProgress}
	switch err := d.commit(ctx, r, lr.bead.ID, lr.id, s, &w, u); {
	case errors.Is(err, beads.ErrGuard):
		lr.claimLost()
		return nil
	case err != nil:
		return err
	}
	if err := d.closeBead(ctx, r, lr.bead.ID, lr.id, c.Reason); err != nil {
		return err
	}
	if err := d.removeBeadWorkspace(ctx, r, lr.bead.ID); err != nil {
		d.logf("%s %s: removing closed bead's workspace: %v", r.Name, lr.bead.ID, err)
	}
	_ = r.Log.Add(events.Event{Bead: lr.bead.ID, Title: lr.bead.Title, Run: lr.id, Model: lr.start.Model, Event: events.BeadClosed, Detail: c.Detail})
	d.ended(ctx, lr, w, "")
	return nil
}

// publicationPaths pins the diff before pushing. If the claim release fails,
// even a restarted dispatcher needs the original paths for this head after
// another fetch moves the merge base. The workflow guard uses fresh Git data.
func (j *implementJob) publicationPaths(lr *liveRun, touched []string) ([]string, error) {
	name := "paths-" + j.wt.Head + ".json"
	path := filepath.Join(runDir(lr.repo, lr.id), name)
	raw, err := os.ReadFile(path)
	if err == nil {
		var paths []string
		if json.Unmarshal(raw, &paths) == nil {
			return paths, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	raw, err = json.Marshal(touched)
	if err != nil {
		return nil, err
	}
	if err := writeRunFiles(lr.repo, lr.id, map[string]string{name + ".tmp": string(raw)}); err != nil {
		return nil, err
	}
	return touched, os.Rename(path+".tmp", path)
}

// handOver updates the PR, at prURL so far, for a result that moves the
// bead on: a done result is published, and a flaky one whose checks fail
// the same on the base says so in the PR body, which the reviewer reads and
// the author cannot edit. It returns the PR's URL.
func (j *implementJob) handOver(ctx context.Context, lr *liveRun, filed []string, prURL string) (string, error) {
	if j.out.Outcome.Kind == contract.OutcomeDone {
		return j.publish(ctx, lr, filed)
	}
	if body := j.out.FlakyBody(j.In); body != "" {
		if err := lr.repo.GH.EditBody(ctx, j.In.PR.Number, body); err != nil {
			return "", err
		}
	}
	return prURL, nil
}

// publish pushes the done result's checked commit, records it as the
// workspace's base, opens the PR (or finds the open one) or rewrites its
// body, and answers the review on it once per run. It returns the PR's URL.
func (j *implementJob) publish(ctx context.Context, lr *liveRun, filed []string) (string, error) {
	r, in, out := lr.repo, j.In, j.out
	// The commit checked and guarded, not the ref: a later harvest may
	// have moved that.
	if err := r.Git.PushRef(ctx, j.wt.Head, in.Branch); err != nil {
		if errors.Is(err, gitx.ErrNonFastForward) {
			return "", failRun{"push of " + in.Branch + " was refused (the remote has commits this run lacks): " + pipeline.OneLine(err.Error(), 300)}
		}
		return "", fmt.Errorf("push %s: %w", in.Branch, err)
	}
	// The workspace has what it pushed: the next harvest bundles from there.
	if err := r.Git.UpdateRef(ctx, baseRef(in.Bead.ID), j.wt.Head); err != nil {
		return "", err
	}
	if in.PR == nil {
		pr, err := r.GH.FindPR(ctx, in.Branch)
		if err != nil {
			return "", err
		}
		if pr == nil || pr.State != github.PROpen {
			if pr, err = r.GH.CreatePR(ctx, in.Branch, in.Base, out.Title, out.PRBody(in, filed)); err != nil {
				return "", err
			}
		}
		return pr.URL, nil
	}
	// The reviewer reads the body, and the author cannot edit it.
	if err := r.GH.EditBody(ctx, in.PR.Number, out.PRBody(in, filed)); err != nil {
		return "", err
	}
	if len(in.Items) > 0 {
		marker := "<!-- factory-run: " + lr.id + " -->"
		bodies, err := r.GH.CommentBodies(ctx, in.PR.Number)
		if err != nil {
			return "", err
		}
		if !slices.ContainsFunc(bodies, func(s string) bool { return strings.Contains(s, marker) }) {
			if err := r.GH.Comment(ctx, in.PR.Number, out.Reply(marker)); err != nil {
				return "", err
			}
		}
	}
	return in.PR.URL, nil
}

// fileDiscovered files the run's discovered beads, skipping a title an
// earlier round of the bead filed (known, from its state), whatever that
// bead is called now, and a title any bead has, so a repeated apply files
// each once. They wait for planning: no stage label. It returns their ids,
// and the ones it filed for the record.
func (d *Dispatcher) fileDiscovered(ctx context.Context, r *Repo, from string, specs []contract.BeadSpec, known map[string]string) ([]string, []runrec.Filed, error) {
	if len(specs) == 0 {
		return nil, nil, nil
	}
	all, err := r.BD.List(ctx, beads.StatusAll, "")
	if err != nil {
		return nil, nil, err
	}
	have := map[string]string{}
	for _, b := range all {
		have[strings.ToLower(b.Title)] = b.ID
	}
	ms := d.mergedPRs(r)
	var ids []string
	var filed []runrec.Filed
	for _, s := range specs {
		key := strings.ToLower(s.Title)
		if id, ok := known[key]; ok {
			ids = append(ids, id)
			continue
		}
		if id, ok := have[key]; ok {
			ids = append(ids, id)
			continue
		}
		var acc strings.Builder
		for _, c := range s.Criteria {
			fmt.Fprintf(&acc, "- [ ] %s\n", c)
		}
		sp := beads.Spec{Source: beadtype.FollowUp, Title: s.Title, Type: s.Type, Priority: s.Priority,
			Description: s.Description, Acceptance: acc.String(), Design: s.Design, Deps: []string{beadtype.DiscoveredFrom(from)}}
		escape := pipeline.Trace(&sp, s.Commit, ms)
		id, err := r.BD.File(ctx, actorDispatcher, sp)
		if err != nil {
			return nil, nil, err
		}
		ids = append(ids, id)
		filed = append(filed, runrec.Filed{Title: s.Title, ID: id})
		have[key] = id
		_ = r.Log.Add(eventFiled(id, s.Title, from))
		if escape != nil {
			_ = r.Log.Add(pipeline.EscapeEvent(id, s.Title, *escape))
		}
	}
	return ids, filed, nil
}
