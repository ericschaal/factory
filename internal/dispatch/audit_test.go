package dispatch

import (
	"context"
	"fmt"
	"os"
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
	"github.com/ericschaal/factory/internal/filelock"
	"github.com/ericschaal/factory/internal/pipeline"
)

// merged logs n merges on main, of beads named prefix-0 and on.
func (h *harness) merged(n int, prefix string, at time.Time) {
	h.t.Helper()
	for i := range n {
		if err := h.r.Log.Add(events.Event{Time: at, Bead: fmt.Sprintf("%s-%d", prefix, i), Event: events.PRMerged, Detail: "sha"}); err != nil {
			h.t.Fatal(err)
		}
	}
}

// auditScript plays the audit skill with answer, and every other skill as
// the harness does; it counts the audit's runs.
func (h *harness) auditScript(runs *int, briefs *[]string, answer func() agentrun.Result) {
	next := h.be.script
	h.be.script = func(s agent.Spec) script {
		if s.JSONSchema != pipeline.AuditSchema {
			return next(s)
		}
		return func(context.Context, agent.Spec, <-chan struct{}) agentrun.Result {
			if !s.Resume {
				*runs++
				if s.Skill != "audit" {
					h.t.Errorf("skill %q", s.Skill)
				}
				b, _ := os.ReadFile(s.Prompt)
				*briefs = append(*briefs, string(b))
			}
			return answer()
		}
	}
}

// The audit runs once 50 beads merged that are not its own fixes, files at
// most three unready beads labelled as its own, and records the commit it
// read. It does not run again while one of them is open, and its own fixes
// merging do not make it due.
func TestE2EAudit(t *testing.T) {
	h := newHarness(t, 2, false)
	clock := newFakeClock(time.Now())
	h.d.SetNow(clock.Now)
	finding := func(title string) map[string]any {
		return map[string]any{"title": title, "type": "chore", "problem": "nothing calls it", "evidence": []string{"README:1"}, "proposal": "delete it"}
	}
	runs := 0
	var briefs []string
	h.auditScript(&runs, &briefs, func() agentrun.Result {
		return result(map[string]any{"findings": []map[string]any{finding("Drop helper a"), finding("Drop helper b"), {"title": "Vague", "type": "task", "problem": "p", "evidence": []string{"x"}, "proposal": " "}}})
	})
	audits := func(name string) []events.Event {
		h.t.Helper()
		evs, _ := events.Read(events.Path(h.repo))
		var out []events.Event
		for _, e := range evs {
			if e.Event == name {
				out = append(out, e)
			}
		}
		return out
	}

	h.merged(pipeline.AuditMerges-1, "m", clock.Now())
	h.tick()
	h.waitRefine()
	if runs != 0 {
		t.Fatalf("%d audits after %d merges", runs, pipeline.AuditMerges-1)
	}

	h.merged(1, "n", clock.Now())
	h.until("an audit", 5, func() bool { h.waitRefine(); return runs == 1 })
	head := strings.TrimSpace(run(t, h.repo, "git", "rev-parse", "origin/main"))
	if !strings.Contains(briefs[0], "first audit") || !strings.Contains(briefs[0], head) {
		t.Errorf("brief:\n%s", briefs[0])
	}
	if ended := audits(events.AuditEnded); len(ended) != 1 || ended[0].Detail != head {
		t.Fatalf("audit.ended %+v, want one with the commit %s", ended, head)
	}
	own, err := h.bd.ListFull(h.ctx, beads.StatusAll, beadtype.SourceLabel(beadtype.Audit))
	if err != nil {
		t.Fatal(err)
	}
	if len(own) != 2 {
		t.Fatalf("%d beads filed, want 2: %+v", len(own), own)
	}
	for _, b := range own {
		if b.CreatedBy != pipeline.ActorAudit || b.Status != beads.StatusOpen || b.Has(beads.Ready) || b.Stage() != "" ||
			!strings.HasSuffix(b.Description, "Audited: "+head) {
			t.Errorf("filed %+v, want an unready open bead by %s naming %s", b, pipeline.ActorAudit, head)
		}
	}

	// Another 50 merges, while its beads are open: not due. Its own fix
	// merging, and the other set aside, still leaves too few merges.
	h.merged(pipeline.AuditMerges, "p", clock.Now())
	h.tick()
	h.waitRefine()
	if runs != 1 {
		t.Fatalf("an audit ran while its beads were open")
	}
	if err := h.bd.Close(h.ctx, own[0].ID, "eric", "fixed"); err != nil {
		t.Fatal(err)
	}
	if err := h.bd.Update(h.ctx, own[1].ID, "eric", beads.Update{Status: beads.StatusDeferred, Add: []string{beads.SetAside}}); err != nil {
		t.Fatal(err)
	}
	// Refinement may take the turn first: the backlog changed.
	h.until("an audit once its beads were closed or set aside", 5, func() bool { h.waitRefine(); return runs == 2 })
	if !strings.Contains(briefs[1], head+"..") || !strings.Contains(briefs[1], own[0].ID) {
		t.Errorf("the second brief does not start at %s or name what it filed:\n%s", head, briefs[1])
	}

	// Close what it filed; 49 merges and its own fix: not due.
	all, _ := h.bd.ListFull(h.ctx, beads.StatusAll, beadtype.SourceLabel(beadtype.Audit))
	for _, b := range all {
		if b.Status != beads.StatusClosed {
			if err := h.bd.Close(h.ctx, b.ID, "eric", "fixed"); err != nil {
				t.Fatal(err)
			}
		}
	}
	h.merged(pipeline.AuditMerges-1, "q", clock.Now())
	if err := h.r.Log.Add(events.Event{Time: clock.Now(), Bead: all[len(all)-1].ID, Event: events.PRMerged}); err != nil {
		t.Fatal(err)
	}
	for range 3 { // past any refinement round the closes start
		h.tick()
		h.waitRefine()
	}
	if runs != 2 {
		t.Errorf("its own fix counted toward the next audit")
	}
}

// A failed audit marks the log and waits AuditRetry before the next try.
func TestE2EAuditRetry(t *testing.T) {
	h := newHarness(t, 2, false)
	clock := newFakeClock(time.Now())
	h.d.SetNow(clock.Now)
	runs := 0
	var briefs []string
	h.auditScript(&runs, &briefs, func() agentrun.Result { return agentrun.Result{} }) // no result, every turn
	h.merged(pipeline.AuditMerges, "m", clock.Now())
	h.until("an audit", 5, func() bool { h.waitRefine(); return runs == 1 })
	evs, _ := events.Read(events.Path(h.repo))
	l := pipeline.ReadLastAudit(evs)
	if l.OK || l.Started.IsZero() {
		t.Fatalf("after a failure: %+v", l)
	}
	var ended string
	for _, e := range evs {
		if e.Event == events.AuditEnded {
			ended = e.Detail
		}
	}
	if !strings.HasPrefix(ended, "failed: ") {
		t.Errorf("audit.ended %q, want a failure", ended)
	}

	clock.Add(pipeline.AuditRetry - time.Minute)
	h.tick()
	h.waitRefine()
	if runs != 1 {
		t.Fatalf("retried within the hour")
	}
	clock.Add(time.Minute)
	h.until("an audit an hour after the failure", 5, func() bool { h.waitRefine(); return runs == 2 })
}

// The audit picks from its own list: with its first model at a usage limit
// it runs on the next, a limit it hits pauses that model, and with every
// model of its list paused it does not start.
func TestE2EAuditModels(t *testing.T) {
	h := newHarness(t, 2, false)
	clock := newFakeClock(time.Now())
	h.d.SetNow(clock.Now)
	cfg := defaultRepo()
	cfg.Models.Audit = config.ModelList{"codex:gpt-5.5-codex", "claude:claude-opus-5-5"}
	h.r.SetConfig(cfg)
	if _, err := h.d.Control.Update(func(c *config.Control) {
		c.Limits = map[string]config.Limit{"codex": {Until: clock.Now().Add(24 * time.Hour)}}
	}); err != nil {
		t.Fatal(err)
	}
	runs := 0
	var briefs []string
	h.auditScript(&runs, &briefs, func() agentrun.Result {
		return agentrun.Result{Err: &agentrun.LimitError{Reset: clock.Now().Add(24 * time.Hour)}}
	})
	h.merged(pipeline.AuditMerges, "m", clock.Now())
	h.until("an audit", 5, func() bool { h.waitRefine(); return runs == 1 })
	var started []events.Event
	evs, _ := events.Read(events.Path(h.repo))
	for _, e := range evs {
		if e.Event == events.AuditStarted {
			started = append(started, e)
		}
	}
	if len(started) != 1 || started[0].Model != "claude:claude-opus-5-5" {
		t.Fatalf("audit.started %+v, want one on claude:claude-opus-5-5", started)
	}
	c, err := h.d.Control.Load()
	if err != nil {
		t.Fatal(err)
	}
	if pipeline.PausedBy(pipeline.InForce(c.Limits, clock.Now()), "claude:claude-opus-5-5") == "" {
		t.Errorf("limits %+v: the audit's limit did not pause its model", c.Limits)
	}

	clock.Add(pipeline.AuditRetry + time.Minute)
	for range 3 {
		h.tick()
		h.waitRefine()
	}
	if runs != 1 {
		t.Errorf("%d audits with every model of its list paused", runs)
	}
}

// `factory audit` starts one with few merges, waits while one of its beads
// is open and says so, and is used once: the next waits for its merges.
func TestE2EAuditForced(t *testing.T) {
	h := newHarness(t, 2, false)
	clock := newFakeClock(time.Now())
	h.d.SetNow(clock.Now)
	runs := 0
	var briefs []string
	h.auditScript(&runs, &briefs, func() agentrun.Result {
		return result(map[string]any{"findings": []map[string]any{
			{"title": "Drop helper a", "type": "chore", "problem": "nothing calls it", "evidence": []string{"README:1"}, "proposal": "delete it"}}})
	})
	h.merged(1, "m", clock.Now())
	// A request from another checkout of the same name does not force it.
	other := &Repo{Name: h.r.Name, Path: filepath.Join(t.TempDir(), h.r.Name), BD: h.r.BD}
	if _, err := RequestAudit(h.ctx, h.d.Control, other); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		h.tick()
		h.waitRefine()
	}
	if runs != 0 {
		t.Fatalf("another checkout's request forced an audit here")
	}
	if _, err := h.d.Control.Update(func(c *config.Control) { c.Audit = nil }); err != nil {
		t.Fatal(err)
	}
	// Another spelling of this checkout's path is the same request.
	msg, err := RequestAudit(h.ctx, h.d.Control, &Repo{Name: h.r.Name, Path: h.r.Path + "/", BD: h.r.BD})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(msg, "waits") {
		t.Errorf("message with no open audit beads: %q", msg)
	}
	h.until("a forced audit", 5, func() bool { h.waitRefine(); return runs == 1 })
	if c, _ := h.d.Control.Load(); len(c.Audit) != 0 {
		t.Errorf("request not cleared: %v", c.Audit)
	}

	// Its bead is open: a request waits for it, and says so.
	msg, err = RequestAudit(h.ctx, h.d.Control, h.r)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(msg, "waits until the 1 bead(s)") || !strings.Contains(msg, "queued") {
		t.Errorf("message with an open audit bead: %q", msg)
	}
	for range 3 {
		h.tick()
		h.waitRefine()
	}
	if runs != 1 {
		t.Fatalf("a forced audit ran while its bead was open")
	}
	own, _ := h.bd.ListFull(h.ctx, beads.StatusAll, beadtype.SourceLabel(beadtype.Audit))
	for _, b := range own {
		if err := h.bd.Close(h.ctx, b.ID, "eric", "fixed"); err != nil {
			t.Fatal(err)
		}
	}
	// A control file it cannot write keeps it from starting: the request
	// stays queued, and starts one audit once writes work again.
	tmp := string(h.d.Control) + ".tmp"
	if err := os.Mkdir(tmp, 0o755); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		h.tick()
		h.waitRefine()
	}
	if runs != 1 {
		t.Fatalf("%d audits: one started with its request not cleared", runs)
	}
	if c, _ := h.d.Control.Load(); len(c.Audit) != 1 {
		t.Fatalf("request %v, want it still queued", c.Audit)
	}
	if err := os.Remove(tmp); err != nil {
		t.Fatal(err)
	}
	h.until("the waiting forced audit", 5, func() bool { h.waitRefine(); return runs == 2 })
	if c, _ := h.d.Control.Load(); len(c.Audit) != 0 {
		t.Errorf("request not cleared: %v", c.Audit)
	}

	// Used once: with its beads closed and few merges, no other starts.
	own, _ = h.bd.ListFull(h.ctx, beads.StatusAll, beadtype.SourceLabel(beadtype.Audit))
	for _, b := range own {
		if b.Status != beads.StatusClosed {
			if err := h.bd.Close(h.ctx, b.ID, "eric", "fixed"); err != nil {
				t.Fatal(err)
			}
		}
	}
	h.merged(1, "n", clock.Now())
	for range 3 {
		h.tick()
		h.waitRefine()
	}
	if runs != 2 {
		t.Errorf("%d audits: the request was used more than once", runs)
	}
}

func TestAuditForcedCancelWhileLocked(t *testing.T) {
	t.Parallel()
	dir, _, _, _ := repoUpToDateWithMain(t, "demo-1")
	r := NewRepo(dir, defaultRepo())
	r.SetFacts(Facts{Branch: "main"})
	r.BD = emptyRefineStore{}
	var out strings.Builder
	backend := planningStartFunc{start: func(context.Context, agent.Spec) (agent.Run, error) {
		t.Error("audit runner invoked")
		return nil, context.Canceled
	}}
	d := New(&config.Global{Cap: 1, RepoCap: 1}, []*Repo{r}, map[string]agent.Backend{"claude": backend}, nil, &out)
	d.Control = config.ControlFile(filepath.Join(t.TempDir(), "state.json"))
	key := controlKey(r)
	ctrl, err := d.Control.Update(func(c *config.Control) { c.Audit = []string{key} })
	if err != nil {
		t.Fatal(err)
	}

	synctest.Test(t, func(t *testing.T) {
		lock, err := filelock.Lock(string(d.Control) + ".lock")
		if err != nil {
			t.Fatal(err)
		}
		defer lock.Close()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan struct{})
		go func() {
			defer close(done)
			d.maybeAudit(ctx, r, ctrl, true)
		}()
		synctest.Wait()
		select {
		case <-done:
			t.Fatalf("audit returned before cancellation: %s", out.String())
		default:
		}
		cancel()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Error("audit still waiting for the control lock after cancellation")
			lock.Close()
			select {
			case <-done:
				synctest.Wait()
			case <-time.After(time.Second):
				t.Fatal("audit did not return after unlocking")
			}
		}
	})

	ctrl, err = d.Control.Load()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ctrl.Audit, []string{key}) {
		t.Errorf("requests = %v, want [%s]", ctrl.Audit, key)
	}
	evs, err := r.Log.Read()
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range evs {
		if ev.Event == events.AuditStarted {
			t.Errorf("unexpected audit start: %+v", ev)
		}
	}
}

func TestE2EAuditStartWriteFailure(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		requeue, failRestore bool
	}{
		{name: "retry"},
		{name: "fresh request", requeue: true},
		{name: "restore fails", failRestore: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, 2, false)
			var runs int
			var briefs []string
			h.auditScript(&runs, &briefs, func() agentrun.Result {
				return result(map[string]any{"findings": []any{}})
			})
			h.merged(1, "m", time.Now())
			key := controlKey(h.r)
			ctrl, err := h.d.Control.Update(func(c *config.Control) {
				c.Audit = []string{"/elsewhere", key}
			})
			if err != nil {
				t.Fatal(err)
			}

			ctx, cancel := context.WithCancel(h.ctx)
			defer cancel()
			var restore func()
			tmp := string(h.d.Control) + ".tmp"
			h.d.SetNow(func() time.Time {
				if restore != nil {
					return time.Now()
				}
				c, err := h.d.Control.Load()
				if err != nil {
					t.Fatal(err)
				}
				if slices.Contains(c.Audit, key) {
					return time.Now()
				}
				restore = blockJournal(t, h.r)
				cancel()
				if tc.requeue {
					if _, err := RequestAudit(h.ctx, h.d.Control, h.r); err != nil {
						t.Fatal(err)
					}
				}
				if tc.failRestore {
					if err := os.Mkdir(tmp, 0o700); err != nil {
						t.Fatal(err)
					}
				}
				return time.Now()
			})
			h.d.maybeAudit(ctx, h.r, ctrl, true)
			h.d.SetNow(nil)
			if restore == nil {
				t.Fatal("audit request was never cleared")
			}
			restore()
			h.waitRefine()
			if runs != 0 || len(h.d.planningRuns()) != 0 {
				t.Fatal("started a worker without recording the start")
			}
			log := h.out.String()
			if !strings.Contains(log, "record audit start:") {
				t.Fatalf("missing start error: %s", log)
			}
			if got := strings.Contains(log, "restore the forced audit request:"); got != tc.failRestore || (got && !strings.Contains(log, tmp)) {
				t.Errorf("restore error logged = %t, want %t: %s", got, tc.failRestore, log)
			}
			ctrl, err = h.d.Control.Load()
			if err != nil {
				t.Fatal(err)
			}
			want := []string{"/elsewhere"}
			if !tc.failRestore {
				want = append(want, key)
			}
			if !slices.Equal(ctrl.Audit, want) {
				t.Fatalf("requests = %v, want %v", ctrl.Audit, want)
			}
			if tc.failRestore {
				return
			}

			h.d.maybeAudit(h.ctx, h.r, ctrl, true)
			h.waitRefine()
			ctrl, err = h.d.Control.Load()
			if err != nil {
				t.Fatal(err)
			}
			if runs != 1 || !slices.Equal(ctrl.Audit, []string{"/elsewhere"}) {
				t.Errorf("after retry: %d audits, requests %v", runs, ctrl.Audit)
			}
		})
	}
}

func TestE2EScheduledAuditStartWriteFailure(t *testing.T) {
	h := newHarness(t, 2, false)
	h.merged(pipeline.AuditMerges, "m", time.Now())
	lock := events.Path(h.r.Path) + ".lock"
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(lock, 0o700); err != nil {
		t.Fatal(err)
	}
	h.d.maybeAudit(h.ctx, h.r, &config.Control{}, true)
	if log := h.out.String(); !strings.Contains(log, "record audit start:") {
		t.Fatalf("missing start error: %s", log)
	}
	ctrl, err := h.d.Control.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(ctrl.Audit) != 0 {
		t.Errorf("scheduled audit queued requests %v", ctrl.Audit)
	}
}

func TestFileAuditEvents(t *testing.T) {
	t.Parallel()
	specs := []beads.Spec{{Title: "Drop unused helper"}, {Title: "Check file errors"}}
	for _, tc := range []struct {
		name       string
		unwritable bool
	}{
		{name: "writable"},
		{name: "unwritable", unwritable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newMemBeadStore()
			path := t.TempDir()
			r := &Repo{Name: "demo", Path: path, BD: store, Log: events.Open(path, "demo")}
			journal := events.Path(path)
			if tc.unwritable {
				if err := os.MkdirAll(journal, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			var out strings.Builder
			d := &Dispatcher{Out: &out}
			if err := d.fileAudit(t.Context(), r, specs); err != nil {
				t.Fatal(err)
			}
			if len(store.beads) != len(specs) {
				t.Fatalf("filed %d beads, want %d", len(store.beads), len(specs))
			}
			for i, spec := range specs {
				id := fmt.Sprintf("demo-%d", i+1)
				if b := store.beads[id]; b == nil || b.Title != spec.Title {
					t.Fatalf("bead %s = %+v, want title %q", id, b, spec.Title)
				}
			}

			if tc.unwritable {
				lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
				if len(lines) != len(specs) {
					t.Fatalf("want one log line per proposal, got %q", out.String())
				}
				for i, line := range lines {
					want := fmt.Sprintf("demo demo-%d: record bead.filed: open %s: %s", i+1, journal, syscall.EISDIR)
					if !strings.HasSuffix(line, want) {
						t.Errorf("log line %q, want suffix %q", line, want)
					}
				}
				return
			}

			if out.Len() != 0 {
				t.Errorf("unexpected dispatcher log: %q", out.String())
			}
			got, err := events.Read(journal)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(specs) {
				t.Fatalf("got %d events, want %d", len(got), len(specs))
			}
			for i, ev := range got {
				if ev.Event != events.BeadFiled || ev.Bead != fmt.Sprintf("demo-%d", i+1) || ev.Title != specs[i].Title || ev.Detail != "audit" {
					t.Errorf("unexpected event for %q: %+v", specs[i].Title, ev)
				}
			}
		})
	}
}

func TestFileAuditStopsOnCreateError(t *testing.T) {
	t.Parallel()
	store := &failingIdeaStore{}
	specs := []beads.Spec{{Title: "First proposal"}, {Title: "Second proposal"}}
	err := (&Dispatcher{}).fileAudit(t.Context(), &Repo{BD: store}, specs)
	if err == nil || !strings.Contains(err.Error(), specs[0].Title) || store.calls != 1 {
		t.Fatalf("fileAudit returned %v after %d calls, want first proposal error after one call", err, store.calls)
	}
}
