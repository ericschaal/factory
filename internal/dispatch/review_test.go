package dispatch

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/gitx"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
	"github.com/ericschaal/factory/internal/sh"
)

func TestPrepareReviewLastReviewed(t *testing.T) {
	dir, _, head, gh := repoUpToDateWithMain(t, "t-1")
	b := &beads.Bead{ID: "t-1"}
	r := testRepo(&Repo{
		Name: "demo", Path: dir, GH: gh, Git: &gitx.Repo{Dir: dir},
		BD:  completionStore{beadStore: &briefKVStore{}, bead: b},
		Log: events.Open(dir, "demo"), Mirror: filepath.Join(t.TempDir(), "mirror"),
	}, defaultRepo())
	d := &Dispatcher{Workspace: newFakeWorkspace(t.TempDir())}
	lr := &liveRun{repo: r, bead: b}
	base, err := r.Git.Head(t.Context(), "origin/main")
	if err != nil {
		t.Fatal(err)
	}
	reviewed := strings.Repeat("1", len(head))
	s := pipeline.State{PR: gh.url(1), Review: pipeline.Review{PR: gh.url(1), Head: reviewed}}

	job, files, err := d.prepareReview(t.Context(), lr, s)
	if err != nil {
		t.Fatal(err)
	}
	if job.In.LastReviewed != "" || job.In.From != base {
		t.Errorf("missing review: last %q, from %q", job.In.LastReviewed, job.In.From)
	}
	if !slices.Equal(job.In.ChangedSince, []string{"work.txt"}) {
		t.Errorf("changed since missing review = %v, want [work.txt]", job.In.ChangedSince)
	}
	if _, ok := files["since.diff"]; ok || !strings.Contains(files["pr.diff"], "+work") {
		t.Errorf("want only the full PR diff, got %v", files)
	}

	corruptCommit(t, dir, reviewed)
	_, _, err = d.prepareReview(t.Context(), lr, s)
	if sh.Code(err) != 128 || !strings.Contains(err.Error(), reviewed) {
		t.Errorf("prepareReview = %v, want Git failure looking up %s", err, reviewed)
	}
}

// A review that finds a risk the bead was not allowed asks the lead before
// merge; Approve allows it and sends the reviewed head to the merge line
// with no second review.
func TestE2EReviewNewRiskApproved(t *testing.T) {
	h := newHarness(t, 1, true)
	h.verdict = func(in contract.ReviewInput, _ agent.Spec) contract.Review {
		rev := approve(in)
		rev.Risks = []string{"design"}
		return rev
	}
	id := h.bead("Add a", "a.txt", "a\n")
	h.until("waiting on the lead", 30, func() bool { return h.show(id).Has(beads.NeedsHuman) })
	s, _, err := pipeline.LoadState(h.show(id))
	if err != nil || s.Question == nil || !strings.Contains(s.Question.Ask, "restructures code") {
		t.Fatalf("question %+v (%v)", s.Question, err)
	}
	if _, _, err := Choose(h.ctx, h.r, id, s.QuestionID(), "A"); err != nil {
		t.Fatal(err)
	}
	if b := h.show(id); !b.Has("risk:design") || b.Stage() != beads.StageMerge {
		t.Fatalf("after Approve: %s %v", b.Status, b.Labels)
	}
	h.until("merged", 30, h.closed(id))
	if n := count(h.records(id), func(r runrec.Doc) bool { return r.Skill == runrec.SkillReview }); n != 1 {
		t.Errorf("%d reviews, want 1", n)
	}
}

// A review that finds a risk the bead's goal asks for, in the words of the
// stored brief, sends the PR to the merge line without asking the lead, and
// the review on the PR shows the goal and its words.
func TestE2EReviewCoveredRiskMerges(t *testing.T) {
	h := newHarness(t, 1, true)
	brief := `{"purpose":"p","goals":[{"id":"sound-code","goal":"Restructure code that fights its model.","done":"No workaround is left."}]}`
	if _, err := SaveBrief(h.ctx, h.r, []byte(brief)); err != nil {
		t.Fatal(err)
	}
	var goal *contract.Goal
	h.verdict = func(in contract.ReviewInput, _ agent.Spec) contract.Review {
		goal = in.Goal
		rev := approve(in)
		rev.Risks = []string{"design"}
		rev.Covered = contract.CoveredRisks{{Risk: "design", Quote: "restructure code that fights its model"}}
		return rev
	}
	id := h.bead("Add a", "a.txt", "a\n")
	if err := h.bd.Update(h.ctx, id, "eric", beads.Update{Add: []string{pipeline.GoalPrefix + "sound-code"}}); err != nil {
		t.Fatal(err)
	}
	h.until("merged", 30, h.closed(id))
	if goal == nil || goal.ID != "sound-code" {
		t.Errorf("the review's goal: %+v", goal)
	}
	if b := h.show(id); b.Has(beads.NeedsHuman) {
		t.Errorf("a covered risk asked the lead: %v", b.Labels)
	}
	var rr *contract.ReviewRecord
	for _, r := range h.records(id) {
		if r.Review != nil {
			rr = r.Review
		}
	}
	if rr == nil || len(rr.NewRisks) != 0 || len(rr.Covered) != 1 || rr.Covered[0].Goal != "sound-code" {
		t.Errorf("review record %+v, want design covered by sound-code and no new risk", rr)
	}
}

// The lead's answer to the implementer's escalation reaches the review
// brief, though the implement run that used it cleared the state's Answer;
// with a later answer it lists both, oldest first (factory-v2lu).
func TestE2EReviewSeesTheLeadsAnswers(t *testing.T) {
	h := newHarness(t, 1, true)
	id := h.bead("Ask first", "q.txt", "q\n")
	h.tweak = func(in contract.ImplementInput, s agent.Spec, out *contract.Implement) {
		if len(in.Answers) >= 2 {
			return
		}
		proposal := "I'll drop criterion 1."
		if s.Resume && strings.Contains(s.Prompt, "already answered") {
			proposal = "I'll send the change back for another pass."
		} else {
			runEnv(t, s.Dir, s.Env, "git", "reset", "-q", "--hard", "HEAD~1") // an escalation commits nothing
		}
		out.Outcome.Kind, out.Tested = "escalate", ""
		out.Outcome.Question = &contract.Question{Proposal: proposal, Ask: "Proceed?",
			Options: []contract.Option{{Choice: "a", Consequence: "x"}, {Choice: "b", Consequence: "y"}}, Pick: "A", Why: "w"}
	}
	var briefs []string
	h.verdict = func(in contract.ReviewInput, _ agent.Spec) contract.Review {
		briefs = append(briefs, in.Brief())
		return approve(in)
	}
	for _, a := range []string{"Go with A: drop criterion 1.", "Send it back."} {
		h.until("escalated", 30, func() bool { return h.show(id).Has(beads.NeedsHuman) })
		if _, err := Answer(h.ctx, h.r, id, a); err != nil {
			t.Fatal(err)
		}
	}
	h.until("merged", 30, h.closed(id))
	if len(briefs) == 0 {
		t.Fatal("no review ran")
	}
	b := briefs[0]
	if strings.Count(b, "I'll drop criterion 1. OK?") != 1 || !strings.Contains(b, "I'll send the change back for another pass. OK?") {
		t.Errorf("the repeated proposal should have been repaired before the lead saw it:\n%s", b)
	}
	first, second := strings.Index(b, "Go with A: drop criterion 1."), strings.Index(b, "Send it back.")
	if first < 0 || second < first {
		t.Errorf("the review brief lacks the lead's answers in order:\n%s", b)
	}
}
