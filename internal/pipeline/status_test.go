package pipeline

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/github/ghtype"
	"github.com/ericschaal/factory/internal/runrec"
)

func TestWithStatus(t *testing.T) {
	bs := []beadtype.Bead{
		{ID: "a", Status: "open"},
		{ID: "b", Status: "in_progress"},
		{ID: "c", Status: "open"},
		{ID: "d", Status: "blocked"},
	}
	for _, c := range []struct {
		status string
		want   []string
	}{
		{"open", []string{"a", "c"}},
		{"in_progress", []string{"b"}},
		{"deferred", nil},
	} {
		t.Run(c.status, func(t *testing.T) {
			var got []string
			for _, b := range WithStatus(bs, c.status) {
				got = append(got, b.ID)
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("got %v, want %v", got, c.want)
			}
			if len(bs) != 4 || bs[1].ID != "b" {
				t.Errorf("input changed to %v", bs)
			}
		})
	}
}

func TestNeedOf(t *testing.T) {
	const (
		drop  = beadtype.DropRequested
		human = beadtype.NeedsHuman
		merge = beadtype.StageMerge
	)
	for _, c := range []struct {
		name       string
		status     string
		labels     []string
		dropFailed bool
		autoMerge  bool
		want       Need
	}{
		{name: "failed drop", status: "open", labels: []string{drop}, dropFailed: true, want: NeedDropFailed},
		{name: "failed drop before a question and a merge", status: "open", labels: []string{merge, human, drop}, dropFailed: true, want: NeedDropFailed},
		{name: "failed drop of a deferred bead", status: "deferred", labels: []string{drop}, dropFailed: true, want: NeedDropFailed},
		{name: "failed drop no longer requested", status: "open", labels: []string{beadtype.StageCI}, dropFailed: true, want: NeedNothing},
		{name: "question after a failed drop no longer requested", status: "blocked", labels: []string{human}, dropFailed: true, want: NeedAnswer},

		{name: "pending drop", status: "open", labels: []string{drop}, want: NeedNothing},
		{name: "pending drop hides a question", status: "blocked", labels: []string{beadtype.StageReview, human, drop}, want: NeedNothing},
		{name: "pending drop hides a merge", status: "open", labels: []string{merge, drop}, want: NeedNothing},

		{name: "question", status: "blocked", labels: []string{beadtype.StageImplement, human}, want: NeedAnswer},
		{name: "question with auto-merge", status: "blocked", labels: []string{merge, human}, autoMerge: true, want: NeedAnswer},
		{name: "question before a merge", status: "open", labels: []string{merge, human}, want: NeedAnswer},

		{name: "merge by hand", status: "open", labels: []string{merge}, want: NeedMergeLook},
		{name: "merge with auto-merge", status: "open", labels: []string{merge}, autoMerge: true, want: NeedNothing},
		{name: "merge in progress", status: "in_progress", labels: []string{merge}, want: NeedNothing},
		{name: "merge blocked", status: "blocked", labels: []string{merge}, want: NeedNothing},
		{name: "implement", status: "open", labels: []string{beadtype.StageImplement}, want: NeedNothing},
		{name: "changes", status: "open", labels: []string{beadtype.StageChanges}, want: NeedNothing},
		{name: "ci", status: "open", labels: []string{beadtype.StageCI}, want: NeedNothing},
		{name: "review", status: "open", labels: []string{beadtype.StageReview}, want: NeedNothing},
		{name: "no stage", status: "open", want: NeedNothing},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := beadtype.Bead{Status: c.status, Labels: c.labels}
			if got := NeedOf(&b, c.dropFailed, c.autoMerge); got != c.want {
				t.Errorf("NeedOf(%s %v, dropFailed %v, autoMerge %v) = %d, want %d",
					c.status, c.labels, c.dropFailed, c.autoMerge, got, c.want)
			}
		})
	}
}

func TestStateRecoveryHint(t *testing.T) {
	t.Parallel()
	const (
		pr = "If this bead adopted an existing branch, do not reset it. Drop the bead, which leaves the branch and its PR open, " +
			"then plan a new bead that adopts the branch. " +
			"A reset loses the saved PR reference, so the factory then looks up the PR by the bead's own branch name. "
		cleared = "A reset also clears review and CI requests. "
		reset   = "bd update t-1 --unset-metadata " + beadtype.MetaKey
		answer  = `, then factory answer t-1 "<what to do>"`
		drop    = ", or drop it: factory drop t-1"
		merged  = "Its PR had already merged when the drop ran, and the cleanup needs the saved progress. " +
			"A reset loses any follow-ups not filed yet. To reset it and let the cleanup finish: " + reset
	)
	cases := []struct {
		stage         string
		want, waiting string // waiting: with needs-human
	}{
		{beadtype.StageImplement, "To start it over: " + reset + drop, "To start it over: " + reset + answer + drop},
		{beadtype.StageCI, pr + "To reset: " + reset + drop, pr + "To reset: " + reset + answer + drop},
		{beadtype.StageReview, pr + "To reset: " + reset + drop, pr + "To reset: " + reset + answer + drop},
		{beadtype.StageChanges, pr + cleared + "To reset: " + reset + drop,
			pr + cleared + "Say what to change in your answer. To reset: " + reset + answer + drop},
		{beadtype.StageMerge, pr + "To reset: " + reset + drop, pr + "To reset: " + reset + answer + drop},
	}
	for _, c := range cases {
		t.Run(c.stage, func(t *testing.T) {
			t.Parallel()
			if got := StateRecoveryHint(&beadtype.Bead{ID: "t-1", Labels: []string{c.stage}}); got != c.want {
				t.Errorf("got  %s\nwant %s", got, c.want)
			}
			if got := StateRecoveryHint(&beadtype.Bead{ID: "t-1", Labels: []string{c.stage, beadtype.NeedsHuman}}); got != c.waiting {
				t.Errorf("waiting for an answer:\ngot  %s\nwant %s", got, c.waiting)
			}
			for _, labels := range [][]string{
				{c.stage, beadtype.DropRequested},
				{c.stage, beadtype.DropRequested, beadtype.NeedsHuman},
			} {
				if got := StateRecoveryHint(&beadtype.Bead{ID: "t-1", Labels: labels}); got != merged {
					t.Errorf("labels %v:\ngot  %s\nwant %s", labels, got, merged)
				}
			}
		})
	}
}

func TestBeadLeadItem(t *testing.T) {
	t.Parallel()
	const prURL = "https://github.com/o/r/pull/9"
	withState := func(b beadtype.Bead, raw string) beadtype.Bead {
		b.Metadata = map[string]json.RawMessage{beadtype.MetaKey: json.RawMessage(raw)}
		return b
	}
	marshalState := func(s State) string {
		s.V = StateVersion
		raw, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	longProposal := "I'll split\nit into " + strings.Repeat("x", 200)
	badRaw := `{"v":` + strings.Repeat("9", 200) + `}`
	badBead := withState(beadtype.Bead{ID: "t-bad", Title: "Bad JSON", Status: beadtype.StatusBlocked, Labels: []string{beadtype.NeedsHuman}}, badRaw)
	_, _, decodeErr := LoadState(&badBead)
	if decodeErr == nil || len(decodeErr.Error()) <= 160 {
		t.Fatalf("want long decode error, got %v", decodeErr)
	}
	verBead := withState(beadtype.Bead{ID: "t-ver", Title: "Wrong version", Status: beadtype.StatusBlocked, Labels: []string{beadtype.NeedsHuman, beadtype.StageChanges}}, `{"v":-1}`)

	cases := []struct {
		name       string
		bead       beadtype.Bead
		dropFailed bool
		autoMerge  bool
		want       LeadItem
		wantOK     bool
	}{
		{
			name:       "failed drop",
			bead:       beadtype.Bead{ID: "t-drop", Title: "Cancel it", Status: beadtype.StatusOpen, Labels: []string{beadtype.DropRequested}},
			dropFailed: true,
			want: LeadItem{
				Bead:   "t-drop",
				Title:  "Cancel it",
				Action: "drop failed",
				Detail: "the factory tries again each tick; look at why (factory logs)",
			},
			wantOK: true,
		},
		{
			name: "readable question",
			bead: withState(
				beadtype.Bead{ID: "t-q", Title: "Split it", Status: beadtype.StatusBlocked, Labels: []string{beadtype.NeedsHuman}},
				marshalState(State{PR: prURL, Question: &contract.Question{Proposal: "I'll split it in two.\nKeep both."}}),
			),
			want: LeadItem{
				Bead:   "t-q",
				Title:  "Split it",
				Action: "answer",
				Detail: "I'll split it in two. Keep both.",
				Link:   prURL,
			},
			wantOK: true,
		},
		{
			name: "readable question clipped to one line",
			bead: withState(
				beadtype.Bead{ID: "t-long", Title: "Long", Status: beadtype.StatusBlocked, Labels: []string{beadtype.NeedsHuman}},
				marshalState(State{PR: prURL, Question: &contract.Question{Proposal: longProposal}}),
			),
			want: LeadItem{
				Bead:   "t-long",
				Title:  "Long",
				Action: "answer",
				Detail: OneLine(longProposal, 160),
				Link:   prURL,
			},
			wantOK: true,
		},
		{
			name: "readable state with no question",
			bead: withState(
				beadtype.Bead{ID: "t-noq", Title: "Asks", Status: beadtype.StatusBlocked, Labels: []string{beadtype.NeedsHuman}},
				marshalState(State{PR: prURL}),
			),
			want: LeadItem{
				Bead:   "t-noq",
				Title:  "Asks",
				Action: "answer",
				Link:   prURL,
			},
			wantOK: true,
		},
		{
			name: "no stored state",
			bead: beadtype.Bead{ID: "t-empty", Title: "Asks", Status: beadtype.StatusBlocked, Labels: []string{beadtype.NeedsHuman}},
			want: LeadItem{
				Bead:   "t-empty",
				Title:  "Asks",
				Action: "answer",
			},
			wantOK: true,
		},
		{
			name: "unreadable question decode error clipped",
			bead: badBead,
			want: LeadItem{
				Bead:   "t-bad",
				Title:  "Bad JSON",
				Action: "answer",
				Detail: "could not read the question: " + OneLine(decodeErr.Error(), 160) + ". " + StateRecoveryHint(&badBead),
			},
			wantOK: true,
		},
		{
			name: "unreadable question unsupported version at changes",
			bead: verBead,
			want: LeadItem{
				Bead:   "t-ver",
				Title:  "Wrong version",
				Action: "answer",
				Detail: fmt.Sprintf("could not read the question: t-ver: metadata %s: unreadable state: version -1, this dispatcher reads %d. %s",
					beadtype.MetaKey, StateVersion, StateRecoveryHint(&verBead)),
			},
			wantOK: true,
		},
		{
			name:   "merge look needs GitHub observation",
			bead:   beadtype.Bead{ID: "t-m", Title: "Land", Status: beadtype.StatusOpen, Labels: []string{beadtype.StageMerge}},
			wantOK: false,
		},
		{
			name:   "no need",
			bead:   beadtype.Bead{ID: "t-i", Title: "Build", Status: beadtype.StatusOpen, Labels: []string{beadtype.StageImplement}},
			wantOK: false,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, ok := BeadLeadItem(&c.bead, c.dropFailed, c.autoMerge)
			if ok != c.wantOK {
				t.Fatalf("ok = %v, want %v (item = %+v)", ok, c.wantOK, got)
			}
			if got != c.want {
				t.Errorf("got  %+v\nwant %+v", got, c.want)
			}
		})
	}
}

func TestMergeLeadItem(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		bead beadtype.Bead
		pr   ghtype.PR
		want LeadItem
	}{
		{
			name: "single digit PR",
			bead: beadtype.Bead{ID: "t-2", Title: "Ship it"},
			pr:   ghtype.PR{Number: 4, URL: "https://github.com/o/r/pull/4"},
			want: LeadItem{
				Bead:   "t-2",
				Title:  "Ship it",
				Action: "merge #4",
				Link:   "https://github.com/o/r/pull/4",
			},
		},
		{
			name: "multi digit PR",
			bead: beadtype.Bead{ID: "factory-tpu.12", Title: "Land fix"},
			pr:   ghtype.PR{Number: 123, URL: "https://github.com/o/r/pull/123"},
			want: LeadItem{
				Bead:   "factory-tpu.12",
				Title:  "Land fix",
				Action: "merge #123",
				Link:   "https://github.com/o/r/pull/123",
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := MergeLeadItem(&c.bead, &c.pr); got != c.want {
				t.Errorf("got  %+v\nwant %+v", got, c.want)
			}
		})
	}
}

func TestUncheckedMergeLeadItem(t *testing.T) {
	t.Parallel()
	const (
		statePR = "https://github.com/o/r/pull/7"
		livePR  = "https://github.com/o/r/pull/8"
	)
	longErr := errors.New("checks on main:\n" + strings.Repeat("x", 200))
	cases := []struct {
		name string
		bead beadtype.Bead
		view View
		err  error
		want LeadItem
	}{
		{
			name: "observed PR URL takes precedence over state PR URL",
			bead: beadtype.Bead{ID: "t-1", Title: "Add a"},
			view: View{State: State{PR: statePR}, PR: &ghtype.PR{URL: livePR}},
			err:  errors.New("checks on main: HTTP 502: bad gateway"),
			want: LeadItem{
				Bead:   "t-1",
				Title:  "Add a",
				Action: "not checked",
				Detail: "could not check whether it is ready to merge: checks on main: HTTP 502: bad gateway",
				Link:   livePR,
			},
		},
		{
			name: "state PR URL fallback when PR not read",
			bead: beadtype.Bead{ID: "t-2", Title: "Add b"},
			view: View{State: State{PR: statePR}},
			err:  errors.New("read " + statePR + ": broken"),
			want: LeadItem{
				Bead:   "t-2",
				Title:  "Add b",
				Action: "not checked",
				Detail: "could not check whether it is ready to merge: read " + statePR + ": broken",
				Link:   statePR,
			},
		},
		{
			name: "no PR URL known",
			bead: beadtype.Bead{ID: "t-3", Title: "No PR"},
			view: View{},
			err:  errors.New("HTTP 502\nbad gateway"),
			want: LeadItem{
				Bead:   "t-3",
				Title:  "No PR",
				Action: "not checked",
				Detail: "could not check whether it is ready to merge: HTTP 502 bad gateway",
			},
		},
		{
			name: "long error clipped",
			bead: beadtype.Bead{ID: "t-4", Title: "Long"},
			view: View{State: State{PR: statePR}},
			err:  longErr,
			want: LeadItem{
				Bead:   "t-4",
				Title:  "Long",
				Action: "not checked",
				Detail: "could not check whether it is ready to merge: " + OneLine(longErr.Error(), 160),
				Link:   statePR,
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := UncheckedMergeLeadItem(&c.bead, c.view, c.err); got != c.want {
				t.Errorf("got  %+v\nwant %+v", got, c.want)
			}
		})
	}
}

func TestUncheckedRepoLeadItems(t *testing.T) {
	t.Parallel()
	locked := errors.New("database is locked\n(bd: exit status 1)")
	longErr := errors.New("locked " + strings.Repeat("x", 200))
	cases := []struct {
		name string
		got  LeadItem
		want LeadItem
	}{
		{
			name: "failed bead check",
			got:  UncheckedBeadsLeadItem("demo", locked),
			want: LeadItem{
				Bead:   "demo",
				Title:  "beads",
				Action: "not checked",
				Detail: "could not check whether any need you: database is locked (bd: exit status 1)",
			},
		},
		{
			name: "failed goal check",
			got:  UncheckedGoalsLeadItem("demo", errors.New("read the product brief: "+locked.Error())),
			want: LeadItem{
				Bead:   "demo",
				Title:  "goals",
				Action: "not checked",
				Detail: "could not check whether any need you: read the product brief: database is locked (bd: exit status 1)",
			},
		},
		{
			name: "long error clipped",
			got:  UncheckedBeadsLeadItem("demo", longErr),
			want: LeadItem{
				Bead:   "demo",
				Title:  "beads",
				Action: "not checked",
				Detail: "could not check whether any need you: " + OneLine(longErr.Error(), 160),
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if c.got != c.want {
				t.Errorf("got  %+v\nwant %+v", c.got, c.want)
			}
		})
	}
}

func TestIdleGoalLeadItem(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		goal contract.Goal
		want LeadItem
	}{
		{
			name: "idle goal",
			goal: contract.Goal{ID: "export", Goal: "Export to CSV."},
			want: LeadItem{
				Bead:   "export",
				Title:  "Export to CSV.",
				Action: "goal done?",
				Detail: "its work has all closed, none for a week; factory goal done export, or factory goal not-yet export",
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := IdleGoalLeadItem(c.goal); got != c.want {
				t.Errorf("got  %+v\nwant %+v", got, c.want)
			}
		})
	}
}

func TestStatusWord(t *testing.T) {
	for _, c := range []struct {
		name string
		b    beadtype.Bead
		want string
	}{
		{"agent", beadtype.Bead{Status: "in_progress", Assignee: runrec.RunPrefix + "123", Labels: []string{beadtype.StageImplement}}, "working"},
		{"hand claim", beadtype.Bead{Status: "in_progress", Assignee: "eric", Labels: []string{beadtype.StageImplement}}, "held:eric"},
		{"taken over", beadtype.Bead{Status: "blocked", Labels: []string{beadtype.StageReview}}, "held"},
		{"unstarted", beadtype.Bead{Status: "open", Labels: []string{beadtype.StageImplement}}, "queued"},
		{"review slot", beadtype.Bead{Status: "open", Labels: []string{beadtype.StageReview}}, "queued"},
		{"changes slot", beadtype.Bead{Status: "open", Labels: []string{beadtype.StageChanges}}, "queued"},
		{"ci", beadtype.Bead{Status: "open", Labels: []string{beadtype.StageCI}}, "waiting"},
		{"merge line", beadtype.Bead{Status: "open", Labels: []string{beadtype.StageMerge}}, "waiting"},
		{"drop requested", beadtype.Bead{Status: "in_progress", Assignee: runrec.RunPrefix + "123", Labels: []string{beadtype.StageImplement, beadtype.DropRequested}}, "dropping"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := statusWord(&c.b); got != c.want {
				t.Errorf("statusWord = %q, want %q", got, c.want)
			}
		})
	}
}

func TestStatus(t *testing.T) {
	pr1 := "https://github.com/o/r/pull/1"
	pr2 := "https://github.com/o/r/pull/2"
	cases := []struct {
		name    string
		all     []beadtype.Bead
		prs     map[string]string
		ready   map[string]bool
		holders map[string]string
		want    RepoStatus
	}{
		{
			name: "working",
			all: []beadtype.Bead{
				{ID: "b-1", Title: "Build", Status: "in_progress", Assignee: runrec.RunPrefix + "42", Labels: []string{beadtype.StageImplement}},
			},
			want: RepoStatus{
				Listed: []StatusRow{{ID: "b-1", Title: "Build", Stage: beadtype.StageImplement, Word: "working"}},
			},
		},
		{
			name: "held by person",
			all: []beadtype.Bead{
				{ID: "b-1", Title: "Manual", Status: "in_progress", Assignee: "eric", Labels: []string{beadtype.StageImplement}},
			},
			want: RepoStatus{
				Listed: []StatusRow{{ID: "b-1", Title: "Manual", Stage: beadtype.StageImplement, Word: "held:eric"}},
			},
		},
		{
			name: "held blocked",
			all: []beadtype.Bead{
				{ID: "b-1", Title: "Paused", Status: "blocked", Labels: []string{beadtype.StageReview}},
			},
			prs: map[string]string{"b-1": pr1},
			want: RepoStatus{
				Listed: []StatusRow{{ID: "b-1", Title: "Paused", Stage: beadtype.StageReview, Word: "held", PR: pr1}},
			},
		},
		{
			name: "dropping",
			all: []beadtype.Bead{
				{ID: "b-1", Title: "Cancel", Status: "in_progress", Assignee: runrec.RunPrefix + "7", Labels: []string{beadtype.StageImplement, beadtype.DropRequested}},
				{ID: "b-2", Title: "Drop deferred", Status: "deferred", Labels: []string{beadtype.DropRequested}},
				{ID: "b-3", Title: "Drop backlog", Status: "open", Labels: []string{beadtype.DropRequested}},
			},
			want: RepoStatus{
				Listed: []StatusRow{
					{ID: "b-1", Title: "Cancel", Stage: beadtype.StageImplement, Word: "dropping"},
					{ID: "b-2", Title: "Drop deferred", Stage: "", Word: "dropping"},
					{ID: "b-3", Title: "Drop backlog", Stage: "", Word: "dropping"},
				},
			},
		},
		{
			name: "queued with PR is listed",
			all: []beadtype.Bead{
				{ID: "b-1", Title: "In review", Status: "open", Labels: []string{beadtype.StageReview}},
			},
			prs:   map[string]string{"b-1": pr1},
			ready: map[string]bool{},
			want: RepoStatus{
				Listed: []StatusRow{{ID: "b-1", Title: "In review", Stage: beadtype.StageReview, Word: "queued", PR: pr1}},
			},
		},
		{
			name: "waiting on CI and merge",
			all: []beadtype.Bead{
				{ID: "b-ci", Title: "Tests", Status: "open", Labels: []string{beadtype.StageCI}},
				{ID: "b-merge", Title: "Land", Status: "open", Labels: []string{beadtype.StageMerge}},
			},
			prs: map[string]string{"b-ci": pr1, "b-merge": pr2},
			want: RepoStatus{
				Listed: []StatusRow{
					{ID: "b-merge", Title: "Land", Stage: beadtype.StageMerge, Word: "waiting", PR: pr2},
					{ID: "b-ci", Title: "Tests", Stage: beadtype.StageCI, Word: "waiting", PR: pr1},
				},
			},
		},
		{
			name: "slot count",
			all: []beadtype.Bead{
				{ID: "b-1", Title: "First", Status: "open", Labels: []string{beadtype.StageImplement}},
				{ID: "b-2", Title: "Second", Status: "open", Labels: []string{beadtype.StageChanges}},
			},
			ready: map[string]bool{"b-1": true, "b-2": true},
			want:  RepoStatus{Slot: 2},
		},
		{
			name: "dependency count",
			all: []beadtype.Bead{
				{ID: "b-1", Title: "Blocked dep", Status: "open", Labels: []string{beadtype.StageImplement, "area:api"}},
				{ID: "b-2", Title: "Ready", Status: "open", Labels: []string{beadtype.StageImplement}},
			},
			ready:   map[string]bool{"b-2": true},
			holders: map[string]string{"area:api": "b-0"},
			want:    RepoStatus{Dep: 1, Slot: 1},
		},
		{
			name: "ready unknown counts as slot unless area held",
			all: []beadtype.Bead{
				{ID: "b-1", Title: "No area", Status: "open", Labels: []string{beadtype.StageImplement}},
				{ID: "b-2", Title: "Held area", Status: "open", Labels: []string{beadtype.StageImplement, "area:ui"}},
			},
			ready:   nil,
			holders: map[string]string{"area:ui": "b-0"},
			want:    RepoStatus{Slot: 1, Work: map[string]int{"area:ui": 1}},
		},
		{
			name: "per area count",
			all: []beadtype.Bead{
				{ID: "b-1", Title: "API 1", Status: "open", Labels: []string{beadtype.StageImplement, "area:api"}},
				{ID: "b-2", Title: "API 2", Status: "open", Labels: []string{beadtype.StageImplement, "area:api"}},
				{ID: "b-3", Title: "CLI 1", Status: "open", Labels: []string{beadtype.StageImplement, "area:cli"}},
			},
			ready:   map[string]bool{"b-1": true, "b-2": true, "b-3": true},
			holders: map[string]string{"area:api": "h-api", "area:cli": "h-cli"},
			want:    RepoStatus{Work: map[string]int{"area:api": 2, "area:cli": 1}},
		},
		{
			name: "to approve count",
			all: []beadtype.Bead{
				{ID: "b-1", Title: "Shaped, a risk", Status: "open", Labels: []string{beadtype.Ready, Refined, beadtype.RiskLabel("security")}},
				{ID: "b-2", Title: "Shaped, no risk", Status: "open", Labels: []string{beadtype.Ready, Refined}},
				{ID: "b-3", Title: "Not shaped, a risk", Status: "open", Labels: []string{beadtype.Ready, beadtype.RiskLabel("security")}},
				{ID: "b-4", Title: "Ready in stage", Status: "open", Labels: []string{beadtype.Ready, beadtype.StageImplement}},
				{ID: "b-5", Title: "Shaped, a risk, closed", Status: "closed", Labels: []string{beadtype.Ready, Refined, beadtype.RiskLabel("security")}},
			},
			ready: map[string]bool{"b-4": true},
			want:  RepoStatus{ToApprove: 1, Slot: 1},
		},
		{
			name: "unplanned count",
			all: []beadtype.Bead{
				{ID: "b-1", Title: "Needs plan", Status: "open"},
				{ID: "b-2", Title: "Epic", Type: "epic", Status: "open"},
				{ID: "b-3", Title: "Blocked", Status: "blocked"},
				{ID: "b-4", Title: "Needs human", Status: "blocked", Labels: []string{beadtype.NeedsHuman}},
			},
			want: RepoStatus{Unplanned: 1},
		},
		{
			name: "needs human excluded unless dropping",
			all: []beadtype.Bead{
				{ID: "b-1", Title: "Question", Status: "blocked", Labels: []string{beadtype.StageImplement, beadtype.NeedsHuman}},
				{ID: "b-2", Title: "Question dropped", Status: "blocked", Labels: []string{beadtype.StageImplement, beadtype.NeedsHuman, beadtype.DropRequested}},
			},
			want: RepoStatus{
				Listed: []StatusRow{{ID: "b-2", Title: "Question dropped", Stage: beadtype.StageImplement, Word: "dropping"}},
			},
		},
		{
			name: "stage rank order and id tiebreak",
			all: []beadtype.Bead{
				{ID: "z-impl", Title: "Impl Z", Status: "in_progress", Assignee: runrec.RunPrefix + "1", Labels: []string{beadtype.StageImplement}},
				{ID: "a-impl", Title: "Impl A", Status: "in_progress", Assignee: runrec.RunPrefix + "2", Labels: []string{beadtype.StageImplement}},
				{ID: "b-ci", Title: "CI", Status: "open", Labels: []string{beadtype.StageCI}},
				{ID: "b-rev", Title: "Review", Status: "in_progress", Assignee: runrec.RunPrefix + "3", Labels: []string{beadtype.StageReview}},
				{ID: "b-chg", Title: "Changes", Status: "in_progress", Assignee: runrec.RunPrefix + "4", Labels: []string{beadtype.StageChanges}},
				{ID: "b-mrg", Title: "Merge", Status: "open", Labels: []string{beadtype.StageMerge}},
			},
			want: RepoStatus{
				Listed: []StatusRow{
					{ID: "b-mrg", Title: "Merge", Stage: beadtype.StageMerge, Word: "waiting"},
					{ID: "b-chg", Title: "Changes", Stage: beadtype.StageChanges, Word: "working"},
					{ID: "b-rev", Title: "Review", Stage: beadtype.StageReview, Word: "working"},
					{ID: "b-ci", Title: "CI", Stage: beadtype.StageCI, Word: "waiting"},
					{ID: "a-impl", Title: "Impl A", Stage: beadtype.StageImplement, Word: "working"},
					{ID: "z-impl", Title: "Impl Z", Stage: beadtype.StageImplement, Word: "working"},
				},
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			orig := slices.Clone(c.all)
			got := Status(c.all, c.prs, c.ready, c.holders, false)
			if !slices.Equal(got.Listed, c.want.Listed) {
				t.Errorf("Listed = %+v, want %+v", got.Listed, c.want.Listed)
			}
			if got.Slot != c.want.Slot || got.Dep != c.want.Dep || got.ToApprove != c.want.ToApprove || got.Unplanned != c.want.Unplanned {
				t.Errorf("counts = (slot:%d dep:%d toApprove:%d unplanned:%d), want (slot:%d dep:%d toApprove:%d unplanned:%d)",
					got.Slot, got.Dep, got.ToApprove, got.Unplanned,
					c.want.Slot, c.want.Dep, c.want.ToApprove, c.want.Unplanned)
			}
			if !maps.Equal(got.Work, c.want.Work) {
				t.Errorf("Work = %v, want %v", got.Work, c.want.Work)
			}
			for i := range orig {
				if c.all[i].ID != orig[i].ID {
					t.Errorf("input slice reordered at %d: got %q, want %q", i, c.all[i].ID, orig[i].ID)
				}
			}
		})
	}
}
