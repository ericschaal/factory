package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/filelock"
	"github.com/ericschaal/factory/internal/pipeline"
)

type briefKVStore struct {
	beadStore
	mu   sync.Mutex
	kv   map[string]string
	list []beads.Bead
	// Each hook, when set, runs outside mu: afterGet once a read of key has
	// its value, beforeSet ahead of a write of key, beforeList ahead of a
	// listing.
	afterGet   func(key string)
	beforeSet  func(key string)
	beforeList func()
}

func (s *briefKVStore) KVGet(_ context.Context, key string) (string, bool, error) {
	s.mu.Lock()
	v, ok := s.kv[key]
	s.mu.Unlock()
	if s.afterGet != nil {
		s.afterGet(key)
	}
	return v, ok, nil
}

func (s *briefKVStore) KVSet(_ context.Context, key, value string) error {
	if s.beforeSet != nil {
		s.beforeSet(key)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.kv == nil {
		s.kv = map[string]string{}
	}
	s.kv[key] = value
	return nil
}

func (s *briefKVStore) List(_ context.Context, _, _ string) ([]beads.Bead, error) {
	if s.beforeList != nil {
		s.beforeList()
	}
	return slices.Clone(s.list), nil
}

func (s *briefKVStore) stored(key string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.kv[key]
}

func migrationEvents(t *testing.T, log *events.Log) int {
	t.Helper()
	evs, err := log.Read()
	if err != nil {
		t.Fatalf("read events: %v", err)
	}
	n := 0
	for _, ev := range evs {
		if ev.Event == events.BriefMigrated {
			n++
		}
	}
	return n
}

func TestLoadBriefLegacyCharter(t *testing.T) {
	t.Parallel()

	newRepo := func(t *testing.T) (*Repo, *briefKVStore) {
		t.Helper()
		dir := t.TempDir()
		store := &briefKVStore{}
		return &Repo{Name: "sample", Path: dir, BD: store, Log: events.Open(dir, "sample")}, store
	}

	t.Run("failed brief read prevents import", func(t *testing.T) {
		t.Parallel()
		r, _ := newRepo(t)
		writeFile(t, charterPath(r.Path), "Legacy purpose")
		bin := filepath.Join(r.Path, "bd")
		script := `#!/bin/sh
case "$2" in
  get) echo '{"error":"invalid manifest"}'; exit 1 ;;
  set) : > written ;;
esac
`
		if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		r.BD = &beads.Client{Dir: r.Path, Bin: bin}
		if _, err := LoadBrief(t.Context(), r); err == nil || !strings.Contains(err.Error(), "invalid manifest") {
			t.Errorf("LoadBrief error = %v, want invalid manifest", err)
		}
		if _, err := os.Stat(filepath.Join(r.Path, "written")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("KVSet marker stat = %v, want no write", err)
		}
	})

	t.Run("unreadable charter then readable charter", func(t *testing.T) {
		t.Parallel()
		r, store := newRepo(t)
		path := charterPath(r.Path)
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}

		b, err := LoadBrief(context.Background(), r)
		if err == nil {
			t.Fatalf("LoadBrief() with directory at %s = %+v, nil; want error", path, b)
		}
		if !strings.Contains(err.Error(), path) {
			t.Errorf("LoadBrief() error = %q, want it to name %q", err.Error(), path)
		}
		pathErr, ok := errors.AsType[*os.PathError](err)
		if !ok || pathErr.Path != path || pathErr.Err == nil {
			t.Errorf("LoadBrief() error = %v, want wrapped *os.PathError for %q", err, path)
		}
		if _, stored := store.kv[BriefKey]; stored {
			t.Errorf("stored brief on unreadable charter: %q", store.kv[BriefKey])
		}
		if n := migrationEvents(t, r.Log); n != 0 {
			t.Errorf("brief.migrated events = %d, want 0", n)
		}

		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		writeFile(t, path, "\n  1. Prune dead code.  \n")

		b, err = LoadBrief(context.Background(), r)
		if err != nil {
			t.Fatalf("LoadBrief() after replacing directory: %v", err)
		}
		if b.Purpose != "1. Prune dead code." || len(b.Goals) != 0 {
			t.Errorf("LoadBrief() = %+v, want trimmed purpose and no goals", b)
		}
		raw, stored := store.kv[BriefKey]
		if !stored {
			t.Fatal("brief was not stored after migration")
		}
		var got contract.Brief
		if err := json.Unmarshal([]byte(raw), &got); err != nil {
			t.Fatalf("unmarshal stored brief: %v", err)
		}
		if got.Purpose != "1. Prune dead code." || len(got.Goals) != 0 {
			t.Errorf("stored brief = %+v, want trimmed purpose and no goals", got)
		}
		if n := migrationEvents(t, r.Log); n != 1 {
			t.Errorf("brief.migrated events = %d, want 1", n)
		}
	})

	t.Run("missing charter", func(t *testing.T) {
		t.Parallel()
		r, store := newRepo(t)

		b, err := LoadBrief(context.Background(), r)
		if err != nil || !b.Empty() {
			t.Fatalf("LoadBrief() with missing charter = %+v, %v; want empty brief and nil error", b, err)
		}
		if _, stored := store.kv[BriefKey]; stored {
			t.Errorf("missing charter stored brief: %q", store.kv[BriefKey])
		}
		if n := migrationEvents(t, r.Log); n != 0 {
			t.Errorf("brief.migrated events = %d, want 0", n)
		}
	})

	t.Run("cleared brief takes precedence over charter", func(t *testing.T) {
		t.Parallel()
		r, _ := newRepo(t)
		if _, err := SaveBrief(context.Background(), r, []byte(`{"purpose":"","goals":[]}`)); err != nil {
			t.Fatal(err)
		}
		path := charterPath(r.Path)
		writeFile(t, path, "1. Prune dead code.\n")

		b, err := LoadBrief(context.Background(), r)
		if err != nil || !b.Empty() {
			t.Fatalf("LoadBrief() with cleared brief and readable charter = %+v, %v; want empty brief", b, err)
		}
		if n := migrationEvents(t, r.Log); n != 0 {
			t.Errorf("brief.migrated events = %d, want 0", n)
		}

		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
		b, err = LoadBrief(context.Background(), r)
		if err != nil || !b.Empty() {
			t.Fatalf("LoadBrief() with cleared brief and unreadable charter = %+v, %v; want empty brief", b, err)
		}
	})
}

// The charter becomes the brief's purpose once; after that the brief is the
// product owner's, a cleared one stays cleared, and a change to it starts a
// refinement round with the backlog unchanged.
func TestE2EBrief(t *testing.T) {
	h := newHarness(t, 1, false)
	if b, err := LoadBrief(h.ctx, h.r); err != nil || !b.Empty() {
		t.Fatalf("no charter, no brief: %+v, %v", b, err)
	}
	writeFile(t, charterPath(h.repo), "1. Prune dead code.\n")
	b, err := LoadBrief(h.ctx, h.r)
	if err != nil || b.Purpose != "1. Prune dead code." {
		t.Fatalf("migrated: %+v, %v", b, err)
	}
	if n := len(h.beadEvents("", events.BriefMigrated)); n != 1 {
		t.Errorf("%d brief.migrated events, want 1", n)
	}

	if _, err := SaveBrief(h.ctx, h.r, []byte(`{"purpose":"","goals":[{"id":"Bad id","goal":"x","done":""}]}`)); err == nil ||
		!strings.Contains(err.Error(), "/goals/0/id") || !strings.Contains(err.Error(), "/goals/0/done") {
		t.Errorf("a bad brief: %v", err)
	}
	if b, _ := LoadBrief(h.ctx, h.r); b.Purpose != "1. Prune dead code." {
		t.Errorf("a rejected brief was written: %+v", b)
	}

	h.tick() // the round the migrated brief starts
	h.waitRefine()
	rounds := len(h.refineEvents(events.RefineStarted))
	h.tick()
	h.waitRefine()
	if n := len(h.refineEvents(events.RefineStarted)); n != rounds {
		t.Fatalf("%d rounds with nothing changed, want %d", n, rounds)
	}

	out, err := SaveBrief(h.ctx, h.r, []byte(`{"purpose":"A CLI.","goals":[{"id":"clear-errors","goal":"Errors name what failed.","done":"Every command's errors name the flag or file."}]}`))
	if err != nil || !strings.Contains(out, "Focus goal `clear-errors`") {
		t.Fatalf("save: %q, %v", out, err)
	}
	if n := len(h.beadEvents("", events.BriefUpdated)); n != 1 {
		t.Errorf("%d brief.updated events, want 1", n)
	}
	h.until("a round after the brief changed", 3, func() bool { return len(h.refineEvents(events.RefineStarted)) == rounds+1 })
	h.waitRefine()

	if _, err := SaveBrief(h.ctx, h.r, []byte(`{"purpose":"","goals":[]}`)); err != nil {
		t.Fatal(err)
	}
	if b, err := LoadBrief(h.ctx, h.r); err != nil || !b.Empty() {
		t.Errorf("cleared, the charter came back: %+v, %v", b, err)
	}
}

// Code writes the priority a rated bead's urgency and goal give it, and
// rewrites it when the lead reorders the brief's goals.
func TestE2ERelevel(t *testing.T) {
	h := newHarness(t, 1, false)
	if _, err := SaveBrief(h.ctx, h.r, []byte(`{"purpose":"","goals":[{"id":"export","goal":"g","done":"d"},{"id":"docs","goal":"g","done":"d"}]}`)); err != nil {
		t.Fatal(err)
	}
	id, err := h.bd.Create(h.ctx, "eric", "Export to CSV", "task", "4", "d", nil)
	if err != nil {
		t.Fatal(err)
	}
	unrated, err := h.bd.Create(h.ctx, "eric", "Unrated", "task", "1", "d", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.bd.Update(h.ctx, id, "eric", beads.Update{Add: []string{pipeline.UrgentNo, pipeline.GoalPrefix + "export"}}); err != nil {
		t.Fatal(err)
	}
	h.tick()
	if p := h.show(id).Priority; p != 2 {
		t.Errorf("the focus goal: P%d, want P2", p)
	}
	if p := h.show(unrated).Priority; p != 1 {
		t.Errorf("an unrated bead moved: P%d", p)
	}
	if _, err := SaveBrief(h.ctx, h.r, []byte(`{"purpose":"","goals":[{"id":"docs","goal":"g","done":"d"},{"id":"export","goal":"g","done":"d"}]}`)); err != nil {
		t.Fatal(err)
	}
	h.tick()
	if p := h.show(id).Priority; p != 3 {
		t.Errorf("another goal: P%d, want P3", p)
	}
	if evs := h.beadEvents(id, events.BeadLeveled); len(evs) != 2 || evs[1].Detail != "P2 → P3" {
		t.Errorf("leveled events: %+v", evs)
	}
}

// A Backlog bead's risk is covered by its goal's words as the brief has
// them now: once the lead rewords the goal so the quote is gone, or removes
// the goal, the next tick takes the mark off and the board asks for the
// Approve. A bead whose quote the goal still says keeps its cover.
func TestE2EUncover(t *testing.T) {
	h := newHarness(t, 1, false)
	save := func(goals string) {
		t.Helper()
		if _, err := SaveBrief(h.ctx, h.r, []byte(`{"purpose":"","goals":[`+goals+`]}`)); err != nil {
			t.Fatal(err)
		}
	}
	const (
		sound = `{"id":"sound-code","goal":"Restructure code that fights its model.","done":"d"}`
		deps  = `{"id":"fresh-deps","goal":"Upgrade a dependency when it is behind.","done":"d"}`
	)
	save(sound + "," + deps)
	covered := func(title, goal, risk, quote string) string {
		t.Helper()
		id, err := h.bd.Create(h.ctx, "eric", title, "task", "2", "d", nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := h.bd.Update(h.ctx, id, "eric", beads.Update{
			Add:   []string{pipeline.GoalPrefix + goal, beadtype.RiskLabel(risk), beadtype.CoveredLabel(risk)},
			State: pipeline.State{V: pipeline.StateVersion, Covered: []contract.Covered{{Risk: contract.RiskName(risk), Goal: goal, Quote: quote}}},
		}); err != nil {
			t.Fatal(err)
		}
		return id
	}
	reworded := covered("Split the tick", "sound-code", "design", "restructure code")
	removed := covered("Upgrade the SDK", "fresh-deps", "dependency", "upgrade a dependency")
	kept := covered("Split the board", "sound-code", "design", "fights its model")
	toApprove := func(id string) []string {
		t.Helper()
		v := pipeline.Board(h.show(id), pipeline.ColShaping, false, h.d.Now())
		if len(v.ToApprove) > 0 && len(v.Covered) > 0 {
			t.Errorf("%s: both to approve %v and covered %+v", id, v.ToApprove, v.Covered)
		}
		return v.ToApprove
	}

	h.tick()
	for _, id := range []string{reworded, removed, kept} {
		if n := len(toApprove(id)); n != 0 || len(h.beadEvents(id, events.BeadUncovered)) != 0 {
			t.Fatalf("%s lost its cover under the brief that gave it: %v", id, h.show(id).Labels)
		}
	}

	save(`{"id":"sound-code","goal":"Keep code that fights its model out.","done":"d"}`)
	h.tick()
	h.tick() // a second tick finds nothing more to remove
	for id, risk := range map[string]string{reworded: "design", removed: "dependency"} {
		b := h.show(id)
		if b.Has(beadtype.CoveredLabel(risk)) || !b.Has(beadtype.RiskLabel(risk)) || len(toApprove(id)) != 1 {
			t.Errorf("%s: labels %v, want %s named, not covered and to approve", id, b.Labels, risk)
		}
		if evs := h.beadEvents(id, events.BeadUncovered); len(evs) != 1 || evs[0].Detail != risk {
			t.Errorf("%s: uncovered events %+v, want one for %s", id, evs, risk)
		}
	}
	if b := h.show(kept); !b.Has(beadtype.CoveredLabel("design")) || len(toApprove(kept)) != 0 || len(h.beadEvents(kept, events.BeadUncovered)) != 0 {
		t.Errorf("%s lost a cover its goal still gives: %v", kept, b.Labels)
	}
}

// coveredReady files a shaped, ready bead whose design risk goal sound-code
// covers with quote, and returns its id.
func (h *harness) coveredReady(title, quote string) string {
	h.t.Helper()
	ids, err := h.apply(contract.Plan{Beads: []contract.PlannedBead{readyBead("a", title)}})
	if err != nil {
		h.t.Fatal(err)
	}
	id := ids[title]
	h.refine(id)
	s, _, err := pipeline.LoadState(h.show(id))
	if err != nil {
		h.t.Fatal(err)
	}
	s.V, s.Covered = pipeline.StateVersion, []contract.Covered{{Risk: "design", Goal: "sound-code", Quote: quote}}
	if err := h.bd.Update(h.ctx, id, "eric", beads.Update{State: s,
		Add: []string{pipeline.GoalPrefix + "sound-code", beadtype.RiskLabel("design"), beadtype.CoveredLabel("design")}}); err != nil {
		h.t.Fatal(err)
	}
	if b := h.show(id); !pipeline.Queueable(b) {
		h.t.Fatalf("not queueable with its risk covered: %v", b.Labels)
	}
	return id
}

type failFirstShow struct {
	beadStore
	failed atomic.Bool
}

func (s *failFirstShow) Show(ctx context.Context, id string) (*beads.Bead, error) {
	if !s.failed.Swap(true) {
		return nil, errors.New("database is locked")
	}
	return s.beadStore.Show(ctx, id)
}

// The tick's removal of a stale covered mark can fail, and a bead with a
// stage is never checked again: the door to the queue holds the cover
// against the brief itself. Here the tick's read of the bead fails once,
// the queue's read succeeds, and the bead stays in the Backlog, uncovered.
func TestE2EUncoverFailedBeforeQueue(t *testing.T) {
	h := newHarness(t, 1, false)
	if _, err := SaveBrief(h.ctx, h.r, []byte(`{"purpose":"","goals":[{"id":"sound-code","goal":"Keep the code sound.","done":"d"}]}`)); err != nil {
		t.Fatal(err)
	}
	id := h.coveredReady("Split the tick", "restructure code")
	h.setBD(&failFirstShow{beadStore: h.bd})
	h.tick()
	if !strings.Contains(h.out.String(), id+": uncover: database is locked") {
		t.Fatalf("the tick's removal did not fail:\n%s", h.out.String())
	}
	b := h.show(id)
	if b.Stage() != "" || len(h.beadEvents(id, events.BeadQueued)) != 0 {
		t.Fatalf("joined the queue on a cover the brief no longer gives: %v", b.Labels)
	}
	if b.Has(beadtype.CoveredLabel("design")) || !slices.Equal(beadtype.Unapproved(b.Labels), []string{"design"}) || len(h.beadEvents(id, events.BeadUncovered)) != 1 {
		t.Errorf("labels %v, want design uncovered and to approve, with one event", b.Labels)
	}
	h.tick()
	if b := h.show(id); b.Stage() != "" {
		t.Errorf("joined the queue on a later tick: %v", b.Labels)
	}
}

// The brief the tick read only chooses the beads to check: a bead whose
// spec quotes the words the lead saved since keeps its cover, judged
// against the stored brief, and joins the queue.
func TestE2EUncoverReadsTheStoredBrief(t *testing.T) {
	h := newHarness(t, 1, false)
	id := h.coveredReady("Split the tick", "restructure code")
	if _, err := SaveBrief(h.ctx, h.r, []byte(`{"purpose":"","goals":[{"id":"sound-code","goal":"Restructure code that fights its model.","done":"d"}]}`)); err != nil {
		t.Fatal(err)
	}
	notClosed, err := h.bd.List(h.ctx, "", "")
	if err != nil {
		t.Fatal(err)
	}
	old := contract.Brief{Goals: []contract.Goal{{ID: "sound-code", Goal: "Keep the code sound.", Done: "d"}}}
	h.d.uncover(h.ctx, h.r, notClosed, old)
	if b := h.show(id); !b.Has(beadtype.CoveredLabel("design")) || len(h.beadEvents(id, events.BeadUncovered)) != 0 {
		t.Fatalf("lost a cover the stored brief gives: %v", b.Labels)
	}
	h.until("the covered bead queued", 5, func() bool { return len(h.beadEvents(id, events.BeadQueued)) == 1 })
}

// A goal whose work has all closed for a week is asked about: Not yet asks
// again a week later, and Done removes it from the stored brief, the focus
// still first. A goal that never had a bead is not asked about.
func TestE2EIdleGoal(t *testing.T) {
	h := newHarness(t, 1, false)
	if _, err := SaveBrief(h.ctx, h.r, []byte(`{"purpose":"p","goals":[{"id":"export","goal":"Export to CSV.","done":"d"},{"id":"docs","goal":"g","done":"d"},{"id":"never","goal":"g","done":"d"}]}`)); err != nil {
		t.Fatal(err)
	}
	for _, goal := range []string{"export", "docs"} {
		id, err := h.bd.Create(h.ctx, "eric", "Work on "+goal, "task", "2", "d", nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := h.bd.Update(h.ctx, id, "eric", beads.Update{Add: []string{pipeline.UrgentNo, pipeline.GoalPrefix + goal}}); err != nil {
			t.Fatal(err)
		}
		if err := h.bd.Close(h.ctx, id, "eric", "done"); err != nil {
			t.Fatal(err)
		}
	}
	idle := func(now time.Time) []string {
		t.Helper()
		gs, err := IdleGoals(h.ctx, h.r, now)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, g := range gs {
			ids = append(ids, g.ID)
		}
		return ids
	}
	now := time.Now()
	if got := idle(now); len(got) != 0 {
		t.Errorf("idle the day its work closed: %v", got)
	}
	if _, err := GoalDone(h.ctx, h.r, "export", now); err == nil {
		t.Error("Done on a goal not asked about went through")
	}
	week := now.Add(pipeline.GoalIdleFor + time.Hour)
	if got := idle(week); !slices.Equal(got, []string{"export", "docs"}) {
		t.Fatalf("idle a week later: %v, want [export docs]", got)
	}
	if out := Status(h.ctx, h.global, h.d.Control, h.d.Repos, week); !strings.Contains(out, "factory goal done export") {
		t.Errorf("status does not ask about the goal:\n%s", out)
	}

	if _, err := GoalNotYet(h.ctx, h.r, "docs", week); err != nil {
		t.Fatal(err)
	}
	if got := idle(week.Add(pipeline.GoalIdleFor - time.Hour)); !slices.Equal(got, []string{"export"}) {
		t.Errorf("idle within a week of Not yet: %v, want [export]", got)
	}
	if got := idle(week.Add(pipeline.GoalIdleFor)); !slices.Equal(got, []string{"export", "docs"}) {
		t.Errorf("idle a week after Not yet: %v, want [export docs]", got)
	}

	if _, err := GoalDone(h.ctx, h.r, "export", week); err != nil {
		t.Fatal(err)
	}
	b, err := LoadBrief(h.ctx, h.r)
	if err != nil || !slices.Equal(b.GoalIDs(), []string{"docs", "never"}) || b.Purpose != "p" {
		t.Errorf("the stored brief after Done: %+v, %v; want goals [docs never]", b, err)
	}
	if got := idle(week); len(got) != 0 {
		t.Errorf("idle after Done and Not yet: %v", got)
	}
}

// Not parallel: it captures os.Stderr.
func TestBriefEventWrite(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	closedBead := beads.Bead{
		ID:       "demo-1",
		Status:   beads.StatusClosed,
		Labels:   []string{pipeline.GoalPrefix + "export"},
		ClosedAt: now.Add(-pipeline.GoalIdleFor - time.Hour),
	}
	mustMarshal := func(v any) string {
		t.Helper()
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	savedBrief := contract.Brief{
		Purpose: "A CLI.",
		Goals: []contract.Goal{
			{ID: "clear-errors", Goal: "Errors name what failed.", Done: "Every command names the file."},
		},
	}
	initialGoals := contract.Brief{
		Purpose: "A CLI.",
		Goals: []contract.Goal{
			{ID: "export", Goal: "Export CSV.", Done: "CSV works."},
			{ID: "docs", Goal: "Keep docs short.", Done: "Docs are short."},
		},
	}
	afterDone := contract.Brief{
		Purpose: "A CLI.",
		Goals:   []contract.Goal{initialGoals.Goals[1]},
	}

	cases := []struct {
		name       string
		setup      func(t *testing.T, r *Repo, store *briefKVStore)
		act        func(t *testing.T, r *Repo) (string, error)
		wantReply  string
		wantKV     map[string]string
		wantEvent  string
		wantDetail string
	}{
		{
			name: "migrate legacy charter",
			setup: func(t *testing.T, r *Repo, _ *briefKVStore) {
				writeFile(t, charterPath(r.Path), "  Keep errors clear.\n")
			},
			act: func(t *testing.T, r *Repo) (string, error) {
				b, err := LoadBrief(t.Context(), r)
				if err != nil {
					return "", err
				}
				return mustMarshal(b), nil
			},
			wantReply:  mustMarshal(contract.Brief{Purpose: "Keep errors clear.", Goals: []contract.Goal{}}),
			wantKV:     map[string]string{BriefKey: mustMarshal(contract.Brief{Purpose: "Keep errors clear.", Goals: []contract.Goal{}})},
			wantEvent:  events.BriefMigrated,
			wantDetail: filepath.Join(".factory", "charter.md"),
		},
		{
			name:  "save brief",
			setup: func(*testing.T, *Repo, *briefKVStore) {},
			act: func(t *testing.T, r *Repo) (string, error) {
				return SaveBrief(t.Context(), r, []byte(mustMarshal(savedBrief)))
			},
			wantReply:  "Stored. Refinement reads it from its next round:\n\n" + savedBrief.Render(),
			wantKV:     map[string]string{BriefKey: mustMarshal(savedBrief)},
			wantEvent:  events.BriefUpdated,
			wantDetail: mustMarshal(savedBrief),
		},
		{
			name: "goal done",
			setup: func(_ *testing.T, _ *Repo, store *briefKVStore) {
				store.kv = map[string]string{BriefKey: mustMarshal(initialGoals)}
				store.list = []beads.Bead{closedBead}
			},
			act: func(t *testing.T, r *Repo) (string, error) {
				return GoalDone(t.Context(), r, "export", now)
			},
			wantReply:  "Goal export is done: removed from the brief.",
			wantKV:     map[string]string{BriefKey: mustMarshal(afterDone)},
			wantEvent:  events.BriefUpdated,
			wantDetail: mustMarshal(afterDone),
		},
		{
			name: "goal not yet",
			setup: func(_ *testing.T, _ *Repo, store *briefKVStore) {
				store.kv = map[string]string{BriefKey: mustMarshal(initialGoals)}
				store.list = []beads.Bead{closedBead}
			},
			act: func(t *testing.T, r *Repo) (string, error) {
				return GoalNotYet(t.Context(), r, "export", now)
			},
			wantReply: "Goal export stays; you are asked again in a week.",
			wantKV: map[string]string{
				BriefKey:  mustMarshal(initialGoals),
				NotYetKey: mustMarshal(map[string]time.Time{"export": now}),
			},
			wantEvent:  events.GoalNotYet,
			wantDetail: "export",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			newRepo := func() (*Repo, *briefKVStore) {
				dir := filepath.Join(t.TempDir(), "demo")
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				store := &briefKVStore{}
				r := NewRepo(dir, nil)
				r.BD = store
				tc.setup(t, r, store)
				return r, store
			}

			// Writable log: no warning, expected event recorded.
			good, goodStore := newRepo()
			goodStderr := captureStderr(t)
			goodReply, err := tc.act(t, good)
			if err != nil {
				t.Fatalf("writable %s: %v", tc.name, err)
			}
			if goodReply != tc.wantReply {
				t.Errorf("writable reply = %q, want %q", goodReply, tc.wantReply)
			}
			if !maps.Equal(goodStore.kv, tc.wantKV) {
				t.Errorf("writable kv = %v, want %v", goodStore.kv, tc.wantKV)
			}
			if got := goodStderr(); got != "" {
				t.Errorf("writable stderr = %q, want empty", got)
			}
			evs, err := good.Log.Read()
			if err != nil || len(evs) != 1 {
				t.Fatalf("writable events = %+v, %v; want 1 event", evs, err)
			}
			if evs[0].Event != tc.wantEvent || evs[0].Detail != tc.wantDetail || evs[0].Bead != "" || evs[0].Title != "" || evs[0].Link != "" {
				t.Errorf("writable event = %+v, want event %q detail %q", evs[0], tc.wantEvent, tc.wantDetail)
			}

			// Unwritable log: same reply and stored state, one warning on stderr.
			bad, badStore := newRepo()
			warning := unwritableLog(t, bad)
			badStderr := captureStderr(t)
			badReply, err := tc.act(t, bad)
			if err != nil {
				t.Fatalf("unwritable %s: %v", tc.name, err)
			}
			if badReply != goodReply {
				t.Errorf("unwritable reply = %q, want %q", badReply, goodReply)
			}
			if !maps.Equal(badStore.kv, goodStore.kv) {
				t.Errorf("unwritable kv = %v, want %v", badStore.kv, goodStore.kv)
			}
			if got, want := badStderr(), warning(tc.wantEvent); got != want {
				t.Errorf("unwritable stderr = %q, want %q", got, want)
			}
		})
	}
}

// idleGoalsRepo is a repo whose stored brief has the idle goals export and
// docs, and the goal never, which had no work, at the time it returns.
func idleGoalsRepo(t *testing.T) (*Repo, *briefKVStore, contract.Brief, time.Time) {
	t.Helper()
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	brief := contract.Brief{
		Purpose: "A CLI.",
		Goals: []contract.Goal{
			{ID: "export", Goal: "Export CSV.", Done: "CSV works."},
			{ID: "docs", Goal: "Keep docs short.", Done: "Docs are short."},
			{ID: "never", Goal: "Stay small.", Done: "It is small."},
		},
	}
	out, err := json.Marshal(brief)
	if err != nil {
		t.Fatal(err)
	}
	store := &briefKVStore{kv: map[string]string{BriefKey: string(out)}}
	for i, goal := range []string{"export", "docs"} {
		store.list = append(store.list, beads.Bead{
			ID:       "demo-" + string(rune('1'+i)),
			Status:   beads.StatusClosed,
			Labels:   []string{pipeline.GoalPrefix + goal},
			ClosedAt: now.Add(-pipeline.GoalIdleFor - time.Hour),
		})
	}
	dir := filepath.Join(t.TempDir(), "demo")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	r := NewRepo(dir, nil)
	r.BD = store
	return r, store, brief, now
}

// meet returns a hook that holds each writer of key until two have arrived,
// or until the first has waited long enough to show the second is kept out.
func meet(key string) func(string) {
	var arrived atomic.Int32
	both := make(chan struct{})
	return func(k string) {
		if k != key {
			return
		}
		if arrived.Add(1) == 2 {
			close(both)
		}
		select {
		case <-both:
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// Two answers on two idle goals, given at once, both take effect: the second
// starts from what the first wrote.
func TestGoalAnswersConcurrent(t *testing.T) {
	t.Parallel()
	answerBoth := func(t *testing.T, r *Repo, now time.Time, answer func(context.Context, *Repo, string, time.Time) (string, error)) {
		t.Helper()
		var wg sync.WaitGroup
		for _, id := range []string{"export", "docs"} {
			wg.Go(func() {
				if _, err := answer(t.Context(), r, id, now); err != nil {
					t.Errorf("answer on %s: %v", id, err)
				}
			})
		}
		wg.Wait()
	}

	t.Run("done", func(t *testing.T) {
		t.Parallel()
		r, store, brief, now := idleGoalsRepo(t)
		store.beforeSet = meet(BriefKey)
		answerBoth(t, r, now, GoalDone)
		var got contract.Brief
		if err := json.Unmarshal([]byte(store.stored(BriefKey)), &got); err != nil {
			t.Fatal(err)
		}
		if got.Purpose != brief.Purpose || !slices.Equal(got.Goals, brief.Goals[2:]) {
			t.Errorf("stored brief = %+v, want purpose %q and only goal never", got, brief.Purpose)
		}
	})

	t.Run("not yet", func(t *testing.T) {
		t.Parallel()
		r, store, brief, now := idleGoalsRepo(t)
		store.beforeSet = meet(NotYetKey)
		answerBoth(t, r, now, GoalNotYet)
		var got map[string]time.Time
		if err := json.Unmarshal([]byte(store.stored(NotYetKey)), &got); err != nil {
			t.Fatal(err)
		}
		if want := map[string]time.Time{"export": now, "docs": now}; !maps.Equal(got, want) {
			t.Errorf("stored answers = %v, want %v", got, want)
		}
		want, _ := json.Marshal(brief)
		if got := store.stored(BriefKey); got != string(want) {
			t.Errorf("stored brief = %s, want it unchanged: %s", got, want)
		}
	})
}

// A planner save and a Done answer never overlap: whichever starts second
// waits and sees what the first left.
func TestSaveBriefSerializesWithGoalAnswer(t *testing.T) {
	t.Parallel()
	saved := contract.Brief{
		Purpose: "A CLI.",
		Goals:   []contract.Goal{{ID: "docs", Goal: "Keep docs short.", Done: "Docs are short."}},
	}
	savedJSON, err := json.Marshal(saved)
	if err != nil {
		t.Fatal(err)
	}
	// pause returns a hook that stops its first caller until release, and
	// entered, closed once that caller is stopped. The test's end releases
	// a caller still stopped.
	pause := func(t *testing.T) (hook func(), entered <-chan struct{}, release func()) {
		in, out := make(chan struct{}), make(chan struct{})
		var enter, leave sync.Once
		release = func() { leave.Do(func() { close(out) }) }
		t.Cleanup(release)
		return func() {
			enter.Do(func() {
				close(in)
				<-out
			})
		}, in, release
	}
	// paused waits for the first operation to stop in its hook, and fails
	// the test if it ends instead.
	paused := func(t *testing.T, entered <-chan struct{}, first <-chan error) {
		t.Helper()
		select {
		case <-entered:
		case err := <-first:
			t.Fatalf("the first operation ended (%v) before it reached the hook", err)
		}
	}
	start := func(f func() (string, error)) <-chan error {
		done := make(chan error, 1)
		go func() {
			_, err := f()
			done <- err
		}()
		return done
	}
	// waits fails the test unless the second operation is still waiting
	// for the first, which holds the brief lock.
	waits := func(t *testing.T, r *Repo, second <-chan error) {
		t.Helper()
		if !filelock.Held(filepath.Join(runsDir(r), "brief.lock")) {
			t.Error("the first operation does not hold the brief lock")
		}
		select {
		case err := <-second:
			t.Fatalf("the second operation ended (%v) while the first was in progress", err)
		case <-time.After(100 * time.Millisecond):
		}
	}

	t.Run("answer first", func(t *testing.T) {
		t.Parallel()
		r, store, brief, now := idleGoalsRepo(t)
		hook, entered, release := pause(t)
		store.beforeList = hook
		answer := start(func() (string, error) { return GoalDone(t.Context(), r, "export", now) })
		paused(t, entered, answer)
		save := start(func() (string, error) { return SaveBrief(t.Context(), r, savedJSON) })
		waits(t, r, save)
		release()
		if err := <-answer; err != nil {
			t.Errorf("GoalDone: %v", err)
		}
		if err := <-save; err != nil {
			t.Errorf("SaveBrief: %v", err)
		}
		if got := store.stored(BriefKey); got != string(savedJSON) {
			t.Errorf("stored brief = %s, want the saved one: %s", got, savedJSON)
		}
		afterDone, _ := json.Marshal(contract.Brief{Purpose: brief.Purpose, Goals: brief.Goals[1:]})
		evs, err := r.Log.Read()
		if err != nil || len(evs) != 2 || evs[0].Detail != string(afterDone) || evs[1].Detail != string(savedJSON) {
			t.Errorf("events = %+v, %v; want the answer's brief, then the saved one", evs, err)
		}
	})

	t.Run("save first", func(t *testing.T) {
		t.Parallel()
		r, store, _, now := idleGoalsRepo(t)
		hook, entered, release := pause(t)
		store.beforeSet = func(string) { hook() }
		save := start(func() (string, error) { return SaveBrief(t.Context(), r, savedJSON) })
		paused(t, entered, save)
		answer := start(func() (string, error) { return GoalDone(t.Context(), r, "export", now) })
		waits(t, r, answer)
		release()
		if err := <-save; err != nil {
			t.Errorf("SaveBrief: %v", err)
		}
		if err := <-answer; err == nil || !strings.Contains(err.Error(), "goal export is not waiting on you") {
			t.Errorf("GoalDone on a goal the save removed: %v, want it refused", err)
		}
		if got := store.stored(BriefKey); got != string(savedJSON) {
			t.Errorf("stored brief = %s, want the saved one: %s", got, savedJSON)
		}
	})
}

// A reader that found no brief and is about to store the legacy charter
// leaves a brief saved in the meantime as it is.
func TestLoadBriefMigrationKeepsSavedBrief(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "demo")
	store := &briefKVStore{}
	r := NewRepo(dir, nil)
	r.BD = store
	writeFile(t, charterPath(r.Path), "Legacy purpose")
	saved := contract.Brief{Purpose: "A CLI.", Goals: []contract.Goal{}}
	savedJSON, err := json.Marshal(saved)
	if err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	store.afterGet = func(key string) {
		if key != BriefKey {
			return
		}
		once.Do(func() {
			if _, err := SaveBrief(t.Context(), r, savedJSON); err != nil {
				t.Errorf("SaveBrief: %v", err)
			}
		})
	}
	got, err := LoadBrief(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	if got.Purpose != saved.Purpose {
		t.Errorf("LoadBrief() = %+v, want the saved brief", got)
	}
	if got := store.stored(BriefKey); got != string(savedJSON) {
		t.Errorf("stored brief = %s, want the saved one: %s", got, savedJSON)
	}
	if n := migrationEvents(t, r.Log); n != 0 {
		t.Errorf("%d migration events, want none", n)
	}
}
