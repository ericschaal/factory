package runrec

import (
	"strings"
	"testing"
	"time"
)

const review = `factory-run v1
run: manual-20261201T170500Z
skill: review-pr
mode: review
model: opus
session: unknown
started: 2026-12-01T17:05:00Z
ended: 2026-12-01T17:20:00Z
outcome: stage:merge
pr: https://github.com/o/r/pull/7
head: 0123456789abcdef0123456789abcdef01234567
handoff: all criteria met
  second line
verdict: merge
round: 1
followups:
- Cache the token | task | 3 | saves a call per request
- Rename helper | chore | 4 | clearer`

func TestParse(t *testing.T) {
	r, ok := Parse(review)
	if !ok || r.Verdict() != "merge" || r.Head() != "0123456789abcdef0123456789abcdef01234567" || r.Get("round") != "1" {
		t.Fatalf("%+v", r.Fields)
	}
	if r.Handoff() != "all criteria met\nsecond line" {
		t.Errorf("handoff %q", r.Handoff())
	}
	if len(r.Followups) != 2 || r.Followups[0].Title != "Cache the token" || r.Followups[1].Priority != "4" {
		t.Errorf("%+v", r.Followups)
	}
	if _, ok := Parse("just a comment"); ok {
		t.Error("plain comment parsed as a record")
	}
}

func TestQuestionBlock(t *testing.T) {
	r, _ := Parse("factory-run v1\nrun: x\nskill: implement-bead\noutcome: needs-human\nquestion: Reject on load?\noptions:\n  A) Reject on load: fail fast.\n  B) Reject on connect: later.\npick: A, because strict.")
	if !strings.Contains(r.Question, "B) Reject on connect") || r.Get("pick") != "A, because strict." {
		t.Fatalf("%q %+v", r.Question, r.Fields)
	}
}

func TestWriteRoundTrip(t *testing.T) {
	now := time.Now()
	w := Write{Run: "factory-1", Mode: ModeCrash, Outcome: ModeCrash, Started: now, Ended: now, Handoff: "line one\nline two",
		Question: "question: Retry?\noptions:\n  A) yes\n  B) no\npick: A, because."}
	r, ok := Parse(w.String())
	if !ok || !r.Failure() || r.PR() != "" || r.Handoff() != "line one\nline two" || !strings.Contains(r.Question, "B) no") {
		t.Fatalf("%+v %q", r.Fields, r.Question)
	}
}

func TestFollowupsFromEveryRound(t *testing.T) {
	changes := strings.Replace(strings.Replace(review, "verdict: merge", "verdict: changes", 1),
		"- Rename helper | chore | 4 | clearer", "- Drop dead flag | chore | 4 | unused", 1)
	h := NewHistory([]Comment{{Text: changes}, {Text: "a plain comment"}, {Text: review}})
	var got []string
	for _, f := range h.Followups() {
		got = append(got, f.Title)
	}
	if strings.Join(got, ",") != "Cache the token,Drop dead flag,Rename helper" {
		t.Fatalf("%v", got)
	}
}
