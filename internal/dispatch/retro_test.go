package dispatch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/gitx"
	"github.com/ericschaal/factory/internal/pipeline"
)

// fakeTracker knows each repo's slug.
type fakeTracker struct {
	slugs map[string]string // by repo path
	reads int
}

func (f *fakeTracker) Slug(_ context.Context, dir string) (string, error) {
	f.reads++
	return f.slugs[dir], nil
}

// fakeBacklog keeps the retro's beads in memory, as bd would report them.
type fakeBacklog struct {
	mu       sync.Mutex
	fail     int // File fails while this is above 0, counting down
	beads    []beads.Bead
	comments map[string][]beads.Note
	specs    []beads.Spec
}

func (f *fakeBacklog) ListFull(_ context.Context, _, label string) ([]beads.Bead, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []beads.Bead
	for _, b := range f.beads {
		if b.Has(label) {
			out = append(out, b)
		}
	}
	return out, nil
}

func (f *fakeBacklog) Comments(_ context.Context, id string) ([]beads.Note, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.comments[id], nil
}

func (f *fakeBacklog) File(_ context.Context, actor string, s beads.Spec) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail > 0 {
		f.fail--
		return "", errors.New("bd: database locked")
	}
	id := fmt.Sprintf("factory-r%d", len(f.beads)+1)
	f.specs = append(f.specs, s)
	f.beads = append(f.beads, beads.Bead{ID: id, Title: s.Title, Description: s.Description, Status: beads.StatusOpen,
		Type: s.Type, Priority: s.Priority, Labels: s.FiledLabels(), CreatedBy: actor})
	return id, nil
}

func (f *fakeBacklog) Comment(_ context.Context, id, actor, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.comments == nil {
		f.comments = map[string][]beads.Note{}
	}
	f.comments[id] = append(f.comments[id], beads.Note{Author: actor, Text: text})
	return nil
}

// askBackend answers Ask with answer and records the prompts and the
// models asked.
type askBackend struct {
	fakeBackend
	answer  string
	prompts []string
	models  []string
}

func (a *askBackend) Ask(_ context.Context, q agent.Query) (string, error) {
	if q.JSONSchema != pipeline.RetroSchema {
		return "", errors.New("the retro asks without its schema")
	}
	a.prompts = append(a.prompts, q.Prompt)
	a.models = append(a.models, q.Model)
	return a.answer, nil
}

func retroRig(t *testing.T, answer string) (*Dispatcher, *fakeBacklog, *askBackend, *fakeClock) {
	t.Helper()
	now := time.Date(2026, 12, 4, 18, 0, 0, 0, time.UTC)
	var repos []*Repo
	tr := &fakeTracker{slugs: map[string]string{}}
	for _, name := range []string{"factory", "prysm"} {
		path := filepath.Join(t.TempDir(), name)
		if err := os.MkdirAll(filepath.Join(path, ".factory"), 0o755); err != nil {
			t.Fatal(err)
		}
		tr.slugs[path] = "o/" + name
		r := testRepo(&Repo{Name: name, Path: path, Log: events.Open(path, name)}, defaultRepo())
		if err := r.Log.Add(events.Event{Time: now.Add(-2 * time.Hour), Bead: name + "-1", Title: name + " secret title", Event: events.Escalated, Detail: "why it asked"}); err != nil {
			t.Fatal(err)
		}
		repos = append(repos, r)
	}
	be := &askBackend{answer: answer}
	d := New(&config.Global{Retro: true}, repos, map[string]agent.Backend{"claude": be}, nil, nil)
	d.Tracker = tr
	d.Control = config.ControlFile(filepath.Join(t.TempDir(), "state.json"))
	d.factorySlug = "o/factory"
	bl := &fakeBacklog{}
	d.retroBeads = bl
	clock := newFakeClock(now)
	d.SetNow(clock.Now)
	return d, bl, be, clock
}

// The retro picks from its own list, not plan's: it skips a model at a usage
// limit and rotates over the others from one retro to the next, across a
// restart of the dispatcher, as it reads its starts from the event log.
func TestRetroModels(t *testing.T) {
	d, _, be, clock := retroRig(t, `{"findings":[]}`)
	cfg := defaultRepo()
	cfg.Models.Plan = config.ModelList{"claude:plan-model"}
	cfg.Models.Retro = config.ModelList{"codex:limited", "claude:first", "claude:second"}
	d.Repos[0].SetConfig(cfg)
	if _, err := d.Control.Update(func(c *config.Control) {
		c.Limits = map[string]config.Limit{"codex": {Until: d.Now().Add(24 * time.Hour)}}
	}); err != nil {
		t.Fatal(err)
	}
	// With no findings the retro files no marker, so each run is due again.
	for range 3 {
		if _, err := d.runRetro(context.Background()); err != nil {
			t.Fatal(err)
		}
		clock.Add(time.Minute)
		d = restarted(d)
	}
	if want := []string{"first", "second", "first"}; !slices.Equal(be.models, want) {
		t.Errorf("retro asked %q, want %q", be.models, want)
	}
}

// A log the retro cannot append its start to does not stop it asking.
func TestRetroUnloggedStart(t *testing.T) {
	d, _, be, _ := retroRig(t, `{"findings":[]}`)
	if err := os.Chmod(events.Path(d.Repos[0].Path), 0o444); err != nil {
		t.Fatal(err)
	}
	if _, err := d.runRetro(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(be.models) != 1 {
		t.Errorf("retro asked %d times with its start unlogged, want 1", len(be.models))
	}
}

func TestRetroUnreadableControl(t *testing.T) {
	d, _, be, _ := retroRig(t, `{"findings":[]}`)
	if err := os.WriteFile(string(d.Control), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := d.runRetro(t.Context()); err == nil || !strings.Contains(err.Error(), "control state") {
		t.Fatalf("runRetro with unreadable control = %v, want a control state error", err)
	}
	if len(be.models) != 0 {
		t.Errorf("retro asked %q with unreadable control, want no model call", be.models)
	}

	// Update refuses to load the unreadable state, so remove it first.
	if err := os.Remove(string(d.Control)); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Control.Update(func(c *config.Control) { *c = config.Control{} }); err != nil {
		t.Fatal(err)
	}
	if _, err := d.runRetro(t.Context()); err != nil {
		t.Fatal(err)
	}
	_, want := agentrun.Split(config.DefaultModels().Retro.First())
	if !slices.Equal(be.models, []string{want}) {
		t.Errorf("retro asked %q, want %q", be.models, want)
	}
}

// restarted is a new dispatcher on d's repos, config and fakes, with their
// event logs read again from disk and nothing kept in memory.
func restarted(d *Dispatcher) *Dispatcher {
	var repos []*Repo
	for _, r := range d.Repos {
		repos = append(repos, testRepo(&Repo{Name: r.Name, Path: r.Path, Log: events.Open(r.Path, r.Name)}, r.Config()))
	}
	n := New(d.Global(), repos, d.Backends, nil, nil)
	n.Tracker, n.Control, n.factorySlug, n.retroBeads = d.Tracker, d.Control, d.factorySlug, d.retroBeads
	n.SetNow(d.Now)
	return n
}

func TestRetro(t *testing.T) {
	answer := `{"findings":[{"key":"asks-too-much","title":"Agents ask @ericschaal too much","problem":"p","check":"k","items":["factory-1"]}]}`
	d, bl, be, clock := retroRig(t, answer)
	ctx := context.Background()

	next, err := d.runRetro(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(bl.specs) != 1 || !next.Equal(clock.Now().Add(24*time.Hour)) {
		t.Fatalf("specs %+v, next %v", bl.specs, next)
	}
	s := bl.specs[0]
	if strings.Contains(s.Title, "@ericschaal") || s.Type != "task" || s.Priority != 3 || s.Status != "" ||
		len(s.Deps) != 0 || s.Design != "" || s.Acceptance != "" {
		t.Errorf("spec %+v", s)
	}
	for _, want := range []string{"## Problem\np\n", "## Evidence\n- factory-1 [factory] \"factory secret title\" escalated×1", "## Check\nk",
		"Factory commits: unknown", "Items: factory-1", "<!-- factory-retro key=asks-too-much at="} {
		if !strings.Contains(s.Description, want) {
			t.Errorf("description lacks %q:\n%s", want, s.Description)
		}
	}
	if strings.Contains(s.Description, "## Cause") || strings.Contains(s.Description, "## Steps") {
		t.Errorf("description has a cause or steps:\n%s", s.Description)
	}
	if b := bl.beads[0]; b.CreatedBy != pipeline.ActorRetro || !b.Has(beadtype.SourceLabel(beadtype.Retro)) {
		t.Errorf("filed by %q with labels %v", b.CreatedBy, b.Labels)
	}
	p := be.prompts[0]
	if !strings.Contains(p, "factory secret title") || strings.Contains(p, "prysm") || !strings.Contains(p, "[private-") {
		t.Errorf("the prompt shows the factory's beads and hides the other repos':\n%s", p)
	}

	// Within the day the marker on the bead says it ran: no model call.
	clock.Add(time.Hour)
	if next, err = d.runRetro(ctx); err != nil || !next.Equal(clock.Now().Add(23*time.Hour)) || len(be.prompts) != 1 {
		t.Errorf("a second run within the day: next %v, err %v, prompts %d", next, err, len(be.prompts))
	}

	// A day later, new friction on the same pattern is a comment, not a
	// second bead; friction already reported is no reason to ask.
	clock.Add(24 * time.Hour)
	if _, err = d.runRetro(ctx); err != nil || len(be.prompts) != 1 {
		t.Errorf("no new friction still asked the model: err %v, prompts %d", err, len(be.prompts))
	}
	if err := d.Repos[0].Log.Add(events.Event{Time: clock.Now().Add(-time.Hour), Bead: "factory-2", Event: events.Escalated}); err != nil {
		t.Fatal(err)
	}
	be.answer = `{"findings":[{"key":"asks-too-much","title":"again","problem":"Once more.","items":["factory-2"]}]}`
	if _, err = d.runRetro(ctx); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(be.prompts[1], "- factory-r1 open key=asks-too-much") {
		t.Errorf("the prompt does not show the open retro bead:\n%s", be.prompts[1])
	}
	cs := bl.comments["factory-r1"]
	if len(bl.specs) != 1 || len(cs) != 1 || cs[0].Author != pipeline.ActorRetro {
		t.Fatalf("a known pattern was filed again: specs %+v, comments %+v", bl.specs, cs)
	}
	if c := cs[0].Text; strings.Contains(c, "Once more") || !strings.Contains(c, "- factory-2 [factory]") || strings.Contains(c, "- factory-1") {
		t.Errorf("the comment is not the new evidence alone:\n%s", c)
	}

	// Once the bead is closed, friction from before the close is settled.
	bl.beads[0].Status, bl.beads[0].ClosedAt = beads.StatusClosed, clock.Now()
	clock.Add(24 * time.Hour)
	if err := d.Repos[0].Log.Add(events.Event{Time: clock.Now().Add(-time.Hour), Bead: "factory-3", Event: events.Escalated}); err != nil {
		t.Fatal(err)
	}
	be.answer = `{"findings":[{"key":"asks-too-much","title":"again","problem":"p","check":"k","items":["factory-3"]}]}`
	if _, err = d.runRetro(ctx); err != nil {
		t.Fatal(err)
	}
	if len(bl.specs) != 2 || !slices.Equal(bl.specs[1].Deps, []string{"related:factory-r1"}) {
		t.Errorf("friction after the close is not a new bead related to the old: %+v", bl.specs)
	}
}

func TestRetroChecksDeployedBuildsOnQuietDays(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	d, bl, be, clock := retroRig(t, "")
	target := d.Repos[0]
	run(t, target.Path, "git", "init", "-q")
	commit := func(name string) string {
		t.Helper()
		run(t, target.Path, "git", "commit", "-qm", name, "--allow-empty")
		return run(t, target.Path, "git", "rev-parse", "HEAD")
	}
	old, fix, build := commit("old"), commit("fix"), commit("build")
	merged := clock.Now()
	bl.beads = []beads.Bead{{
		ID: "fix", Status: beads.StatusClosed, ClosedAt: merged, Labels: []string{pipeline.RetroLabel},
		Description: "Items: factory-1\n<!-- factory-measure escalated -->\n<!-- factory-retro key=asks at=" + merged.Format(time.RFC3339) + " -->",
	}}
	add := func(e events.Event) {
		t.Helper()
		if err := target.Log.Add(e); err != nil {
			t.Fatal(err)
		}
	}
	add(events.Event{Bead: "fix", Time: merged, Event: events.PRMerged, Detail: fix})
	add(events.Event{Bead: "fix", Time: clock.Add(time.Hour), Event: events.ImprovementDeployed, Detail: fix, Version: build[:12]})
	for i := range 10 {
		add(events.Event{Bead: "work", Time: merged.Add(-time.Hour), Run: fmt.Sprint("before-", i), Event: events.RunEnded, Version: old})
		for _, v := range []string{old, build} {
			add(events.Event{Bead: "work", Time: merged.Add(2 * time.Hour), Run: fmt.Sprint(v, i), Event: events.RunEnded, Version: v[:12]})
		}
	}
	for range 2 {
		clock.Add(pipeline.RetroWindow)
		d = restarted(d)
		d.Repos[0].Git = &gitx.Repo{Dir: target.Path}
		if _, err := d.runRetro(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	evs, err := target.Log.Read()
	if err != nil {
		t.Fatal(err)
	}
	checks := slices.DeleteFunc(evs, func(e events.Event) bool { return e.Event != events.ImprovementChecked })
	if len(be.prompts) != 0 || len(checks) != 1 || !strings.Contains(checks[0].Detail, "after deployment 0.0 per 100 runs (10 runs)") {
		t.Fatalf("checks %+v, prompts %d", checks, len(be.prompts))
	}
}

func TestRetroOff(t *testing.T) {
	d, _, _, _ := retroRig(t, "")
	d.Global().Retro = false
	d.maybeRetro(context.Background())
	waitForHelpers(t, d)
	if d.Tracker.(*fakeTracker).reads != 0 {
		t.Error("the retro ran while off")
	}
}

// With the factory's repo not registered, the retro files nothing and waits.
func TestRetroNoTarget(t *testing.T) {
	d, bl, be, clock := retroRig(t, `{"findings":[]}`)
	d.factorySlug = "o/elsewhere"
	d.maybeRetro(context.Background())
	waitForHelpers(t, d)
	if want := clock.Now().Add(time.Hour); len(be.prompts) != 0 || len(bl.specs) != 0 || !d.retro.next.Equal(want) {
		t.Errorf("prompts %d, specs %d, next %v, want %v", len(be.prompts), len(bl.specs), d.retro.next, want)
	}
}

// A failed retro tries again in an hour, not on the next tick.
func TestRetroRetry(t *testing.T) {
	d, _, _, clock := retroRig(t, "not json")
	d.maybeRetro(context.Background())
	waitForHelpers(t, d)
	if want := clock.Now().Add(time.Hour); !d.retro.next.Equal(want) {
		t.Errorf("next = %v, want %v", d.retro.next, want)
	}
}

// A filing that fails halfway files the rest on the retry, without asking
// the model again.
func TestRetroFilingRetry(t *testing.T) {
	answer := `{"findings":[{"key":"aaa","title":"A","problem":"p","check":"k","items":["factory-1"]},{"key":"bbb","title":"B","problem":"p","check":"k","items":["factory-1"]}]}`
	d, bl, be, _ := retroRig(t, answer)
	bl.fail = 1
	ctx := context.Background()
	d.maybeRetro(ctx)
	waitForHelpers(t, d)
	if want := d.Now().Add(5 * time.Minute); len(bl.specs) != 0 || len(d.retro.pending) != 2 || !d.retro.next.Equal(want) {
		t.Fatalf("specs %d, pending %d, next %v, want %v", len(bl.specs), len(d.retro.pending), d.retro.next, want)
	}
	if _, err := d.runRetro(ctx); err != nil || len(bl.specs) != 2 || len(be.prompts) != 1 || d.retro.pending != nil {
		t.Errorf("retry: err %v, specs %d, prompts %d, pending %d", err, len(bl.specs), len(be.prompts), len(d.retro.pending))
	}
}

func TestRetroSourceLookup(t *testing.T) {
	source := beadtype.SourceLabel(beadtype.Retro)
	bl := &fakeBacklog{beads: []beads.Bead{
		{ID: "old", Labels: []string{pipeline.RetroLabel}},
		{ID: "new", Labels: []string{source}},
		{ID: "both", Labels: []string{source, pipeline.RetroLabel}},
		{ID: "planned", Labels: []string{beadtype.SourceLabel(beadtype.Planned), pipeline.RetroLabel}},
	}}
	list, err := listSource(t.Context(), bl, beadtype.Retro, pipeline.RetroLabel)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, b := range list {
		ids = append(ids, b.ID)
	}
	slices.Sort(ids)
	if !slices.Equal(ids, []string{"both", "new", "old"}) {
		t.Errorf("retro beads %v", ids)
	}
}
