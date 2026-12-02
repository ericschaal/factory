package dispatch

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/github"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
	"github.com/ericschaal/factory/internal/schema"
)

// A review run reads a brief the dispatcher wrote, in a detached checkout of
// the PR head, and returns a contract.Review. The dispatcher checks it,
// resumes the session with the errors when it does not hold (up to
// pipeline.MaxRepairs times), and applies it: the GitHub review, the run
// record and the stage move.

var reviewSchema = schema.For[contract.Review]()

func runDir(r *Repo, id string) string    { return filepath.Join(runsDir(r), id) }
func inputPath(r *Repo, id string) string { return filepath.Join(runDir(r, id), "input.json") }
func briefPath(r *Repo, id string) string { return filepath.Join(runDir(r, id), "brief.md") }

// prepareReview gathers the review's input, checks out the PR head, and
// writes the brief, the diffs and the input next to the run's log.
func (d *Dispatcher) prepareReview(ctx context.Context, lr *liveRun, h *runrec.History) (*contract.ReviewInput, error) {
	r := lr.repo
	b, err := r.BD.Show(ctx, lr.bead.ID)
	if err != nil {
		return nil, err
	}
	pr, err := r.findPR(ctx, b, h)
	if err != nil {
		return nil, err
	}
	if pr == nil || pr.State != "OPEN" {
		return nil, fmt.Errorf("no open PR")
	}
	if err := r.Git.Fetch(ctx); err != nil {
		return nil, err
	}
	head, base := pr.HeadRefOid, "origin/"+r.Cfg.Repo.DefaultBranch
	wt := r.Git.ReviewPath(b.ID)
	if err := r.Git.CheckoutDetached(ctx, wt, head); err != nil {
		return nil, err
	}
	from, err := r.Git.PRBase(ctx, head, base)
	if err != nil {
		return nil, err
	}
	changed, err := r.Git.Changed(ctx, from, head)
	if err != nil {
		return nil, err
	}
	prDiff, err := r.Git.Diff(ctx, from, head)
	if err != nil {
		return nil, err
	}
	rh := pipeline.Reviews(h, pr.URL)
	in := &contract.ReviewInput{
		Bead:        contract.Bead{ID: b.ID, Title: b.Title, Description: b.Description, Design: b.Design},
		PR:          contract.PR{Number: pr.Number, URL: pr.URL, Title: pr.Title, Body: pr.Body, Base: r.Cfg.Repo.DefaultBranch, Head: head},
		Round:       rh.Round,
		MaxRounds:   r.Cfg.Review.MaxRounds,
		Checks:      passed(pr.Checks, r.Cfg.Repo.RequiredChecks),
		Worktree:    wt,
		Changed:     changed,
		Earlier:     rh.Earlier,
		EarlierText: rh.EarlierText,
		NextItem:    rh.NextItem,
		Followups:   rh.Followups,
		Answer:      pipeline.LeadAnswer(h),
	}
	in.Criteria = contract.ParseCriteria(b.AcceptanceCriteria)
	if len(in.Criteria) == 0 {
		in.Criteria = contract.ParseCriteria(contract.Section(pr.Body, "Derived acceptance criteria"))
		in.Derived = len(in.Criteria) > 0
	}
	sinceDiff := ""
	in.ChangedSince = changed
	if rh.LastReviewed != "" && r.Git.Exists(ctx, rh.LastReviewed) {
		since, err := r.Git.Since(ctx, rh.LastReviewed, head, base)
		if err != nil {
			return nil, err
		}
		if in.ChangedSince, err = r.Git.Changed(ctx, since, head); err != nil {
			return nil, err
		}
		if sinceDiff, err = r.Git.Diff(ctx, since, head); err != nil {
			return nil, err
		}
		in.LastReviewed = rh.LastReviewed
	}
	if rules, err := os.ReadFile(filepath.Join(wt, "AGENTS.md")); err == nil {
		in.Rules = string(rules)
	}
	files := map[string]string{"brief.md": in.Brief(), "pr.diff": prDiff}
	if in.LastReviewed != "" {
		files["since.diff"] = sinceDiff
	}
	js, err := json.MarshalIndent(in, "", "  ")
	if err != nil {
		return nil, err
	}
	files["input.json"] = string(js)
	if err := os.MkdirAll(runDir(r, lr.id), 0o755); err != nil {
		return nil, err
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(runDir(r, lr.id), name), []byte(body), 0o644); err != nil {
			return nil, err
		}
	}
	return in, nil
}

// passed names the checks that gate the review: the required ones, or every
// check on the PR when none is required.
func passed(checks []github.Check, required []string) []string {
	if len(required) > 0 {
		return required
	}
	var out []string
	for _, c := range checks {
		if !slices.Contains(out, c.Label()) {
			out = append(out, c.Label())
		}
	}
	return out
}

// loadReview reads a review run's saved input, nil if it has none.
func loadReview(r *Repo, id string) *contract.ReviewInput {
	b, err := os.ReadFile(inputPath(r, id))
	if err != nil {
		return nil
	}
	var in contract.ReviewInput
	if json.Unmarshal(b, &in) != nil {
		return nil
	}
	return &in
}

// checkReview decodes a review result against the schema, then holds it
// against the run's input.
func checkReview(in *contract.ReviewInput, raw []byte) (contract.Review, error) {
	if raw == nil {
		return contract.Review{}, errNoResult
	}
	rev, err := schema.Decode[contract.Review](raw)
	if err != nil {
		return rev, err
	}
	exists := func(f string) bool {
		if filepath.IsAbs(f) || strings.Contains(f, "..") {
			return false
		}
		_, err := os.Stat(filepath.Join(in.Worktree, f))
		return err == nil
	}
	return rev, rev.Check(*in, exists)
}

// applyReview carries out a checked review. Every step can run again: the
// GitHub review carries the run id, the record is written once per run id,
// and the claim is released last, guarded by the run id. A step that fails
// puts the run back, to be applied on the next tick.
func (d *Dispatcher) applyReview(ctx context.Context, lr *liveRun, h *runrec.History, rev contract.Review, res agent.Result) {
	r, in := lr.repo, lr.review
	rr, act := pipeline.DecideReview(*in, rev)
	marker := "<!-- factory-run: " + lr.id + " -->"
	bodies, err := r.GH.ReviewBodies(ctx, in.PR.Number)
	if err != nil {
		d.retryApply(lr, res, "read the PR's reviews", err)
		return
	}
	if !slices.ContainsFunc(bodies, func(s string) bool { return strings.Contains(s, marker) }) {
		if err := r.GH.Review(ctx, in.PR.Number, rr.Body(*in, marker)); err != nil {
			d.retryApply(lr, res, "post the review", err)
			return
		}
	}
	w := runrec.Write{Run: lr.id, Skill: runrec.SkillReview, Mode: "review", Model: lr.start.Model, Session: lr.session,
		Started: lr.started, Ended: d.Now(), PR: in.PR.URL, Head: in.PR.Head, Handoff: rr.Handoff(), Question: rr.Question, Review: &rr}
	u := beads.Update{IfAssignee: beads.Ptr(lr.id), Status: "open", Assignee: beads.Ptr("")}
	switch a := act.(type) {
	case pipeline.Move:
		w.Outcome = a.To
		u.Remove, u.Add = []string{a.From}, []string{a.To}
	case pipeline.Escalate:
		w.Outcome = beads.NeedsHuman
		u.Status, u.Add = "blocked", []string{beads.NeedsHuman}
	}
	if h.Latest(func(x *runrec.Record) bool { return x.Run() == lr.id && x.Skill() == runrec.SkillReview }) == nil {
		if err := r.BD.Comment(ctx, lr.bead.ID, lr.id, w.String()); err != nil {
			d.retryApply(lr, res, "write the run record", err)
			return
		}
	}
	if err := r.BD.Update(ctx, lr.bead.ID, lr.id, u); err != nil && err != beads.ErrGuard {
		d.retryApply(lr, res, "release the bead", err)
		return
	}
	d.cleanupRun(lr)
	ev := events.Event{Bead: lr.bead.ID, Title: lr.bead.Title, Run: lr.id, Model: lr.start.Model, Link: in.PR.URL}
	ev.Event, ev.Detail = events.RunEnded, fmt.Sprintf("%s after %s", w.Outcome, d.Now().Sub(lr.started).Round(1e9))
	_ = r.Log.Add(ev)
	ev.Event, ev.Detail = events.ReviewVerdict, fmt.Sprintf("%s (round %d)", rr.Verdict, rr.Round)
	_ = r.Log.Add(ev)
	if _, ok := act.(pipeline.Escalate); ok {
		rec, _ := runrec.Parse(w.String())
		d.escalated(ctx, r, lr.bead, rec)
	}
}
