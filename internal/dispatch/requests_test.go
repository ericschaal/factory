package dispatch

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/filelock"
)

// requestKinds are the kinds under test, each with the other kind, whose
// list its operations leave alone.
var requestKinds = []struct {
	name        string
	kind, other requestKind
}{
	{name: "audit", kind: auditRequests, other: refineRequests},
	{name: "refinement", kind: refineRequests, other: auditRequests},
}

func TestRequestKindLists(t *testing.T) {
	t.Parallel()
	c := &config.Control{}
	if got := auditRequests.list(c); got != &c.Audit {
		t.Error("auditRequests does not select Control.Audit")
	}
	if got := refineRequests.list(c); got != &c.Refine {
		t.Error("refineRequests does not select Control.Refine")
	}
}

func TestRequestAddClearRestore(t *testing.T) {
	t.Parallel()
	const elsewhere = "/elsewhere"
	for _, k := range requestKinds {
		t.Run(k.name, func(t *testing.T) {
			t.Parallel()
			r := NewRepo(t.TempDir(), &config.Repo{})
			own := controlKey(r)
			var out strings.Builder
			d := New(&config.Global{Cap: 1, RepoCap: 1}, []*Repo{r}, nil, nil, &out)
			d.Control = config.ControlFile(filepath.Join(t.TempDir(), "state.json"))
			check := func(step string, want ...string) {
				t.Helper()
				c, err := d.Control.Load()
				if err != nil {
					t.Fatal(err)
				}
				if got := *k.kind.list(c); !slices.Equal(got, want) {
					t.Errorf("%s: requests = %v, want %v", step, got, want)
				}
				if got, want := *k.other.list(c), []string{elsewhere, own}; !slices.Equal(got, want) {
					t.Errorf("%s: the other kind's requests = %v, want %v", step, got, want)
				}
			}
			add := func(c *config.Control) { k.kind.add(c, r) }

			if _, err := d.Control.Update(func(c *config.Control) {
				*k.kind.list(c) = []string{elsewhere}
				*k.other.list(c) = []string{elsewhere, own}
				add(c)
				add(c)
			}); err != nil {
				t.Fatal(err)
			}
			check("added twice", elsewhere, own)

			canceled, cancel := context.WithCancel(t.Context())
			cancel()
			if err := k.kind.clear(canceled, d.Control, r); err == nil {
				t.Error("clear succeeded with its context canceled")
			}
			check("clear canceled", elsewhere, own)

			if err := k.kind.clear(t.Context(), d.Control, r); err != nil {
				t.Fatal(err)
			}
			check("cleared", elsewhere)

			d.restoreRequest(canceled, k.kind, r)
			check("restored after cancellation", elsewhere, own)

			// A request made after the clear is already there.
			d.restoreRequest(canceled, k.kind, r)
			check("restored over a fresh request", elsewhere, own)
			if out.Len() != 0 {
				t.Errorf("logged %q, want nothing", out.String())
			}
		})
	}
}

// A round that is cancelled while it waits for the control lock to clear
// its request stops there: nothing started, and the request is still saved.
func TestForcedRoundCancelWhileLocked(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		kind    requestKind
		started string
		// round reads what is due before the lock is held, and returns
		// the step that clears the request.
		round func(t *testing.T, d *Dispatcher, r *Repo, ctrl *config.Control) func(context.Context)
	}{
		{name: "audit", kind: auditRequests, started: events.AuditStarted,
			round: func(_ *testing.T, d *Dispatcher, r *Repo, ctrl *config.Control) func(context.Context) {
				return func(ctx context.Context) { d.maybeAudit(ctx, r, ctrl, true) }
			}},
		{name: "refinement", kind: refineRequests, started: events.RefineStarted,
			round: func(t *testing.T, d *Dispatcher, r *Repo, ctrl *config.Control) func(context.Context) {
				due := d.refineDue(t.Context(), r, ctrl, true)
				if due == nil || !due.forced {
					t.Fatalf("the request made no forced round due: %+v", due)
				}
				return func(ctx context.Context) { d.maybeRefine(ctx, r, due, "") }
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir, _, _, _ := repoUpToDateWithMain(t, "demo-1")
			r := NewRepo(dir, defaultRepo())
			r.SetFacts(Facts{Branch: "main"})
			r.BD = emptyRefineStore{}
			r.Mirror = filepath.Join(t.TempDir(), "mirror")
			var out strings.Builder
			backend := planningStartFunc{start: func(context.Context, agent.Spec) (agent.Run, error) {
				t.Error("runner invoked")
				return nil, context.Canceled
			}}
			d := New(&config.Global{Cap: 1, RepoCap: 1}, []*Repo{r}, map[string]agent.Backend{"claude": backend}, nil, &out)
			d.Workspace = newFakeWorkspace(t.TempDir())
			d.Control = config.ControlFile(filepath.Join(t.TempDir(), "state.json"))
			key := controlKey(r)
			ctrl, err := d.Control.Update(func(c *config.Control) { *tc.kind.list(c) = []string{key} })
			if err != nil {
				t.Fatal(err)
			}
			round := tc.round(t, d, r, ctrl)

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
					round(ctx)
				}()
				synctest.Wait()
				select {
				case <-done:
					t.Fatalf("round returned before cancellation: %s", out.String())
				default:
				}
				cancel()
				select {
				case <-done:
				case <-time.After(time.Second):
					t.Error("round still waiting for the control lock after cancellation")
					lock.Close()
					select {
					case <-done:
						synctest.Wait()
					case <-time.After(time.Second):
						t.Fatal("round did not return after unlocking")
					}
				}
			})

			ctrl, err = d.Control.Load()
			if err != nil {
				t.Fatal(err)
			}
			if got := *tc.kind.list(ctrl); !slices.Equal(got, []string{key}) {
				t.Errorf("requests = %v, want [%s]", got, key)
			}
			evs, err := r.Log.Read()
			if err != nil {
				t.Fatal(err)
			}
			for _, ev := range evs {
				if ev.Event == tc.started {
					t.Errorf("unexpected start: %+v", ev)
				}
			}
		})
	}
}
