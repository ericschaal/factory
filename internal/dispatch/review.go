package dispatch

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/github"
	"github.com/ericschaal/factory/internal/gitx"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
	"github.com/ericschaal/factory/internal/schema"
)

// A review run reads the brief in a fresh workspace cloned at the PR head
// and returns a contract.Review. The dispatcher applies it: the GitHub review, the
// run record and the stage move.

var reviewSchema = schema.For[contract.Review]()

// reviewJob is a review run: its input, and its result once checked.
type reviewJob struct {
	In  contract.ReviewInput `json:"input"`
	rev contract.Review
}

func (j *reviewJob) skill() string            { return runrec.SkillReview }
func (j *reviewJob) mode() string             { return contract.ModeReview }
func (j *reviewJob) workdir() string          { return j.In.Worktree }
func (j *reviewJob) schema() string           { return reviewSchema }
func (j *reviewJob) workspace(r *Repo) string { return reviewWS(r, j.In.Bead.ID) }
func (j *reviewJob) reviewFrom() string       { return j.In.From }
func (j *reviewJob) inputs() []string {
	if j.In.LastReviewed != "" {
		return []string{"brief.md", "pr.diff", "since.diff"}
	}
	return []string{"brief.md", "pr.diff"}
}
func (j *reviewJob) cleanup(d *Dispatcher, r *Repo) {
	if err := d.Workspace.Remove(context.Background(), j.workspace(r)); err != nil {
		d.logf("%s %s: removing the review's workspace: %v", r.Name, j.In.Bead.ID, err)
	}
}

// prepareReview gathers the review's input and clones the PR head into a
// new workspace of the review's own, never the author's. Its files are the
// brief and the diffs.
func (d *Dispatcher) prepareReview(ctx context.Context, lr *liveRun, s pipeline.State) (*reviewJob, map[string]string, error) {
	r := lr.repo
	b, err := r.BD.Show(ctx, lr.bead.ID)
	if err != nil {
		return nil, nil, err
	}
	pr, err := r.findPR(ctx, b, s.PR)
	if err != nil {
		return nil, nil, err
	}
	if pr == nil || pr.State != github.PROpen {
		return nil, nil, fmt.Errorf("no open PR")
	}
	if err := r.fetch(ctx); err != nil {
		return nil, nil, err
	}
	head, base := pr.HeadRefOid, "origin/"+r.Branch()
	ws := reviewWS(r, b.ID)
	if err := d.cloneReview(ctx, r, b.ID, ws, head); err != nil {
		return nil, nil, err
	}
	// The rules come from the base branch, so a PR cannot rewrite its own
	// review's.
	rules, _, err := r.Git.Show(ctx, base, "AGENTS.md")
	if err != nil {
		return nil, nil, err
	}
	from, err := r.Git.PRBase(ctx, head, base)
	if err != nil {
		return nil, nil, err
	}
	changed, err := r.Git.Changed(ctx, from, head)
	if err != nil {
		return nil, nil, err
	}
	prDiff, err := r.Git.Diff(ctx, from, head)
	if err != nil {
		return nil, nil, err
	}
	brief, err := LoadBrief(ctx, r)
	if err != nil {
		return nil, nil, err
	}
	answers, err := r.answers(b.ID, s)
	if err != nil {
		return nil, nil, err
	}
	rh := pipeline.Reviews(s, pr.URL, d.reviewRounds)
	in := contract.ReviewInput{
		Bead:      contract.Bead{ID: b.ID, Title: b.Title, Type: b.Type, Description: b.Description, Design: b.Design},
		PR:        contract.PR{Number: pr.Number, URL: pr.URL, Title: pr.Title, Body: pr.Body, Base: r.Branch(), Head: head},
		Round:     rh.Round,
		MaxRounds: rh.MaxRounds,
		Checks:    passed(pr.Checks, r.RequiredChecks()),
		Worktree:  d.Workspace.RepoDir(ws),
		Changed:   changed,
		Earlier:   rh.Earlier,
		NextItem:  rh.NextItem,
		Answer:    s.Answer,
		Answers:   answers,
		Rules:     rules,
		Allowed:   beadtype.LeadAllowed(b.Labels),
		Goal:      brief.Goal(pipeline.GoalOf(b)),
		Covered:   pipeline.CoveredRisks(b, s),
		Limit:     d.Timeout,
		From:      from,
	}
	in.Criteria = contract.ParseCriteria(b.AcceptanceCriteria)
	if len(in.Criteria) == 0 {
		in.Criteria = contract.ParseCriteria(contract.Section(pr.Body, "Derived acceptance criteria"))
		in.Derived = len(in.Criteria) > 0
	}
	sinceDiff := ""
	in.ChangedSince = changed
	found, err := r.Git.Exists(ctx, rh.LastReviewed)
	if err != nil {
		return nil, nil, err
	}
	if found {
		since, err := r.Git.Since(ctx, rh.LastReviewed, head, base)
		if err != nil {
			return nil, nil, err
		}
		if in.ChangedSince, err = r.Git.Changed(ctx, since, head); err != nil {
			return nil, nil, err
		}
		if sinceDiff, err = r.Git.Diff(ctx, since, head); err != nil {
			return nil, nil, err
		}
		in.LastReviewed = rh.LastReviewed
		if in.From, err = reReviewFrom(ctx, r, rh.LastReviewed, head, base, from, in.ChangedSince); err != nil {
			return nil, nil, err
		}
	}
	files := map[string]string{"brief.md": in.Brief(), "pr.diff": prDiff}
	if in.LastReviewed != "" {
		files["since.diff"] = sinceDiff
	}
	return &reviewJob{In: in}, files, nil
}

// reReviewFrom is the commit a re-review's built-in review starts from,
// as pipeline.ReReviewFrom decides; from is the PR's base, where head left
// base.
func reReviewFrom(ctx context.Context, r *Repo, reviewed, head, base, from string, changed []string) (string, error) {
	ancestor, err := r.Git.IsAncestor(ctx, reviewed, head)
	if err != nil {
		return "", err
	}
	mergedBase := false
	if ancestor {
		was, err := r.Git.PRBase(ctx, reviewed, base)
		if err != nil {
			return "", err
		}
		mergedBase = was != from
	}
	return pipeline.ReReviewFrom(reviewed, from, len(changed) > 0, ancestor, mergedBase), nil
}

// cloneReview makes ws a new workspace cloned at head: the mirror gets head
// as a branch of its own for the clone, so the review sees exactly the head
// it judges whatever the PR's branch does meanwhile. The rules the agents
// load by themselves (CLAUDE.md, .claude/) are then put back as they are on
// the base branch, so a PR cannot rewrite its own review's; the brief quotes
// AGENTS.md from the base too.
func (d *Dispatcher) cloneReview(ctx context.Context, r *Repo, bead, ws, head string) error {
	if err := d.Workspace.Remove(ctx, ws); err != nil {
		return err
	}
	staged := gitx.MirrorReviewRefs + bead
	if err := r.Git.UpdateRef(ctx, staged, head); err != nil {
		return err
	}
	defer func() { _ = r.Git.DeleteRef(context.WithoutCancel(ctx), staged) }()
	if err := r.syncMirror(ctx); err != nil {
		return err
	}
	if _, err := d.Workspace.Clone(ctx, r, ws, gitx.ReviewBranch(bead), r.Branch()); err != nil {
		return err
	}
	return d.Workspace.PinRules(ctx, r, ws, r.Branch())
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

func (j *reviewJob) check(ctx context.Context, _ *Dispatcher, r *Repo, raw []byte) error {
	rev, err := schema.Decode[contract.Review](raw)
	if err != nil {
		return err
	}
	var readErr error
	checkErr := rev.Check(j.In, func(path string) bool {
		if readErr != nil || strings.Contains(path, "..") {
			return false
		}
		var found bool
		found, readErr = r.Git.PathExists(ctx, j.In.PR.Head, path)
		return found
	})
	if readErr != nil {
		return reviewTreeErr{readErr}
	}
	if checkErr != nil {
		return checkErr
	}
	j.rev = rev
	return nil
}

type reviewTreeErr struct{ error }

func (e reviewTreeErr) Unwrap() error { return e.error }

// apply posts the GitHub review (marked with the run id, so it is posted
// once), writes the record, and releases the bead.
func (j *reviewJob) apply(ctx context.Context, d *Dispatcher, lr *liveRun, b *beads.Bead, s pipeline.State) error {
	r, in := lr.repo, j.In
	rr, act := pipeline.DecideReview(in, j.rev)
	u, outcome, err := actionUpdate(b, s, act)
	if err != nil {
		return err
	}
	marker := "<!-- factory-run: " + lr.id + " -->"
	bodies, err := r.GH.ReviewBodies(ctx, in.PR.Number)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(bodies, func(s string) bool { return strings.Contains(s, marker) }) {
		if err := r.GH.Review(ctx, in.PR.Number, rr.Body(in, marker)); err != nil {
			return err
		}
	}
	w := runrec.Write{Run: lr.id, Skill: runrec.SkillReview, Mode: contract.ModeReview, Model: lr.start.Model, Session: lr.session,
		Started: lr.started, Ended: d.Now(), Outcome: outcome, PR: in.PR.URL, Head: in.PR.Head,
		Handoff: rr.Handoff(), Question: rr.Question, Review: &rr}
	if released, err := d.releaseTo(ctx, lr, s, u, &w); !released {
		return err
	}
	d.ended(ctx, lr, w, pipeline.ReviewVerdictDetail(rr))
	return nil
}
