package runrec

import (
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/contract"
)

func TestString(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name   string
		w      Write
		want   []string
		forbid []string
	}{
		{"crash escalated", Write{Run: "factory-1", Mode: ModeCrash, Outcome: "needs-human", Started: now, Ended: now, Handoff: "failed twice",
			Question: &contract.Question{Proposal: "I'll retry.", Ask: "Retry?", Options: []contract.Option{{Choice: "yes"}, {Choice: "no"}}, Pick: "A", Why: "cheap"}},
			[]string{"The run ended without a result → needs-human\n", "\nfailed twice\n", "\nI'll retry.\n\nRetry?\n\nA) yes\n", "Run factory-1."}, nil},
		{"review", Write{Run: "factory-2", Skill: SkillReview, Mode: "review", Model: "opus", Outcome: "stage:changes", PR: "https://github.com/o/r/pull/7",
			Head: "0123456789abcdef", Review: &contract.ReviewRecord{Verdict: "changes", Round: 2}},
			[]string{"Review, round 2: changes → stage:changes\n", "PR https://github.com/o/r/pull/7 at 0123456789ab. Run factory-2 (opus)."}, nil},
		{"rerun", Write{Run: "d", Mode: ModeRerun, Outcome: ModeRerun, Rerun: &Rerun{Kind: "infra", Checks: []string{"test", "lint"}}},
			[]string{"Reran CI jobs (infra): test, lint\n"}, nil},
		{"merge refused", Write{Run: "d", Mode: ModeMergeTry, Outcome: "stage:merge", Handoff: "GitHub refused the merge at abc: not allowed",
			MergeTry: &MergeTry{Method: "squash", Refused: "not allowed"}},
			[]string{"GitHub refused the merge (squash) → stage:merge\n", "\nGitHub refused the merge at abc: not allowed\n"}, nil},
		{"merge accepted", Write{Run: "d", Mode: ModeMergeTry, MergeTry: &MergeTry{Method: "merge"}},
			[]string{"GitHub accepted the merge\n"}, []string{"still open"}},
		{"merge unconfirmed", Write{Run: "d", Mode: ModeMergeTry, Outcome: "stage:merge",
			Handoff:  "GitHub accepted the merge at abc; could not confirm whether the PR merged: HTTP 502: bad gateway",
			MergeTry: &MergeTry{Method: "merge"}},
			[]string{"GitHub accepted the merge → stage:merge\n", "\nGitHub accepted the merge at abc; could not confirm whether the PR merged: HTTP 502: bad gateway\n"},
			[]string{"still open", "not merged yet"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.w.String()
			for _, w := range tc.want {
				if !strings.Contains(got, w) {
					t.Errorf("%q lacks %q", got, w)
				}
			}
			for _, f := range tc.forbid {
				if strings.Contains(got, f) {
					t.Errorf("%q must not contain %q", got, f)
				}
			}
			if strings.Contains(got, "{") {
				t.Errorf("not plain words: %q", got)
			}
		})
	}
}

func TestDoc(t *testing.T) {
	d := Write{Run: "x", Mode: ModeTimeout}.Doc()
	if d.Skill != SkillDispatch {
		t.Errorf("%+v", d)
	}
	d = Write{Skill: SkillReview, Review: &contract.ReviewRecord{Verdict: "merge"}}.Doc()
	if d.Skill != SkillReview || d.Review.Verdict != "merge" {
		t.Errorf("%+v", d)
	}
}

func TestWritesSpec(t *testing.T) {
	for _, tt := range []struct {
		name string
		d    Doc
		want bool
	}{
		{"plan", Doc{Skill: SkillPlan, Mode: "plan"}, true},
		{"change", Doc{Skill: SkillPlan, Mode: "change"}, true},
		// For plan records written before the rename from "groom" to "change".
		{"groom", Doc{Skill: SkillPlan, Mode: "groom"}, true},
		{"plan of another mode", Doc{Skill: SkillPlan, Mode: "other"}, false},
		{"refine ready", Doc{Skill: SkillRefine, Mode: "ready"}, true},
		{"refine update", Doc{Skill: SkillRefine, Mode: "update"}, true},
		{"refine other", Doc{Skill: SkillRefine, Mode: "close"}, false},
		{"implement", Doc{Skill: SkillImplement, Mode: "change"}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.d.WritesSpec(); got != tt.want {
				t.Errorf("WritesSpec() = %v, want %v", got, tt.want)
			}
		})
	}
}
