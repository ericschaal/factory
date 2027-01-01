package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/notify"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
)

func TestRenderNeedsYou(t *testing.T) {
	cases := []struct {
		name  string
		items []pipeline.LeadItem
		want  string
	}{
		{
			name: "empty",
			want: "Nothing needs you\n",
		},
		{
			name: "answer only",
			items: []pipeline.LeadItem{
				{Bead: "factory-5f6", Title: "Split it", Action: "answer", Detail: "Should it be split?", Link: "https://github.com/o/r/pull/3"},
			},
			want: "Needs you\n" +
				"  answer factory-5f6 \"Split it\": Should it be split?  https://github.com/o/r/pull/3\n",
		},
		{
			name: "answer and merge",
			items: []pipeline.LeadItem{
				{Bead: "t-1", Title: "Split it", Action: "answer", Detail: "Should it be split?", Link: "https://github.com/o/r/pull/3"},
				{Bead: "t-2", Title: "Ship it", Action: "merge #4", Link: "https://github.com/o/r/pull/4"},
			},
			want: "Needs you\n" +
				"  answer   t-1 \"Split it\": Should it be split?  https://github.com/o/r/pull/3\n" +
				"  merge #4 t-2 \"Ship it\"  https://github.com/o/r/pull/4\n",
		},
		{
			name: "long and varied bead ids",
			items: []pipeline.LeadItem{
				{Bead: "factory-5f6", Title: "Split it", Action: "answer", Detail: "I'll split it.", Link: "https://github.com/o/r/pull/3"},
				{Bead: "factory-tpu.12", Title: "Ship it", Action: "merge #123", Link: "https://github.com/o/r/pull/123"},
			},
			want: "Needs you\n" +
				"  answer     factory-5f6    \"Split it\": I'll split it.  https://github.com/o/r/pull/3\n" +
				"  merge #123 factory-tpu.12 \"Ship it\"  https://github.com/o/r/pull/123\n",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := renderNeedsYou(c.items)
			if got != c.want {
				t.Errorf("got:\n%s\nwant:\n%s", got, c.want)
			}
			if len(c.items) < 2 {
				return
			}
			lines := strings.Split(strings.TrimSuffix(got, "\n"), "\n")[1:]
			beadCol := strings.Index(lines[0], c.items[0].Bead)
			titleCol := strings.Index(lines[0], fmt.Sprintf("%q", c.items[0].Title))
			for i, it := range c.items {
				if n := strings.Count(lines[i], it.Bead); n != 1 {
					t.Errorf("row %d mentions %q %d times: %q", i, it.Bead, n, lines[i])
				}
				if col := strings.Index(lines[i], it.Bead); col != beadCol {
					t.Errorf("row %d bead col = %d, want %d:\n%s", i, col, beadCol, got)
				}
				if col := strings.Index(lines[i], fmt.Sprintf("%q", it.Title)); col != titleCol {
					t.Errorf("row %d title col = %d, want %d:\n%s", i, col, titleCol, got)
				}
			}
		})
	}
}

// statusStore is a repo's beads and goals as Status reads them, with the
// errors its reads fail with. A read Status does not make panics.
type statusStore struct {
	beadStore
	beads   []beads.Bead     // what every list but the deferred one returns
	listErr map[string]error // by the status listed
	kv      map[string]string
	kvErr   map[string]error

	ready    []beads.Bead
	readyErr error
}

func (s statusStore) List(_ context.Context, status, _ string) ([]beads.Bead, error) {
	if err := s.listErr[status]; err != nil {
		return nil, err
	}
	if status == beads.StatusDeferred {
		return nil, nil
	}
	return s.beads, nil
}

func (s statusStore) Ready(context.Context, []string) ([]beads.Bead, error) {
	return s.ready, s.readyErr
}

func (s statusStore) KVGet(_ context.Context, key string) (string, bool, error) {
	v, ok := s.kv[key]
	return v, ok, s.kvErr[key]
}

// A read that fails says so in the section that opens the status, beside what
// the other reads and the other repos found.
func TestStatusNeedsYouFailedReads(t *testing.T) {
	const active = "open,in_progress,blocked"
	asks := []beads.Bead{{ID: "t-1", Title: "Asks", Status: beads.StatusBlocked, Labels: []string{beads.NeedsHuman}}}
	withState := func(raw string, stages ...string) statusStore {
		b := asks[0]
		b.Labels = append([]string{beads.NeedsHuman}, stages...)
		b.Metadata = map[string]json.RawMessage{beads.MetaKey: json.RawMessage(raw)}
		return statusStore{beads: []beads.Bead{b}}
	}
	bad := withState(`{"v":` + strings.Repeat("9", 200) + `}`)
	_, _, decodeErr := pipeline.LoadState(&bad.beads[0])
	if decodeErr == nil || len(decodeErr.Error()) <= 160 {
		t.Fatalf("want a long decode error, got %v", decodeErr)
	}
	const unread = "Needs you\n  answer t-1 \"Asks\": could not read the question: "
	const commands = "bd update t-1 --unset-metadata " + beads.MetaKey +
		`, then factory answer t-1 "<what to do>", or drop it: factory drop t-1` + "\n"
	const hint = ". To start it over: " + commands
	const resetPR = ". If this bead adopted an existing branch, do not reset it. Drop the bead, which leaves the branch and its PR open, " +
		"then plan a new bead that adopts the branch. " +
		"A reset loses the saved PR reference, so the factory then looks up the PR by the bead's own branch name. "
	const resetChanges = "A reset also clears review and CI requests. Say what to change in your answer. "
	version := unread + fmt.Sprintf("t-1: metadata %s: unreadable state: version -1, this dispatcher reads %d", beads.MetaKey, pipeline.StateVersion)
	goals := map[string]string{BriefKey: `{"purpose":"p","goals":[{"id":"export","goal":"Export to CSV.","done":"d"}]}`}
	locked := errors.New("database is locked\n(bd: exit status 1)")
	long := errors.New("locked " + strings.Repeat("x", 200))
	unchecked := func(what, cause string) string {
		return fmt.Sprintf("  not checked demo %q: could not check whether any need you: %s\n", what, cause)
	}
	const oneLine = "database is locked (bd: exit status 1)"
	const answer = "  answer      t-1  \"Asks\"\n"

	cases := []struct {
		name        string
		demo        statusStore
		healthy     *statusStore // a second repo, listed first
		want        string       // the section that opens the status
		unavailable bool         // demo's summary says bd is unavailable
	}{
		{name: "all read, nothing waits", demo: statusStore{kv: goals}, want: "Nothing needs you\n"},
		{name: "bead listing fails",
			demo: statusStore{listErr: map[string]error{active: locked}},
			want: "Needs you\n" + unchecked("beads", oneLine), unavailable: true},
		{name: "deferred listing fails",
			demo: statusStore{listErr: map[string]error{beads.StatusDeferred: locked}},
			want: "Needs you\n" + unchecked("beads", oneLine), unavailable: true},
		{name: "long cause is cut",
			demo: statusStore{listErr: map[string]error{active: long}},
			want: "Needs you\n" + unchecked("beads", pipeline.OneLine(long.Error(), 160)), unavailable: true},
		{name: "question state does not decode",
			demo: bad,
			want: unread + pipeline.OneLine(decodeErr.Error(), 160) + hint},
		{name: "question state version unsupported",
			demo: withState(`{"v":-1}`),
			want: version + hint},
		{name: "unreadable question at implement",
			demo: withState(`{"v":-1}`, beads.StageImplement),
			want: version + hint},
		{name: "unreadable question at changes",
			demo: withState(`{"v":-1}`, beads.StageChanges),
			want: version + resetPR + resetChanges + "To reset: " + commands},
		{name: "unreadable question at CI",
			demo: withState(`{"v":-1}`, beads.StageCI),
			want: version + resetPR + "To reset: " + commands},
		{name: "unreadable question at review",
			demo: withState(`{"v":-1}`, beads.StageReview),
			want: version + resetPR + "To reset: " + commands},
		{name: "unreadable question at merge",
			demo: withState(`{"v":-1}`, beads.StageMerge),
			want: version + resetPR + "To reset: " + commands},
		{name: "brief unread",
			demo: statusStore{beads: asks, kvErr: map[string]error{BriefKey: locked}},
			want: "Needs you\n" + answer + unchecked("goals", "read the product brief: "+oneLine)},
		{name: "goal's beads unread",
			demo: statusStore{beads: asks, kv: goals, listErr: map[string]error{beads.StatusAll: locked}},
			want: "Needs you\n" + answer + unchecked("goals", oneLine)},
		{name: "goal answers unread",
			demo: statusStore{beads: asks, kv: goals, kvErr: map[string]error{NotYetKey: locked}},
			want: "Needs you\n" + answer + unchecked("goals", "read the goal answers: "+oneLine)},
		{name: "healthy repo beside a failed one",
			healthy: &statusStore{beads: asks},
			demo:    statusStore{listErr: map[string]error{active: locked}},
			want:    "Needs you\n" + answer + unchecked("beads", oneLine), unavailable: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			repo := func(name string, bd statusStore) *Repo {
				dir := t.TempDir()
				return testRepo(&Repo{Name: name, Path: dir, BD: bd, Log: events.Open(dir, name)}, nil)
			}
			var repos []*Repo
			if c.healthy != nil {
				repos = append(repos, repo("app", *c.healthy))
			}
			repos = append(repos, repo("demo", c.demo))
			ctrl := config.ControlFile(filepath.Join(t.TempDir(), "state.json"))

			st := Status(t.Context(), &config.Global{}, ctrl, repos, time.Now())
			_, rest, _ := strings.Cut(st, "\n\n")
			section, _, ok := strings.Cut(rest, "\n"+repos[0].Name)
			if !ok {
				t.Fatalf("no %s section in status:\n%s", repos[0].Name, st)
			}
			if section != c.want {
				t.Errorf("status opens with:\n%s\nwant:\n%s", section, c.want)
			}
			if got := strings.Contains(st, "\ndemo\n  bd unavailable: "); got != c.unavailable {
				t.Errorf("demo's summary says bd unavailable: %v, want %v:\n%s", got, c.unavailable, st)
			}
		})
	}
}

// A failed dependency check is reported in its repo's section only, and the
// repo's rows and counts still follow.
func TestStatusFailedDependencyCheck(t *testing.T) {
	working := beads.Bead{ID: "t-1", Title: "Runs", Status: beads.StatusInProgress, Assignee: runrec.RunPrefix + "r1",
		Labels: []string{beads.StageImplement, "area:ui"}}
	free := beads.Bead{ID: "t-2", Title: "Free", Status: beads.StatusOpen, Labels: []string{beads.StageImplement}}
	blocked := beads.Bead{ID: "t-3", Title: "Blocked", Status: beads.StatusOpen, Labels: []string{beads.StageImplement}}
	held := beads.Bead{ID: "t-4", Title: "Held", Status: beads.StatusOpen, Labels: []string{beads.StageImplement, "area:ui"}}
	store := statusStore{beads: []beads.Bead{working, free, blocked, held}, ready: []beads.Bead{free, held}}
	failed := store
	failed.ready, failed.readyErr = nil, errors.New("database is locked\n(bd: exit status 1)")

	var repos []*Repo
	for _, r := range []struct {
		name string
		bd   statusStore
	}{{"app", store}, {"demo", failed}} {
		dir := t.TempDir()
		repos = append(repos, testRepo(&Repo{Name: r.name, Path: dir, BD: r.bd, Log: events.Open(dir, r.name)}, nil))
	}
	ctrl := config.ControlFile(filepath.Join(t.TempDir(), "state.json"))
	st := Status(t.Context(), &config.Global{}, ctrl, repos, time.Now())

	const row = "  implement working   t-1            \"Runs\"\n"
	const wait = "  1 bead(s) waiting on area:ui, held by t-1"
	want := "\napp\n" + row +
		"  1 more bead(s) waiting for an agent slot\n" +
		"  1 bead(s) waiting on a dependency\n" + wait + "\n" +
		"\ndemo\n" +
		"  could not check dependencies, so counts for agent slots or paths may include beads blocked by dependencies: database is locked (bd: exit status 1)\n" +
		row + "  2 more bead(s) waiting for an agent slot\n" + wait
	if !strings.HasSuffix(st, want) {
		t.Errorf("status:\n%s\nwant it to end with:\n%s", st, want)
	}
}

func TestE2EStatusUnreadableQuestionRecovery(t *testing.T) {
	h := newHarness(t, 1, true)
	id := h.bead("Asks", "a.txt", "a\n", beads.NeedsHuman)
	if err := h.bd.Update(h.ctx, id, "eric", beads.Update{
		Status: beads.StatusBlocked, State: map[string]int{"v": pipeline.StateVersion + 1},
	}); err != nil {
		t.Fatal(err)
	}
	st := Status(h.ctx, h.global, h.d.Control, h.d.Repos, h.d.Now())
	reset := []string{"bd", "update", id, "--unset-metadata", beads.MetaKey}
	want := strings.Join(reset, " ") + ", then factory answer " + id + ` "<what to do>"`
	if !strings.Contains(st, want) {
		t.Fatalf("status lacks %q:\n%s", want, st)
	}

	run(t, h.repo, reset[0], reset[1:]...)
	if b := h.show(id); b.Status != beads.StatusBlocked || !b.Has(beads.NeedsHuman) {
		t.Fatalf("after clearing state, want blocked with needs-human, got %s %v", b.Status, b.Labels)
	}
	if _, err := Answer(h.ctx, h.r, id, "Carry on."); err != nil {
		t.Fatal(err)
	}
	if b := h.show(id); b.Status != beads.StatusOpen || b.Has(beads.NeedsHuman) {
		t.Fatalf("after answering, want open without needs-human, got %s %v", b.Status, b.Labels)
	}
}

// A needs-human bead is listed with the first line of its question and its PR.
func TestE2EStatusNeedsYouAnswer(t *testing.T) {
	h := newHarness(t, 1, true)
	id := h.bead("Asks", "a.txt", "a\n")
	pr := "https://github.com/o/r/pull/9"
	rec := runrec.Write{Run: "r1", Mode: "new", Outcome: "needs-human", PR: pr,
		Started: time.Now(), Ended: time.Now(),
		Question: &contract.Question{Proposal: "I'll split it in two.", Ask: "Split it?",
			Options: []contract.Option{{Choice: "yes", Consequence: "two PRs"}, {Choice: "no", Consequence: "one PR"}}, Pick: "A", Why: "small"}}
	if err := h.d.commit(h.ctx, h.r, id, "r1", pipeline.State{}, &rec, beads.Update{Status: "blocked", Add: []string{beads.NeedsHuman}}); err != nil {
		t.Fatal(err)
	}
	st := Status(h.ctx, h.global, h.d.Control, h.d.Repos, h.d.Now())
	want := "Needs you\n  answer " + id + ` "Asks": I'll split it in two.  ` + pr
	if !strings.Contains(st, want) || strings.Contains(st, "Split it?") {
		t.Fatalf("status = \n%s", st)
	}
	_, rest, ok := strings.Cut(st, "\n\n"+h.r.Name)
	if !ok {
		t.Fatalf("no %s section in status:\n%s", h.r.Name, st)
	}
	if strings.Contains(rest, id) {
		t.Errorf("bead listed outside the section:\n%s", st)
	}
	// The lead picks the other option from Tell me more; the answer spells it out.
	h.d.HandleReply(h.ctx, notify.Reply{Data: answerData("t", id, rec.Question.ID, "B")})
	if len(h.d.tickNow) == 0 {
		t.Error("the answered bead waits for the next tick")
	}
	if s, _, _ := pipeline.LoadState(h.show(id)); s.Answer != "Go with B: no." || h.show(id).Status != "open" {
		t.Errorf("after B: status %s, answer %q", h.show(id).Status, s.Answer)
	}
}
