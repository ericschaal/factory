package dispatch

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/github"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
	"github.com/ericschaal/factory/internal/schema"
)

// A review run reads the brief in a detached checkout of the PR head and
// returns a contract.Review. The dispatcher applies it: the GitHub review, the
// run record and the stage move.

var reviewSchema = schema.For[contract.Review]()

// reviewJob is a review run: its input, and its result once checked.
type reviewJob struct {
	In  contract.ReviewInput `json:"input"`
	rev contract.Review
}

func (j *reviewJob) skill() string   { return runrec.SkillReview }
func (j *reviewJob) mode() string    { return "review" }
func (j *reviewJob) workdir() string { return j.In.Worktree }
func (j *reviewJob) schema() string  { return reviewSchema }
func (j *reviewJob) tools() []string { return []string{"Read", "Grep", "Glob", "Bash"} }
func (j *reviewJob) cleanup(r *Repo) { r.Git.RemoveWorktree(context.Background(), j.In.Worktree) }

// prepareReview gathers the review's input and checks out the PR head. Its
// files are the brief and the diffs.
func (d *Dispatcher) prepareReview(ctx context.Context, lr *liveRun, h *runrec.History) (*reviewJob, map[string]string, error) {
	r := lr.repo
	b, err := r.BD.Show(ctx, lr.bead.ID)
	if err != nil {
		return nil, nil, err
	}
	pr, err := r.findPR(ctx, b, h)
	if err != nil {
		return nil, nil, err
	}
	if pr == nil || pr.State != "OPEN" {
		return nil, nil, fmt.Errorf("no open PR")
	}
	if err := r.Git.Fetch(ctx); err != nil {
		return nil, nil, err
	}
	head, base := pr.HeadRefOid, "origin/"+r.Cfg.Repo.DefaultBranch
	wt := r.Git.ReviewPath(b.ID)
	if err := r.Git.CheckoutDetached(ctx, wt, head); err != nil {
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
	rh := pipeline.Reviews(h, pr.URL)
	in := contract.ReviewInput{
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
		Rules:       readRules(wt),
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
			return nil, nil, err
		}
		if in.ChangedSince, err = r.Git.Changed(ctx, since, head); err != nil {
			return nil, nil, err
		}
		if sinceDiff, err = r.Git.Diff(ctx, since, head); err != nil {
			return nil, nil, err
		}
		in.LastReviewed = rh.LastReviewed
	}
	files := map[string]string{"brief.md": in.Brief(), "pr.diff": prDiff}
	if in.LastReviewed != "" {
		files["since.diff"] = sinceDiff
	}
	return &reviewJob{In: in}, files, nil
}

// readRules is the repo's AGENTS.md in a checkout, "" if it has none.
// CLAUDE.md is not read: Claude Code loads it by itself.
func readRules(dir string) string {
	b, err := os.ReadFile(filepath.Join(dir, "AGENTS.md"))
	if err != nil {
		return ""
	}
	return string(b)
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

func (j *reviewJob) check(_ context.Context, _ *Repo, raw []byte) error {
	rev, err := schema.Decode[contract.Review](raw)
	if err != nil {
		return err
	}
	if err := rev.Check(j.In, inCheckout(j.In.Worktree)); err != nil {
		return err
	}
	j.rev = rev
	return nil
}

// inCheckout reports whether a repo-relative path exists in a checkout.
func inCheckout(dir string) func(string) bool {
	return func(f string) bool {
		if filepath.IsAbs(f) || strings.Contains(f, "..") {
			return false
		}
		_, err := os.Stat(filepath.Join(dir, f))
		return err == nil
	}
}

// apply posts the GitHub review (marked with the run id, so it is posted
// once), writes the record, and releases the bead.
func (j *reviewJob) apply(ctx context.Context, d *Dispatcher, lr *liveRun, h *runrec.History) error {
	r, in := lr.repo, j.In
	rr, act := pipeline.DecideReview(in, j.rev)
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
	w := runrec.Write{Run: lr.id, Skill: runrec.SkillReview, Mode: "review", Model: lr.start.Model, Session: lr.session,
		Started: lr.started, Ended: d.Now(), Outcome: outcome(act), PR: in.PR.URL, Head: in.PR.Head,
		Handoff: rr.Handoff(), Question: rr.Question, Review: &rr}
	if err := d.writeOnce(ctx, lr, h, w); err != nil {
		return err
	}
	if err := d.releaseTo(ctx, lr, act); err != nil {
		return err
	}
	d.ended(ctx, lr, w, fmt.Sprintf("%s (round %d)", rr.Verdict, rr.Round))
	return nil
}
