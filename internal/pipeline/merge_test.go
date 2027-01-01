package pipeline

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/github/ghtype"
	"github.com/ericschaal/factory/internal/runrec"
)

// try is the record of a merge asked at head at minute m that left the PR
// open: refused by GitHub, or accepted when refused is "".
func try(m int, head, refused string) Event {
	at := t0.Add(time.Duration(m) * time.Minute)
	return recW(at, runrec.Write{Run: "d", Mode: runrec.ModeMergeTry, Head: head, Started: at, Ended: at,
		MergeTry: &runrec.MergeTry{Method: "merge", Refused: refused}})
}

func TestNextMerge(t *testing.T) {
	const no = "GraphQL: merges are not allowed"
	cases := []struct {
		name  string
		es    []Event
		head  string
		state string // PR state, "" for OPEN
		at    int    // minutes after t0
		want  string
	}{
		{"first attempt", nil, "h1", "", 0, "Merge"},
		{"pending inside the deadline waits", hist(try(0, "h1", "")), "h1", "", 29, "Wait"},
		{"pending past the deadline merges again", hist(try(0, "h1", "")), "h1", "", 30, "Merge"},
		{"the second pending gets its own deadline", hist(try(0, "h1", ""), try(31, "h1", "")), "h1", "", 60, "Wait"},
		{"the second pending past its deadline escalates", hist(try(0, "h1", ""), try(31, "h1", "")), "h1", "", 61, "Escalate"},
		{"a refusal merges again at once", hist(try(0, "h1", no)), "h1", "", 0, "Merge"},
		{"a second refusal escalates", hist(try(0, "h1", no), try(1, "h1", no)), "h1", "", 1, "Escalate"},
		{"a refusal after a pending escalates", hist(try(0, "h1", ""), try(31, "h1", no)), "h1", "", 31, "Escalate"},
		{"a new head starts over", hist(try(0, "h0", no), try(1, "h0", no)), "h1", "", 1, "Merge"},
		{"the lead's answer resets the count", hist(try(0, "h1", no), try(1, "h1", no), answer("OK")), "h1", "", 2, "Merge"},
		{"one refusal after the answer merges again", hist(try(0, "h1", no), try(1, "h1", no), answer("OK"), try(2, "h1", no)), "h1", "", 2, "Merge"},
		{"two refusals after the answer escalate", hist(try(0, "h1", no), try(1, "h1", no), answer("OK"), try(2, "h1", no), try(3, "h1", no)), "h1", "", 3, "Escalate"},
		{"a CI restart is no merge", hist(restart(0, "h1")), "h1", "", 0, "Merge"},
		{"a merged PR is closed out", hist(try(0, "h1", "")), "h1", "MERGED", 1, "PostMerge"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			v := line("a", c.head, c.head, t0, true)
			v.State = fold(c.es...)
			if c.state != "" {
				v.PR.State = c.state
			}
			got := NextMerge(v, Merge{Method: "merge", Head: c.head}, t0.Add(time.Duration(c.at)*time.Minute))
			if describe(got) != c.want {
				t.Fatalf("%s (%+v), want %s", describe(got), got, c.want)
			}
			if m, ok := got.(Merge); ok && (m.Head != c.head || m.Method != "merge") {
				t.Errorf("merge %+v, want method merge at %s", m, c.head)
			}
		})
	}
}

func TestNextMergeEscalation(t *testing.T) {
	const no = "GraphQL: merges are not allowed"
	refused := line("a", "h1", "h1", t0, true)
	refused.State = fold(try(0, "h1", no), try(1, "h1", no))
	pending := line("a", "h1", "h1", t0, true)
	pending.State = fold(try(0, "h1", ""), try(31, "h1", ""))
	for _, c := range []struct {
		name string
		v    View
		at   int
		want []string
	}{
		{"refused", refused, 1, []string{no}},
		{"pending", pending, 61, []string{"still open 1h1m0s", "merge queue"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, ok := NextMerge(c.v, Merge{Method: "merge", Head: "h1"}, t0.Add(time.Duration(c.at)*time.Minute)).(Escalate)
			if !ok || e.Question == nil || e.Mode != runrec.ModeMerge {
				t.Fatalf("%+v, want an escalation with a question", e)
			}
			for _, w := range c.want {
				if !strings.Contains(e.Question.Ask, w) {
					t.Errorf("ask %q lacks %q", e.Question.Ask, w)
				}
			}
		})
	}
}

func TestMergeLineAsksNextMerge(t *testing.T) {
	p := policy()
	p.AutoMerge = true
	v := line("a", "h1", "h1", t0, true)
	v.State = fold(try(0, "h1", ""))
	if got := describe(MergeLine([]View{v}, nil, p, t0.Add(time.Minute))["a"]); got != "Wait" {
		t.Errorf("accepted merge inside the deadline: %s, want Wait", got)
	}
	if got := describe(MergeLine([]View{v}, nil, p, t0.Add(MergeDeadline))["a"]); got != "Merge" {
		t.Errorf("accepted merge past the deadline: %s, want Merge", got)
	}
}

// A PR the merge queue ejects stays open at the same head: it is handed to
// the queue again once past the deadline, then the lead is asked.
func TestMergeLineQueueEjection(t *testing.T) {
	p := policy()
	p.MergeQueue, p.AutoMerge = true, true
	v := line("a", "h1", "h1", t0, true)
	at := func(m time.Duration) string { return describe(MergeLine([]View{v}, nil, p, t0.Add(m))["a"]) }
	if got := at(0); got != "Enqueue" {
		t.Fatalf("first: %s, want Enqueue", got)
	}
	v.State = fold(try(0, "h1", ""))
	if got := at(MergeDeadline - time.Minute); got != "Wait" {
		t.Errorf("queued inside the deadline: %s, want Wait", got)
	}
	if got := at(MergeDeadline); got != "Enqueue" {
		t.Errorf("still open past the deadline: %s, want Enqueue", got)
	}
	v.State = fold(try(0, "h1", ""), try(30, "h1", ""))
	if got := at(2 * MergeDeadline); got != "Escalate" {
		t.Errorf("still open past the second deadline: %s, want Escalate", got)
	}
	v.PR.HeadRefOid, v.Approval.Reviewed = "h2", "h2"
	if got := at(2 * MergeDeadline); got != "Enqueue" {
		t.Errorf("new head: %s, want Enqueue", got)
	}
}

func TestAfterMergeRequest(t *testing.T) {
	long := strings.Repeat("x", 301)
	cut := strings.Repeat("x", 300) + "…"
	for _, tc := range []struct {
		name        string
		mergeErr    error
		noAnswer    bool
		pr          *ghtype.PR
		readErr     error
		want        MergeOutcome
		wantRefused string
		wantHandoff string
	}{
		{name: "no answer from GitHub", mergeErr: errors.New("HTTP 502"), noAnswer: true, want: MergeNoAnswer},
		{name: "refused", mergeErr: errors.New("GraphQL: merges\n are not allowed"), want: MergeRefused,
			wantRefused: "GraphQL: merges are not allowed",
			wantHandoff: "GitHub refused the merge at h1: GraphQL: merges are not allowed"},
		{name: "a long refusal is cut", mergeErr: errors.New(long), want: MergeRefused,
			wantRefused: cut, wantHandoff: "GitHub refused the merge at h1: " + cut},
		{name: "merged", pr: &ghtype.PR{State: ghtype.PRMerged}, want: MergeLanded},
		{name: "accepted, PR still open", pr: &ghtype.PR{State: ghtype.PROpen}, want: MergePending,
			wantHandoff: "GitHub accepted the merge at h1; the PR is not merged yet"},
		{name: "accepted, PR read fails", readErr: errors.New("HTTP 502:\n bad gateway"), want: MergeUnconfirmed,
			wantHandoff: "GitHub accepted the merge at h1; could not confirm whether the PR merged: HTTP 502: bad gateway"},
		{name: "a long read error is cut", readErr: errors.New(long), want: MergeUnconfirmed,
			wantHandoff: "GitHub accepted the merge at h1; could not confirm whether the PR merged: " + cut},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, refused, handoff := AfterMergeRequest("h1", tc.mergeErr, tc.noAnswer, tc.pr, tc.readErr)
			if got != tc.want {
				t.Errorf("outcome = %d, want %d", got, tc.want)
			}
			if refused != tc.wantRefused {
				t.Errorf("refused = %q, want %q", refused, tc.wantRefused)
			}
			if handoff != tc.wantHandoff {
				t.Errorf("handoff = %q, want %q", handoff, tc.wantHandoff)
			}
		})
	}
}

func TestMergeHeldNotice(t *testing.T) {
	network := fmt.Errorf("read the PR: %w: %w", ErrNetwork, errors.New("HTTP 502"))
	unfetched := fmt.Errorf("PR head abc123: %w", ErrHeadNotFetched)
	unreadable := fmt.Errorf("x-1: metadata factory: %w: bad json", ErrStateUnreadable)
	other := errors.New("git merge-base: exit status 128")
	cases := []struct {
		name         string
		err          error
		failedBefore bool
		want         bool
	}{
		{"network, first tick", network, false, false},
		{"network, second tick in a row", network, true, true},
		{"unfetched head, first tick", unfetched, false, false},
		{"unfetched head, second tick in a row", unfetched, true, true},
		{"unfetched head, observed fine in between", unfetched, false, false},
		{"unreadable state, first tick", unreadable, false, true},
		{"unreadable state, second tick", unreadable, true, true},
		{"other error, first tick", other, false, true},
		{"other error, second tick", other, true, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := MergeHeldNotice(c.err, c.failedBefore); got != c.want {
				t.Errorf("MergeHeldNotice(%v, %v) = %v, want %v", c.err, c.failedBefore, got, c.want)
			}
		})
	}
}

func TestMergeHeldText(t *testing.T) {
	b := &beadtype.Bead{ID: "t-1", Labels: []string{beadtype.StageMerge}}
	const prefix = "It cannot be observed, so no PR in demo merges until it is fixed: "
	const drop = "Fix the cause, or drop it: factory drop t-1"
	cases := []struct {
		name   string
		err    error
		detail string
		fix    string
	}{
		{
			name:   "wrapped unreadable state",
			err:    fmt.Errorf("t-1: %w: bad json", ErrStateUnreadable),
			detail: "t-1: unreadable state: bad json",
			fix: "If this bead adopted an existing branch, do not reset it. Drop the bead, which leaves the branch and its PR open, " +
				"then plan a new bead that adopts the branch. " +
				"A reset loses the saved PR reference, so the factory then looks up the PR by the bead's own branch name. " +
				"To reset: bd update t-1 --unset-metadata factory, or drop it: factory drop t-1",
		},
		{
			name:   "another observation error",
			err:    errors.New("git merge-base: exit status 128"),
			detail: "git merge-base: exit status 128",
			fix:    drop,
		},
		{
			name:   "multiline error clipped after collapsing whitespace",
			err:    errors.New("git:\n\t" + strings.Repeat("x", 170)),
			detail: "git: " + strings.Repeat("x", 155) + "…",
			fix:    drop,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			detail, line, fix := MergeHeldText("demo", b, c.err)
			if detail != c.detail {
				t.Errorf("detail = %q, want %q", detail, c.detail)
			}
			if want := prefix + c.detail; line != want {
				t.Errorf("line = %q, want %q", line, want)
			}
			if fix != c.fix {
				t.Errorf("fix = %q, want %q", fix, c.fix)
			}
		})
	}
}
