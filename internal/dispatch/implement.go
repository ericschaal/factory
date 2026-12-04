package dispatch

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/github"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
	"github.com/ericschaal/factory/internal/schema"
)

// An implement run (new or changes) edits, commits and tests in the bead's
// worktree and returns a contract.Implement. The dispatcher checks the
// worktree against it, pushes, opens the PR or answers the review on it,
// files the discovered beads, writes the record and moves the bead to CI.

var implementSchema = schema.For[contract.Implement]()

// implementJob is an implement run: its input, and its result once checked.
type implementJob struct {
	In  contract.ImplementInput `json:"input"`
	out contract.Implement
	wt  contract.Worktree
	// setUp is the repo's setup command when the worktree is new: the run
	// runs it before the agent starts.
	setUp string
}

func (j *implementJob) skill() string   { return runrec.SkillImplement }
func (j *implementJob) mode() string    { return j.In.Mode }
func (j *implementJob) workdir() string { return j.In.Worktree }
func (j *implementJob) schema() string  { return implementSchema }
func (j *implementJob) tools() []string {
	return []string{"Read", "Edit", "Write", "Grep", "Glob", "Bash"}
}
func (j *implementJob) setup() string { return j.setUp }

// cleanup keeps the worktree: the work in it is the bead's until it merges.
func (j *implementJob) cleanup(*Repo) {}

// prepareImplement readies the bead's worktree on its branch, short of the
// repo's setup command (the run's own goroutine runs that), and gathers what
// the run needs: the bead, and in changes mode why it is back (the review's
// items, the failed checks with their logs, or an update from the base, which
// the dispatcher starts merging here).
func (d *Dispatcher) prepareImplement(ctx context.Context, lr *liveRun, s pipeline.State) (*implementJob, map[string]string, error) {
	r := lr.repo
	b, err := r.BD.Show(ctx, lr.bead.ID)
	if err != nil {
		return nil, nil, err
	}
	var pr *github.PR
	if lr.start.Mode == "changes" {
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
	_, statErr := os.Stat(r.Git.WorktreePath(b.ID))
	fresh := os.IsNotExist(statErr)
	base := r.Cfg.Repo.DefaultBranch
	wt, err := r.Git.PrepareWorktree(ctx, b.ID, branch, base)
	if err != nil {
		return nil, nil, err
	}
	// A stopped run is resumed only in the worktree it left: in a fresh one
	// its edits are gone.
	if fresh && s.Stopped != nil && lr.start.Session == s.Stopped.Session {
		lr.start.Session = ""
	}
	var stoppedModel string
	if !fresh && s.Stopped != nil {
		if m := strings.TrimSpace(s.Stopped.Model); m != "" {
			resumingStopped := s.Stopped.Session != "" && lr.start.Session == s.Stopped.Session
			if !resumingStopped {
				stoppedModel = m
			}
		}
	}
	in := contract.ImplementInput{
		Bead:     contract.Bead{ID: b.ID, Title: b.Title, Description: b.Description, Design: b.Design},
		Criteria: contract.ParseCriteria(b.AcceptanceCriteria),
		Mode:     lr.start.Mode, Branch: branch, Base: base, Worktree: wt,
		Answer: s.Answer, Test: r.Cfg.Commands.Test, Setup: r.Cfg.Commands.Setup, Rules: readRules(wt),
		HandUp: pipeline.CanHandUp(b, r.Cfg.Models, lr.start.Model), HandedUp: s.HandedUp,
		StoppedModel: stoppedModel,
	}
	st, err := r.Git.WorktreeState(ctx, wt, "origin/"+base)
	if err != nil {
		return nil, nil, err
	}
	in.Start = st.Head
	if pr != nil && pr.State == github.PROpen {
		in.PR = &contract.PR{Number: pr.Number, URL: pr.URL, Title: pr.Title, Body: pr.Body, Base: base, Head: pr.HeadRefOid}
	}
	if in.Mode == "changes" {
		switch s.Changes {
		case pipeline.ChangesReview:
			if pr != nil {
				in.Items = pipeline.Reviews(s, pr.URL, r.Cfg.Review.MaxRounds).Earlier
			}
		case pipeline.ChangesCI:
			if pr != nil {
				for _, c := range github.Evaluate(pr.Checks, r.Cfg.Repo.RequiredChecks).Failed {
					f := contract.CIFailed{Check: c.Label(), Link: c.Link()}
					if id := c.RunID(); id != 0 {
						f.Log, _ = r.GH.FailedLog(ctx, id, 150)
					}
					in.Failed = append(in.Failed, f)
				}
			}
		case pipeline.ChangesUpdate:
			conflicts, err := r.Git.MergeBase(ctx, wt, "origin/"+base)
			if err != nil {
				return nil, nil, err
			}
			in.Merge = "clean"
			if conflicts {
				in.Merge = "conflicts"
			}
		}
	}
	j := &implementJob{In: in}
	if fresh {
		j.setUp = in.Setup
	}
	return j, map[string]string{"brief.md": in.Brief()}, nil
}

func (j *implementJob) check(ctx context.Context, r *Repo, raw []byte) error {
	out, err := schema.Decode[contract.Implement](raw)
	if err != nil {
		return err
	}
	st, err := r.Git.WorktreeState(ctx, j.In.Worktree, "origin/"+j.In.Base)
	if err != nil {
		return err
	}
	wt := contract.Worktree{Head: st.Head, Clean: st.Clean, Ahead: st.Ahead}
	if err := out.Check(j.In, wt); err != nil {
		return err
	}
	j.out, j.wt = out, wt
	return nil
}

// apply hands the work on. done: push, open the PR or rewrite its body and
// answer the review on it, file the discovered beads, record, and on to CI;
// a branch pipeline.PushHold holds is not pushed, and the lead is asked. flaky: record the
// claim (the CI triage reruns the jobs), and on to CI. escalate: record and
// ask the lead; the work stays in the worktree. advanced: record and label
// the bead tier:advanced at its stage; the work stays in the worktree.
func (j *implementJob) apply(ctx context.Context, d *Dispatcher, lr *liveRun, s pipeline.State) error {
	r, in, out := lr.repo, j.In, j.out
	filed, err := d.fileDiscovered(ctx, r, lr.bead.ID, out.Discovered)
	if err != nil {
		return err
	}
	prURL := ""
	if in.PR != nil {
		prURL = in.PR.URL
	}
	var changed []string
	if out.Outcome == "done" {
		// The run could write the local origin/<base>, the shared .git being
		// its to commit through: read the base from the remote again.
		if err := r.fetch(ctx); err != nil {
			return err
		}
		if changed, err = r.Git.BranchPaths(ctx, "origin/"+in.Base, j.wt.Head); err != nil {
			return err
		}
	}
	act, handoff := pipeline.DecideImplement(lr.bead, out, changed)
	var question *contract.Question
	if ask, ok := act.(pipeline.Escalate); ok {
		question = ask.Question
	}
	if _, handedOn := act.(pipeline.Move); handedOn && out.Outcome == "done" {
		if err := r.Git.Push(ctx, in.Worktree, in.Branch); err != nil {
			return failRun{"push of " + in.Branch + " was refused (the remote has commits this run lacks): " + oneLine(err.Error(), 300)}
		}
		if in.PR == nil {
			pr, err := r.GH.FindPR(ctx, in.Branch)
			if err != nil {
				return err
			}
			if pr == nil || pr.State != github.PROpen {
				if pr, err = r.GH.CreatePR(ctx, in.Branch, in.Base, out.Title, out.PRBody(in, filed)); err != nil {
					return err
				}
			}
			prURL = pr.URL
		} else {
			// The reviewer reads the body, and the author cannot edit it.
			if err := r.GH.EditBody(ctx, in.PR.Number, out.PRBody(in, filed)); err != nil {
				return err
			}
		}
		if in.PR != nil && len(in.Items) > 0 {
			marker := "<!-- factory-run: " + lr.id + " -->"
			bodies, err := r.GH.CommentBodies(ctx, in.PR.Number)
			if err != nil {
				return err
			}
			if !slices.ContainsFunc(bodies, func(s string) bool { return strings.Contains(s, marker) }) {
				if err := r.GH.Comment(ctx, in.PR.Number, out.Reply(in, marker)); err != nil {
					return err
				}
			}
		}
	}
	w := runrec.Write{Run: lr.id, Skill: runrec.SkillImplement, Mode: in.Mode, Model: lr.start.Model, Session: lr.session,
		Started: lr.started, Ended: d.Now(), Outcome: outcome(act), PR: prURL, Head: j.wt.Head,
		Handoff: handoff, Question: question, Implement: &out}
	if err := d.releaseTo(ctx, lr, s, act, &w); err != nil {
		return err
	}
	if out.Outcome == contract.OutcomeAdvanced {
		_ = r.Log.Add(events.Event{Bead: lr.bead.ID, Title: lr.bead.Title, Run: lr.id, Model: lr.start.Model, Event: events.HandedUp, Detail: oneLine(out.Advanced, 300)})
	}
	d.ended(ctx, lr, w, "")
	return nil
}

// fileDiscovered files the run's discovered beads, skipping a title already
// filed, so a repeated apply files each once. They wait for planning: no
// stage label. It returns their ids.
func (d *Dispatcher) fileDiscovered(ctx context.Context, r *Repo, from string, specs []contract.BeadSpec) ([]string, error) {
	if len(specs) == 0 {
		return nil, nil
	}
	all, err := r.BD.List(ctx, "open,in_progress,blocked,deferred,closed", "")
	if err != nil {
		return nil, err
	}
	have := map[string]string{}
	for _, b := range all {
		have[strings.ToLower(b.Title)] = b.ID
	}
	var ids []string
	for _, s := range specs {
		if id, ok := have[strings.ToLower(s.Title)]; ok {
			ids = append(ids, id)
			continue
		}
		var acc strings.Builder
		for _, c := range s.Criteria {
			fmt.Fprintf(&acc, "- [ ] %s\n", c)
		}
		id, err := r.BD.File(ctx, actorDispatcher, beads.Spec{Title: s.Title, Type: s.Type, Priority: s.Priority,
			Description: s.Description, Acceptance: acc.String(), Design: s.Design, Deps: []string{"discovered-from:" + from}})
		if err != nil {
			return nil, err
		}
		ids = append(ids, id)
		_ = r.Log.Add(eventFiled(id, s.Title, from))
	}
	return ids, nil
}
