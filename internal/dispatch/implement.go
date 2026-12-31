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
		d.recordBeadEvent(r, events.Event{Bead: lr.bead.ID, Title: lr.bead.Title, Run: lr.id, Model: lr.start.Model, Event: events.HandedUp, Detail: pipeline.OneLine(out.Outcome.Advanced, 300)})
	}
	if a, ok := act.(pipeline.Reshape); ok {
		if err := d.removeBeadWorkspace(ctx, r, lr.bead.ID); err != nil {
			d.logf("%s %s: removing reshaped bead's workspace: %v", r.Name, lr.bead.ID, err)
		}
		d.recordBeadEvent(r, events.Event{Bead: lr.bead.ID, Title: lr.bead.Title, Run: lr.id, Model: lr.start.Model, Event: events.BeadReshaped, Detail: pipeline.OneLine(a.Reason, 300)})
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
		d.claimLost(lr)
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
	d.recordBeadEvent(r, events.Event{Bead: lr.bead.ID, Title: lr.bead.Title, Run: lr.id, Model: lr.start.Model, Event: events.BeadClosed, Detail: c.Detail})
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
		d.recordBeadEvent(r, eventFiled(id, s.Title, from))
		if escape != nil {
			d.recordBeadEvent(r, pipeline.EscapeEvent(id, s.Title, *escape))
		}
	}
	return ids, filed, nil
}
