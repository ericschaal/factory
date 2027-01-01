package dispatch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/github"
	"github.com/ericschaal/factory/internal/notify"
	"github.com/ericschaal/factory/internal/pipeline"
)

type digestAskBackend struct {
	fakeBackend
	answer  string
	err     error
	models  []string
	effort  string
	prompts []string
}

func (a *digestAskBackend) Ask(_ context.Context, q agent.Query) (string, error) {
	a.models = append(a.models, q.Model)
	a.effort = q.Effort
	a.prompts = append(a.prompts, q.Prompt)
	q.Meter.Record(q.Model, agentrun.Usage{Input: 200, Output: 40, CostUSD: .05})
	return a.answer, a.err
}

func TestFailedHelperUsage(t *testing.T) {
	dir := t.TempDir()
	r := &Repo{Name: "demo", Path: dir, Log: events.Open(dir, "demo")}
	be := &digestAskBackend{answer: "private answer", err: errors.New("private error")}
	d := New(&config.Global{}, []*Repo{r}, map[string]agent.Backend{"claude": be}, nil, nil)
	_, err := d.ask(t.Context(), r, "claude:m", events.DigestStarted, events.DigestEnded, agent.Query{Prompt: "private prompt"})
	if err == nil {
		t.Fatal("expected helper failure")
	}
	evs, err := r.Log.Read()
	if err != nil {
		t.Fatal(err)
	}
	runs := pipeline.UsageRuns(evs)
	if len(runs) != 1 || runs[0].Stage != "digest" || runs[0].Total.USD != .05 || runs[0].Outcome != "failed" {
		t.Fatal(runs)
	}
	raw, err := os.ReadFile(events.Path(dir))
	if err != nil || bytes.Contains(raw, []byte("private")) {
		t.Fatalf("journal contains private text or could not be read: %v", err)
	}
}

func TestWriteDigestBeadsError(t *testing.T) {
	now := time.Date(2026, 12, 4, 18, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	repoDir := filepath.Join(dir, "demo")
	if err := os.MkdirAll(filepath.Join(repoDir, ".factory"), 0o755); err != nil {
		t.Fatal(err)
	}
	stub := filepath.Join(dir, "bd-fail")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\necho 'bd: db locked' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	log := events.Open(repoDir, "demo")
	for _, ev := range []events.Event{
		{Time: now.Add(-2 * time.Hour), Bead: "d-1", Title: "Fix bug", Event: events.RunStarted, Run: "r1", Detail: "implement-bead new"},
		{Time: now.Add(-time.Hour), Bead: "d-1", Title: "Fix bug", Event: events.BeadClosed},
		{Time: now.Add(-30 * time.Minute), Bead: "d-2", Title: "Hard task", Event: events.HandedUp},
	} {
		if err := log.Add(ev); err != nil {
			t.Fatal(err)
		}
	}

	r := testRepo(&Repo{
		Name: "demo",
		Path: repoDir,
		BD:   &beads.Client{Dir: repoDir, Bin: stub},
		Log:  log,
	}, defaultRepo())
	var out bytes.Buffer
	be := &digestAskBackend{answer: "## Shipped\nMerged PR #7.\n\n## In flight\nNone."}
	d := New(&config.Global{}, []*Repo{r}, map[string]agent.Backend{"claude": be}, nil, &out)
	d.Control = config.ControlFile(filepath.Join(t.TempDir(), "state.json"))
	d.SetNow(func() time.Time { return now })

	dg := d.writeDigest(context.Background(), r, now.Local())
	if dg == nil {
		t.Fatalf("writeDigest returned nil; log:\n%s", out.String())
	}
	if !strings.Contains(dg.BeadsErr, "bd: db locked") {
		t.Errorf("BeadsErr = %q, want bd: db locked", dg.BeadsErr)
	}
	if dg.Closed != 1 || dg.Runs != 1 || dg.HandUps != 1 {
		t.Errorf("counts = closed:%d runs:%d handups:%d, want 1 1 1", dg.Closed, dg.Runs, dg.HandUps)
	}
	if !strings.Contains(out.String(), "demo digest:") || !strings.Contains(out.String(), "bd: db locked") {
		t.Errorf("log lacks digest beads error:\n%s", out.String())
	}

	raw, err := os.ReadFile(DigestPath(r, now.Local()))
	if err != nil {
		t.Fatalf("digest file not written: %v", err)
	}
	body := string(raw)
	for _, want := range []string{
		"## Shipped\nMerged PR #7.",
		"## Waiting on you\nCould not read the beads: bd: db locked",
		"## Stuck\nCould not read the beads: bd: db locked",
		"## In flight\nNone.",
		"- Beads closed: 1",
		"- Runs: 1",
		"- Hand-ups to the advanced models: 1 (open beads on them: unknown)",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("digest file lacks %q:\n%s", want, body)
		}
	}
	notice := digestNotice([]pipeline.RepoDigest{{Repo: r.Name, Digest: *dg}}, now).Message().Text
	if !strings.Contains(notice, "demo: 1 closed, $0.05 in tokens, could not read beads") || strings.Contains(notice, "Retro") {
		t.Errorf("digest notice:\n%s", notice)
	}
}

type digestPRGitHub struct {
	GitHub
	prs     map[string]*github.PR
	errs    map[string]error
	prCalls []string
	findPRs []string
}

func (g *digestPRGitHub) PR(_ context.Context, ref string) (*github.PR, error) {
	g.prCalls = append(g.prCalls, ref)
	if err := g.errs[ref]; err != nil {
		return nil, err
	}
	return g.prs[ref], nil
}

func (g *digestPRGitHub) FindPR(_ context.Context, branch string) (*github.PR, error) {
	g.findPRs = append(g.findPRs, branch)
	if err := g.errs[branch]; err != nil {
		return nil, err
	}
	return g.prs[branch], nil
}

// The digest asks the first helper model not at a usage limit, and is
// skipped when every one is.
func TestWriteDigestHelperModels(t *testing.T) {
	now := time.Date(2026, 12, 4, 18, 0, 0, 0, time.UTC)
	repoDir := filepath.Join(t.TempDir(), "demo")
	if err := os.MkdirAll(filepath.Join(repoDir, ".factory"), 0o755); err != nil {
		t.Fatal(err)
	}
	stub := filepath.Join(t.TempDir(), "bd-empty")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\necho '[]'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := defaultRepo()
	cfg.Models.Helper = config.ModelList{"claude:claude-opus-5-5@low", "claude:claude-haiku-5-5"}
	opus := config.Limit{Model: "claude:claude-opus-5-5", Until: now.Add(time.Hour)}
	for _, c := range []struct {
		name   string
		limits map[string]config.Limit
		want   []string
		effort string
	}{
		{"the first free", nil, []string{"claude-opus-5-5"}, "low"},
		{"past one at a limit", map[string]config.Limit{"claude:opus": opus}, []string{"claude-haiku-5-5"}, ""},
		{"every one at a limit", map[string]config.Limit{"claude": {Until: now.Add(time.Hour)}}, nil, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := testRepo(&Repo{Name: "demo", Path: repoDir, BD: &beads.Client{Dir: repoDir, Bin: stub}, Log: events.Open(repoDir, "demo")}, cfg)
			be := &digestAskBackend{answer: "## Shipped\nNothing."}
			var out bytes.Buffer
			d := New(&config.Global{}, []*Repo{r}, map[string]agent.Backend{"claude": be}, nil, &out)
			d.Control = config.ControlFile(filepath.Join(t.TempDir(), "state.json"))
			d.SetNow(func() time.Time { return now })
			if _, err := d.Control.Update(func(ctrl *config.Control) { ctrl.Limits = c.limits }); err != nil {
				t.Fatal(err)
			}
			dg := d.writeDigest(context.Background(), r, now.Local())
			if be.effort != c.effort {
				t.Errorf("helper effort %q, want %q", be.effort, c.effort)
			}
			if !slices.Equal(be.models, c.want) || (dg == nil) != (c.want == nil) {
				t.Errorf("asked %q, digest written: %t; want %q\n%s", be.models, dg != nil, c.want, out.String())
			}
		})
	}
}

func TestDigestBeadsFetchesPROnlyWhenStuck(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	withState := func(b beadtype.Bead, ago time.Duration, prURL string) beadtype.Bead {
		t.Helper()
		raw, err := json.Marshal(pipeline.State{
			V:       pipeline.StateVersion,
			PR:      prURL,
			Updated: now.Add(-ago),
		})
		if err != nil {
			t.Fatal(err)
		}
		b.Metadata = map[string]json.RawMessage{beadtype.MetaKey: raw}
		return b
	}

	listed := []beadtype.Bead{
		withState(beadtype.Bead{ID: "ci-stuck", Title: "stuck", Status: "open", Labels: []string{beadtype.StageCI}}, 30*time.Hour, "https://github.com/o/r/pull/10"),
		withState(beadtype.Bead{ID: "ci-stuck-no-url", Title: "stuck no url", Status: "open", Labels: []string{beadtype.StageCI}}, 30*time.Hour, ""),
		withState(beadtype.Bead{ID: "ci-stuck-err", Title: "stuck err", Status: "open", Labels: []string{beadtype.StageCI}}, 30*time.Hour, "https://github.com/o/r/pull/11"),
		withState(beadtype.Bead{ID: "ci-fresh", Title: "fresh", Status: "open", Labels: []string{beadtype.StageCI}}, 2*time.Hour, "https://github.com/o/r/pull/12"),
		{ID: "ci-no-record", Title: "no record", Status: "open", Labels: []string{beadtype.StageCI}, CreatedAt: now.Add(-100 * time.Hour)},
		{ID: "ci-no-record-fresh", Title: "no record fresh", Status: "open", Labels: []string{beadtype.StageCI}, CreatedAt: now.Add(-2 * time.Hour)},
		withState(beadtype.Bead{ID: "ci-needs-human", Title: "needs human", Status: "open", Labels: []string{beadtype.StageCI, beadtype.NeedsHuman}}, 30*time.Hour, "https://github.com/o/r/pull/13"),
		withState(beadtype.Bead{ID: "ci-blocked", Title: "blocked", Status: "blocked", Labels: []string{beadtype.StageCI}}, 30*time.Hour, "https://github.com/o/r/pull/14"),
		withState(beadtype.Bead{ID: "rev-stuck", Title: "review stuck", Status: "open", Labels: []string{beadtype.StageReview}}, 30*time.Hour, "https://github.com/o/r/pull/15"),
	}

	dir := t.TempDir()
	listFile := filepath.Join(dir, "list.json")
	rawList, err := json.Marshal(listed)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(listFile, rawList, 0o644); err != nil {
		t.Fatal(err)
	}
	stub := filepath.Join(dir, "bd-list")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\ncat '"+listFile+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	gh := &digestPRGitHub{
		prs: map[string]*github.PR{
			"https://github.com/o/r/pull/10": {Number: 10, URL: "https://github.com/o/r/pull/10"},
			"bead/ci-stuck-no-url":           {Number: 16, URL: "https://github.com/o/r/pull/16"},
			"bead/ci-no-record":              {Number: 17, URL: "https://github.com/o/r/pull/17"},
		},
		errs: map[string]error{
			"https://github.com/o/r/pull/11": errors.New("gh: boom"),
		},
	}
	r := testRepo(&Repo{
		Name: "demo",
		Path: dir,
		BD:   &beads.Client{Dir: dir, Bin: stub},
		GH:   gh,
		Log:  events.Open(dir, "demo"),
	}, defaultRepo())
	var out bytes.Buffer
	d := New(&config.Global{}, []*Repo{r}, nil, nil, &out)
	d.SetNow(func() time.Time { return now })

	got, err := d.digestBeads(context.Background(), r, now)
	if err != nil {
		t.Fatalf("digestBeads: %v", err)
	}

	wantPRCalls := []string{"https://github.com/o/r/pull/10", "https://github.com/o/r/pull/11"}
	if !slices.Equal(gh.prCalls, wantPRCalls) {
		t.Errorf("GH.PR calls = %v, want %v", gh.prCalls, wantPRCalls)
	}
	wantFindCalls := []string{"bead/ci-stuck-no-url", "bead/ci-no-record"}
	if !slices.Equal(gh.findPRs, wantFindCalls) {
		t.Errorf("GH.FindPR calls = %v, want %v", gh.findPRs, wantFindCalls)
	}

	byID := map[string]pipeline.DigestBead{}
	for _, db := range got {
		byID[db.Bead.ID] = db
	}
	for _, tc := range []struct {
		id      string
		wantPR  int
		wantErr string
	}{
		{"ci-stuck", 10, ""},
		{"ci-stuck-no-url", 16, ""},
		{"ci-stuck-err", 0, "gh: boom"},
		{"ci-fresh", 0, ""},
		{"ci-no-record", 17, ""},
		{"ci-no-record-fresh", 0, ""},
		{"ci-needs-human", 0, ""},
		{"ci-blocked", 0, ""},
		{"rev-stuck", 0, ""},
	} {
		t.Run(tc.id, func(t *testing.T) {
			db, ok := byID[tc.id]
			if !ok {
				t.Fatalf("missing bead %s", tc.id)
			}
			gotPR := 0
			if db.PR != nil {
				gotPR = db.PR.Number
			}
			if gotPR != tc.wantPR {
				t.Errorf("PR number = %d, want %d", gotPR, tc.wantPR)
			}
			if db.PRErr != tc.wantErr {
				t.Errorf("PRErr = %q, want %q", db.PRErr, tc.wantErr)
			}
		})
	}
}

func TestDigestRetryAfterPartialWrite(t *testing.T) {
	// Keep the file size limit away from the package's test-access log.
	const child = "FACTORY_TEST_DIGEST_PARTIAL_WRITE"
	if os.Getenv(child) != "1" {
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^"+t.Name()+"$")
		cmd.Env = append(os.Environ(), child+"=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("partial write child: %v\n%s", err, out)
		}
		return
	}

	dir := t.TempDir()
	stub := filepath.Join(dir, "bd-empty")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\necho '[]'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	r := testRepo(&Repo{
		Name: "demo", Path: dir, Log: events.Open(dir, "demo"),
		BD: &beads.Client{Dir: dir, Bin: stub},
	}, defaultRepo())
	be := &digestAskBackend{answer: strings.Repeat("x", 16384)}
	n := &fakeNotifier{}
	var out bytes.Buffer
	d := New(&config.Global{DigestAt: "18:00"}, []*Repo{r}, map[string]agent.Backend{"claude": be}, n, &out)
	d.Control = config.ControlFile(filepath.Join(dir, "state.json"))
	start := time.Date(2026, 12, 4, 18, 0, 0, 0, time.Local)
	path := filepath.Join(dir, ".factory", "digests", "2026-12-04.md")
	tick := func(after time.Duration) {
		d.SetNow(func() time.Time { return start.Add(after) })
		synctest.Test(t, func(t *testing.T) {
			d.maybeDigest(t.Context())
			synctest.Wait()
		})
	}

	// Limit only the first tick so the journal fits but the digest write fails partway.
	func() {
		var original syscall.Rlimit
		if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &original); err != nil {
			t.Fatal(err)
		}
		limit := original
		limit.Cur = 8192
		if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &limit); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &original); err != nil {
				t.Fatal(err)
			}
		}()
		tick(0)
	}()
	files, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(files) != 0 || len(n.messages()) != 0 || !strings.Contains(out.String(), "demo digest:") {
		t.Fatalf("failed publication left %v, err %v, notices %v, log %s", files, err, n.messages(), &out)
	}
	be.answer = "## Shipped\nMerged PR #7.\n\n## In flight\nNone."
	tick(time.Hour - time.Second)
	if len(be.models) != 1 {
		t.Fatalf("helper calls before retry due: %v", be.models)
	}
	tick(time.Hour)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("retry: %v, log %s", err, &out)
	}
	evs, err := r.Log.Read()
	if err != nil {
		t.Fatal(err)
	}
	dg := pipeline.BuildDigest(nil, evs, start, d.Now())
	want := "# demo digest, Fri Dec 4 2026\n\n" + dg.Markdown(be.answer, d.Now()) + "\n"
	if string(raw) != want {
		t.Fatalf("digest = %q, want %q", raw, want)
	}
	mode := func(name string) os.FileMode {
		t.Helper()
		info, err := os.Stat(name)
		if err != nil {
			t.Fatal(err)
		}
		return info.Mode().Perm()
	}
	reference := filepath.Join(dir, "reference.md")
	if err := os.WriteFile(reference, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if got, want := mode(path), mode(reference); got != want {
		t.Errorf("digest mode = %o, want %o", got, want)
	}
	if len(n.messages()) != 1 || !strings.Contains(n.texts(), "demo: 0 closed") {
		t.Fatalf("retry notices: %v", n.messages())
	}
	tick(2 * time.Hour)
	if len(be.models) != 2 || len(n.messages()) != 1 {
		t.Fatalf("after publication: helper calls %v, notices %v", be.models, n.messages())
	}
}

type emptyDigestStore struct{ beadStore }

func (emptyDigestStore) List(context.Context, string, string) ([]beads.Bead, error) { return nil, nil }

type listDigestStore struct {
	beadStore
	beads []beads.Bead
}

func (s listDigestStore) List(context.Context, string, string) ([]beads.Bead, error) {
	return slices.Clone(s.beads), nil
}

func TestDigestBeadsUnreadableState(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	validState, err := json.Marshal(pipeline.State{
		V:       pipeline.StateVersion,
		PR:      "https://github.com/o/r/pull/42",
		Updated: now.Add(-30 * time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	badMeta := map[string]json.RawMessage{beadtype.MetaKey: json.RawMessage(`{"v":99}`)}
	malformedMeta := map[string]json.RawMessage{beadtype.MetaKey: json.RawMessage(`"garbled"`)}

	listed := []beads.Bead{
		{
			ID:        "nh-bad",
			Title:     "Choose rollout",
			Status:    beads.StatusBlocked,
			Labels:    []string{beadtype.StageReview, beadtype.NeedsHuman, beadtype.TierAdvanced},
			CreatedAt: now.Add(-40 * time.Hour),
			Metadata:  badMeta,
		},
		{
			ID:        "ci-bad",
			Title:     "Stuck CI unreadable",
			Status:    beads.StatusOpen,
			Labels:    []string{beadtype.StageCI, beadtype.TierAdvanced},
			CreatedAt: now.Add(-30 * time.Hour),
			Metadata:  malformedMeta,
		},
		{
			ID:        "ci-good",
			Title:     "Stuck CI readable",
			Status:    beads.StatusOpen,
			Labels:    []string{beadtype.StageCI},
			CreatedAt: now.Add(-50 * time.Hour),
			Metadata:  map[string]json.RawMessage{beadtype.MetaKey: validState},
		},
		{
			ID:        "closed-bad",
			Title:     "Closed unreadable",
			Status:    beads.StatusClosed,
			Labels:    []string{beadtype.StageCI},
			CreatedAt: now.Add(-50 * time.Hour),
			Metadata:  badMeta,
		},
	}

	gh := &digestPRGitHub{
		prs: map[string]*github.PR{
			"https://github.com/o/r/pull/42": {Number: 42, URL: "https://github.com/o/r/pull/42"},
		},
	}
	dir := t.TempDir()
	r := testRepo(&Repo{
		Name: "demo",
		Path: dir,
		BD:   listDigestStore{beads: listed},
		GH:   gh,
		Log:  events.Open(dir, "demo"),
	}, defaultRepo())
	var out bytes.Buffer
	d := New(&config.Global{}, []*Repo{r}, nil, nil, &out)

	got, err := d.digestBeads(context.Background(), r, now)
	if err != nil {
		t.Fatalf("digestBeads: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("len(got) = %d, want 3 (closed bead skipped): %+v", len(got), got)
	}
	if want := []string{"https://github.com/o/r/pull/42"}; !slices.Equal(gh.prCalls, want) {
		t.Errorf("GH.PR calls = %v, want %v", gh.prCalls, want)
	}
	if len(gh.findPRs) != 0 {
		t.Errorf("GH.FindPR calls = %v, want none (unreadable stage:ci must skip PR lookup)", gh.findPRs)
	}

	byID := map[string]pipeline.DigestBead{}
	for _, db := range got {
		byID[db.Bead.ID] = db
	}

	for _, tc := range []struct {
		id          string
		wantTitle   string
		wantLabels  []string
		wantErrPart string
		wantPR      int
	}{
		{
			id:          "nh-bad",
			wantTitle:   "Choose rollout",
			wantLabels:  []string{beadtype.StageReview, beadtype.NeedsHuman, beadtype.TierAdvanced},
			wantErrPart: "unreadable state",
		},
		{
			id:          "ci-bad",
			wantTitle:   "Stuck CI unreadable",
			wantLabels:  []string{beadtype.StageCI, beadtype.TierAdvanced},
			wantErrPart: "unreadable state",
		},
		{
			id:         "ci-good",
			wantTitle:  "Stuck CI readable",
			wantLabels: []string{beadtype.StageCI},
			wantPR:     42,
		},
	} {
		t.Run(tc.id, func(t *testing.T) {
			db, ok := byID[tc.id]
			if !ok {
				t.Fatalf("missing bead %s", tc.id)
			}
			if db.Bead.ID != tc.id || db.Bead.Title != tc.wantTitle || !slices.Equal(db.Bead.Labels, tc.wantLabels) {
				t.Errorf("bead metadata = (%q, %q, %v), want (%q, %q, %v)",
					db.Bead.ID, db.Bead.Title, db.Bead.Labels, tc.id, tc.wantTitle, tc.wantLabels)
			}
			if tc.wantErrPart == "" {
				if db.StateErr != "" {
					t.Errorf("StateErr = %q, want empty", db.StateErr)
				}
			} else {
				if !strings.Contains(db.StateErr, tc.wantErrPart) {
					t.Errorf("StateErr = %q, want substring %q", db.StateErr, tc.wantErrPart)
				}
				if !db.State.Updated.IsZero() || db.State.PR != "" {
					t.Errorf("State = %+v, want zero state on read failure", db.State)
				}
			}
			gotPR := 0
			if db.PR != nil {
				gotPR = db.PR.Number
			}
			if gotPR != tc.wantPR {
				t.Errorf("PR = %d, want %d", gotPR, tc.wantPR)
			}
			if db.PRErr != "" {
				t.Errorf("PRErr = %q, want empty", db.PRErr)
			}
		})
	}
	if _, closedIncluded := byID["closed-bad"]; closedIncluded {
		t.Errorf("closed unreadable bead was included")
	}
	if !strings.Contains(out.String(), "nh-bad") || !strings.Contains(out.String(), "ci-bad") {
		t.Errorf("log missing unreadable bead diagnostics:\n%s", out.String())
	}
}

type blockingDigestBackend struct {
	digestAskBackend
	started chan struct{}
	release chan struct{}
}

func (b *blockingDigestBackend) Ask(ctx context.Context, q agent.Query) (string, error) {
	if b.started != nil {
		close(b.started)
		<-b.release
	}
	return b.digestAskBackend.Ask(ctx, q)
}

func TestMaybeDigestScheduling(t *testing.T) {
	start := time.Date(2026, 12, 4, 18, 0, 0, 0, time.Local)
	setup := func(t *testing.T, digestAt string, be agent.Backend) (*Dispatcher, *Repo, string) {
		t.Helper()
		dir := t.TempDir()
		r := testRepo(&Repo{
			Name: "demo",
			Path: dir,
			BD:   emptyDigestStore{},
			Log:  events.Open(dir, "demo"),
		}, defaultRepo())
		var out bytes.Buffer
		d := New(&config.Global{DigestAt: digestAt}, []*Repo{r}, map[string]agent.Backend{"claude": be}, &fakeNotifier{}, &out)
		d.Control = config.ControlFile(filepath.Join(t.TempDir(), "state.json"))
		return d, r, dir
	}

	t.Run("disabled and before scheduled time", func(t *testing.T) {
		be := &digestAskBackend{answer: "## Shipped\nNone.\n\n## In flight\nNone."}
		d, r, _ := setup(t, "", be)
		d.SetNow(func() time.Time { return start })
		synctest.Test(t, func(t *testing.T) {
			d.maybeDigest(t.Context())
			synctest.Wait()
		})
		if len(be.models) != 0 || !d.digestAt[r.Name].IsZero() {
			t.Fatalf("disabled: models=%v digestAt=%v", be.models, d.digestAt[r.Name])
		}

		d, r, _ = setup(t, "18:00", be)
		d.SetNow(func() time.Time { return start.Add(-time.Second) })
		synctest.Test(t, func(t *testing.T) {
			d.maybeDigest(t.Context())
			synctest.Wait()
		})
		if len(be.models) != 0 || !d.digestAt[r.Name].IsZero() {
			t.Fatalf("before scheduled time: models=%v digestAt=%v", be.models, d.digestAt[r.Name])
		}
	})

	t.Run("existing file suppresses attempt", func(t *testing.T) {
		be := &digestAskBackend{answer: "## Shipped\nNone.\n\n## In flight\nNone."}
		d, r, _ := setup(t, "18:00", be)
		d.SetNow(func() time.Time { return start })
		path := DigestPath(r, start)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("# existing\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		synctest.Test(t, func(t *testing.T) {
			d.maybeDigest(t.Context())
			synctest.Wait()
		})
		if len(be.models) != 0 || !d.digestAt[r.Name].IsZero() {
			t.Fatalf("existing file: models=%v digestAt=%v", be.models, d.digestAt[r.Name])
		}
	})

	t.Run("records attempt before write starts", func(t *testing.T) {
		be := &blockingDigestBackend{
			digestAskBackend: digestAskBackend{answer: "## Shipped\nNone.\n\n## In flight\nNone."},
			started:          make(chan struct{}),
			release:          make(chan struct{}),
		}
		d, r, _ := setup(t, "18:00", be)
		d.SetNow(func() time.Time { return start })
		synctest.Test(t, func(t *testing.T) {
			d.maybeDigest(t.Context())
			if !d.digestAt[r.Name].Equal(start) {
				t.Errorf("digestAt immediately after maybeDigest = %v, want %v", d.digestAt[r.Name], start)
			}
			<-be.started
			if _, err := os.Stat(DigestPath(r, start)); !os.IsNotExist(err) {
				t.Errorf("digest file stat while Ask blocked = %v, want not-exist", err)
			}
			close(be.release)
			synctest.Wait()
		})
		if _, err := os.Stat(DigestPath(r, start)); err != nil {
			t.Fatalf("digest file after write: %v", err)
		}
	})

	t.Run("stat error retains scheduling behavior", func(t *testing.T) {
		be := &digestAskBackend{answer: "## Shipped\nNone.\n\n## In flight\nNone."}
		d, r, dir := setup(t, "18:00", be)
		// Put a regular file at .factory so os.Stat(DigestPath) returns ENOTDIR (not ENOENT).
		if err := os.WriteFile(filepath.Join(dir, ".factory"), []byte("not a dir"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(DigestPath(r, start)); err == nil || os.IsNotExist(err) {
			t.Fatalf("expected non-ENOENT stat error, got %v", err)
		}
		d.SetNow(func() time.Time { return start })
		synctest.Test(t, func(t *testing.T) {
			d.maybeDigest(t.Context())
			synctest.Wait()
		})
		if !d.digestAt[r.Name].Equal(start) {
			t.Fatalf("digestAt after stat error = %v, want %v", d.digestAt[r.Name], start)
		}
		// A second tick before DigestRetry is still suppressed by the recorded attempt.
		d.SetNow(func() time.Time { return start.Add(pipeline.DigestRetry - time.Second) })
		synctest.Test(t, func(t *testing.T) {
			d.maybeDigest(t.Context())
			synctest.Wait()
		})
		if !d.digestAt[r.Name].Equal(start) {
			t.Fatalf("digestAt changed before retry interval: %v", d.digestAt[r.Name])
		}
		// At DigestRetry, the next attempt is scheduled again.
		retryAt := start.Add(pipeline.DigestRetry)
		d.SetNow(func() time.Time { return retryAt })
		synctest.Test(t, func(t *testing.T) {
			d.maybeDigest(t.Context())
			synctest.Wait()
		})
		if !d.digestAt[r.Name].Equal(retryAt) {
			t.Fatalf("digestAt at retry interval = %v, want %v", d.digestAt[r.Name], retryAt)
		}
	})
}

type heldDigestNotice struct {
	notify.Noop
	sending chan struct{}
	release chan struct{}
}

func (n *heldDigestNotice) Send(context.Context, notify.Message) error {
	close(n.sending)
	<-n.release
	return nil
}

func TestDigestBatchWaitsForWorkersAndNotice(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		be := &fakeBackend{}
		d, _ := helperRig(t, be)
		release := make(chan struct{})
		be.ask = func(_ context.Context, q agent.Query) (string, error) {
			if q.Dir == d.Repos[1].Path {
				<-release
			}
			return "## Shipped\nNone.", nil
		}
		n := &heldDigestNotice{sending: make(chan struct{}), release: make(chan struct{})}
		d.Notifier = n
		d.maybeDigest(t.Context())
		runs := d.helperRuns()
		if len(runs) != 1 {
			t.Errorf("got %d batches for two repositories, want one", len(runs))
		}
		checkRunning := func(stage string) {
			t.Helper()
			synctest.Wait()
			for done := range runs {
				select {
				case <-done:
					t.Errorf("batch finished while %s was blocked", stage)
				default:
				}
			}
		}
		checkRunning("second worker")
		if _, err := os.Stat(DigestPath(d.Repos[0], d.Now().Local())); err != nil {
			t.Errorf("first worker: %v", err)
		}
		select {
		case <-n.sending:
			t.Error("notice sent before both workers finished")
		default:
		}
		close(release)
		<-n.sending
		checkRunning("notice")
		if _, err := os.Stat(DigestPath(d.Repos[1], d.Now().Local())); err != nil {
			t.Errorf("second worker: %v", err)
		}
		close(n.release)
		if err := runs.wait(t.Context()); err != nil {
			t.Fatal(err)
		}
		if len(d.helperRuns()) != 0 {
			t.Error("finished batch still tracked")
		}
	})
}

func TestWriteDigestPromptEvents(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 12, 5, 18, 0, 0, 0, time.Local)
	start := pipeline.DayStart(day)
	est := 1.0

	setup := func(t *testing.T, evs []events.Event) (*Dispatcher, *Repo, *digestAskBackend) {
		t.Helper()
		dir := t.TempDir()
		log := events.Open(dir, "demo")
		for _, ev := range evs {
			if err := log.Add(ev); err != nil {
				t.Fatal(err)
			}
		}
		r := testRepo(&Repo{
			Name: "demo",
			Path: dir,
			BD:   emptyDigestStore{},
			Log:  log,
		}, defaultRepo())
		be := &digestAskBackend{answer: "## Shipped\nNone.\n\n## In flight\nNone."}
		var out bytes.Buffer
		d := New(&config.Global{}, []*Repo{r}, map[string]agent.Backend{"claude": be}, nil, &out)
		d.Control = config.ControlFile(filepath.Join(t.TempDir(), "state.json"))
		d.SetNow(func() time.Time { return day })
		return d, r, be
	}

	t.Run("no matching events", func(t *testing.T) {
		t.Parallel()
		d, r, be := setup(t, []events.Event{
			{Time: start.Add(-time.Second), Bead: "prev-1", Event: events.BeadClosed},
			{Time: start.AddDate(0, 0, 1), Bead: "next-1", Event: events.BeadClosed},
		})
		if dg := d.writeDigest(t.Context(), r, day); dg == nil {
			t.Fatal("writeDigest returned nil")
		}
		if len(be.prompts) != 1 {
			t.Fatalf("prompts count = %d, want 1", len(be.prompts))
		}
		if !strings.HasSuffix(be.prompts[0], "Events (JSON lines):\n(no events today)") {
			t.Errorf("prompt does not end with no-events marker:\n%s", be.prompts[0])
		}
		if strings.Contains(be.prompts[0], "prev-1") || strings.Contains(be.prompts[0], "next-1") {
			t.Errorf("prompt leaked events from other days:\n%s", be.prompts[0])
		}
	})

	t.Run("selected day omits usage and pricing while preserving digest accounting", func(t *testing.T) {
		t.Parallel()
		u := &agentrun.Usage{Input: 100, Output: 50, CostUSD: 1.0}
		p := &agentrun.Pricing{
			Revision: "r1",
			Models:   []agentrun.Charge{{Model: "claude:opus", Usage: *u, EstimatedUSD: &est}},
		}
		d, r, be := setup(t, []events.Event{
			{Time: start.Add(-time.Second), Bead: "prev-1", Event: events.BeadClosed},
			{Time: start.Add(time.Hour), Bead: "today-1", Title: "Ship feature", Event: events.RunStarted, Run: "r-1", Detail: "implement-bead new"},
			{Time: start.Add(2 * time.Hour), Bead: "today-1", Title: "Ship feature", Event: events.RunEnded, Run: "r-1", Detail: "stage:ci after 3m", Model: "claude:opus", Usage: u, Pricing: p},
			{Time: start.AddDate(0, 0, 1), Bead: "next-1", Event: events.BeadClosed},
		})
		dg := d.writeDigest(t.Context(), r, day)
		if dg == nil {
			t.Fatal("writeDigest returned nil")
		}
		if len(be.prompts) != 1 {
			t.Fatalf("prompts count = %d, want 1", len(be.prompts))
		}
		_, body, ok := strings.Cut(be.prompts[0], "Events (JSON lines):\n")
		if !ok {
			t.Fatalf("prompt missing events section:\n%s", be.prompts[0])
		}
		lines := strings.Split(body, "\n")
		if len(lines) != 2 {
			t.Fatalf("got %d event lines, want 2:\n%s", len(lines), body)
		}
		if strings.Contains(body, `"usage"`) || strings.Contains(body, `"pricing"`) {
			t.Errorf("prompt leaked usage or pricing:\n%s", body)
		}
		var first, second events.Event
		if err := json.Unmarshal([]byte(lines[0]), &first); err != nil {
			t.Fatalf("unmarshal first event: %v", err)
		}
		if err := json.Unmarshal([]byte(lines[1]), &second); err != nil {
			t.Fatalf("unmarshal second event: %v", err)
		}
		if first.Event != events.RunStarted || second.Event != events.RunEnded || first.Bead != "today-1" || second.Bead != "today-1" {
			t.Errorf("prompt events = (%+v, %+v), want today-1 RunStarted then RunEnded", first, second)
		}
		// Pre-existing RunEnded ($1.00) plus post-query refreshed helper run ($0.05).
		if dg.Spend.USD != 1.05 || dg.Runs != 1 {
			t.Errorf("digest = spend:$%.2f runs:%d, want spend:$1.05 runs:1", dg.Spend.USD, dg.Runs)
		}
	})
}
