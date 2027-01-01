package dispatch

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/notify"
	"github.com/ericschaal/factory/internal/pipeline"
)

func captureStderr(t *testing.T) (read func() string) {
	t.Helper()
	file, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = file
	t.Cleanup(func() {
		os.Stderr = old
		file.Close()
	})
	return func() string {
		b, err := os.ReadFile(file.Name())
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
}

// beadWarning is unwritableLog's warning for an event on bead id of r.
func beadWarning(r *Repo, id string, warning func(string) string, event string) string {
	return r.Name + " " + id + strings.TrimPrefix(warning(event), r.Name)
}

// runMarks are what differs between two runs of one action: times and the
// random end of a run's id.
var runMarks = regexp.MustCompile(`\d{4}-\d\d-\d\dT[\d:.]+(Z|[+-]\d\d:\d\d)|\d{8}T\d{6}Z-[0-9a-f]{6}`)

// stored is bead b as saved, comparable between runs of one action.
func stored(t *testing.T, b *beads.Bead) string {
	t.Helper()
	raw, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	return runMarks.ReplaceAllString(string(raw), "<run>")
}

func eventTestBead(labels ...string) beads.Bead {
	return beads.Bead{
		ID: "sample-a", Title: "Export run history", Type: "task", Status: beads.StatusOpen, Revision: "1",
		Description: "Export run history as JSON.", AcceptanceCriteria: "- [ ] exports run history",
		Design: "queue.go. Out of scope: imports.", Labels: labels,
	}
}

// Not parallel: it captures os.Stderr.
func TestLeadEventWriteFailure(t *testing.T) {
	backlog := eventTestBead()
	for _, tt := range []struct {
		name  string
		bead  beads.Bead
		act   func(context.Context, *Repo, string, string) (string, error)
		event string
		saved func(*beads.Bead) bool
	}{
		{"queue", eventTestBead(beads.Ready, pipeline.Refined, "size:s"), Queue, events.BeadSelected,
			func(b *beads.Bead) bool { return b.Stage() == beads.StageImplement }},
		{"request queue", backlog, Queue, events.QueueAsked,
			func(b *beads.Bead) bool { return b.Has(pipeline.QueueRequest) }},
		{"approve", eventTestBead(beads.Ready, pipeline.Refined, "size:s", beadtype.RiskLabel("design")), Approve, events.BeadApproved,
			func(b *beads.Bead) bool { return b.Has(beadtype.ApprovedLabel("design")) }},
		{"later", backlog, Later, events.BeadParked,
			func(b *beads.Bead) bool { return b.Status == beads.StatusDeferred && b.Has(beads.SetAside) }},
		{"send to planner", backlog, func(ctx context.Context, r *Repo, id, seen string) (string, error) {
			return RequestReplan(ctx, r, id, seen, nil, "Keep it small.")
		}, events.ReplanAsked, func(b *beads.Bead) bool { return b.Has(beads.Replan) }},
		{"take back", eventTestBead(beads.Replan), func(ctx context.Context, r *Repo, id, _ string) (string, error) {
			return CancelReplan(ctx, r, id)
		}, events.ReplanEnded, func(b *beads.Bead) bool { return !b.Has(beads.Replan) && b.Has(beads.SetAside) }},
		{"drop", backlog, Drop, events.DropRequested, func(b *beads.Bead) bool { return b.Has(beads.DropRequested) }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			run := func(r *Repo) (reply, saved string) {
				t.Helper()
				r.BD = newMemBeadStore(tt.bead)
				reply, err := tt.act(t.Context(), r, tt.bead.ID, pipeline.Hash(&tt.bead))
				if err != nil || reply == "" {
					t.Fatalf("reply = %q, %v", reply, err)
				}
				after, err := r.BD.Show(t.Context(), tt.bead.ID)
				if err != nil || !tt.saved(after) {
					t.Fatalf("action was not saved: %+v, %v", after, err)
				}
				return reply, stored(t, after)
			}
			wantReply, wantSaved := run(NewRepo(filepath.Join(t.TempDir(), "sample"), nil))
			r := NewRepo(filepath.Join(t.TempDir(), "sample"), nil)
			warning := unwritableLog(t, r)
			printed := captureStderr(t)
			reply, saved := run(r)
			if reply != wantReply {
				t.Errorf("reply = %q, want %q", reply, wantReply)
			}
			if saved != wantSaved {
				t.Errorf("stored bead = %s, want %s", saved, wantSaved)
			}
			if got, want := printed(), beadWarning(r, tt.bead.ID, warning, tt.event); got != want {
				t.Errorf("stderr = %q, want %q", got, want)
			}
		})
	}
}

// Not parallel: it captures os.Stderr.
func TestPauseEventWriteFailure(t *testing.T) {
	ctrl := config.ControlFile(filepath.Join(t.TempDir(), "state.json"))
	bad := NewRepo(filepath.Join(t.TempDir(), "broken"), nil)
	good := NewRepo(filepath.Join(t.TempDir(), "working"), nil)
	warning := unwritableLog(t, bad)
	printed := captureStderr(t)
	want := ""
	for _, tt := range []struct {
		on           bool
		event, reply string
	}{
		{true, events.FactoryPaused, "Paused: no new runs. Running agents finish their current bead."},
		{false, events.FactoryResumed, "Resumed: new runs start again."},
	} {
		got, err := Pause(ctrl, []*Repo{bad, good}, tt.on)
		if err != nil {
			t.Fatalf("Pause(%v) = %v, want nil", tt.on, err)
		}
		if got != tt.reply {
			t.Errorf("reply = %q, want %q", got, tt.reply)
		}
		if c, err := ctrl.Load(); err != nil || c.Paused != tt.on {
			t.Fatalf("control = %+v, %v, want paused=%v", c, err, tt.on)
		}
		if !good.Log.SeenEvent("", tt.event) {
			t.Errorf("missing %s in working repo", tt.event)
		}
		want += warning(tt.event)
		if got := printed(); got != want {
			t.Errorf("stderr = %q, want %q", got, want)
		}
	}
}

func TestQueueBeadEventWriteFailure(t *testing.T) {
	t.Parallel()
	r := NewRepo(filepath.Join(t.TempDir(), "sample"), nil)
	warning := unwritableLog(t, r)
	b := eventTestBead(beads.Ready, pipeline.Refined, "size:s")
	r.BD = newMemBeadStore(b)
	var out strings.Builder
	d := New(&config.Global{}, []*Repo{r}, nil, nil, &out)
	if _, err := d.queueBead(t.Context(), r, b.ID, time.Now(), "queue"); err != nil {
		t.Fatal(err)
	}
	if after, err := r.BD.Show(t.Context(), b.ID); err != nil || after.Stage() != beads.StageImplement {
		t.Fatalf("bead was not queued: %+v, %v", after, err)
	}
	if got, want := out.String(), beadWarning(r, b.ID, warning, events.BeadQueued); strings.Count(got, want) != 1 {
		t.Errorf("dispatcher log = %q, want %q once", got, want)
	}
}

// What the dispatcher does for the lead warns of a lost event in its own log,
// not on standard error. Not parallel: it captures os.Stderr.
func TestDispatcherLeadEventWriteFailure(t *testing.T) {
	waiting := eventTestBead(beads.NeedsHuman, beads.StageImplement)
	waiting.Status = beads.StatusBlocked
	// A stored answer history: the unwritable log cannot be read either.
	state, err := json.Marshal(pipeline.State{V: pipeline.StateVersion, LeadAnswers: []contract.LeadAnswer{}})
	if err != nil {
		t.Fatal(err)
	}
	waiting.Metadata = map[string]json.RawMessage{beads.MetaKey: state}
	at := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	reply := func(rep notify.Reply) func(*testing.T, *Dispatcher, *Repo) {
		return func(t *testing.T, d *Dispatcher, _ *Repo) { d.HandleReply(t.Context(), rep) }
	}

	for _, tt := range []struct {
		name  string
		act   func(*testing.T, *Dispatcher, *Repo)
		bead  string
		event string
		done  func(*testing.T, *Dispatcher, *Repo) bool
	}{
		{"pause", reply(notify.Reply{Text: "/pause"}), "", events.FactoryPaused, func(_ *testing.T, d *Dispatcher, _ *Repo) bool {
			c, err := d.Control.Load()
			return err == nil && c.Paused
		}},
		{"answer", reply(notify.Reply{Text: "Carry on.", ReplyTo: notify.Tag("sample", waiting.ID)}), waiting.ID, events.Answered, func(t *testing.T, _ *Dispatcher, r *Repo) bool {
			b, err := r.BD.Show(t.Context(), waiting.ID)
			return err == nil && b.Status == beads.StatusOpen && !b.Has(beads.NeedsHuman)
		}},
		{"brief migration", func(t *testing.T, _ *Dispatcher, r *Repo) {
			if err := os.WriteFile(charterPath(r.Path), []byte("Export run history."), 0o644); err != nil {
				t.Fatal(err)
			}
			r.BD = &briefKVStore{}
			if _, err := LoadBrief(t.Context(), r); err != nil {
				t.Fatal(err)
			}
		}, "", events.BriefMigrated, func(t *testing.T, _ *Dispatcher, r *Repo) bool {
			_, found, err := r.BD.KVGet(t.Context(), BriefKey)
			return err == nil && found
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := NewRepo(filepath.Join(t.TempDir(), "sample"), nil)
			r.BD = newMemBeadStore(waiting)
			warning := unwritableLog(t, r)
			var out strings.Builder
			d := New(&config.Global{}, []*Repo{r}, nil, &fakeNotifier{}, &out)
			d.SetNow(func() time.Time { return at })
			d.Control = config.ControlFile(filepath.Join(t.TempDir(), "state.json"))
			printed := captureStderr(t)

			tt.act(t, d, r)

			if !tt.done(t, d, r) {
				t.Error("the action was not saved")
			}
			want := warning(tt.event)
			if tt.bead != "" {
				want = beadWarning(r, tt.bead, warning, tt.event)
			}
			if got, want := out.String(), "12:00:00 "+want; got != want {
				t.Errorf("dispatcher log = %q, want %q", got, want)
			}
			if got := printed(); got != "" {
				t.Errorf("stderr = %q, want nothing", got)
			}
		})
	}
}
