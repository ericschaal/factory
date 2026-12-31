package dispatch

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/pipeline"
)

func blockEventWrites(t *testing.T, r *Repo) {
	t.Helper()
	if err := os.MkdirAll(events.Path(r.Path), 0o755); err != nil {
		t.Fatal(err)
	}
}

func captureLeadLog(t *testing.T) *strings.Builder {
	var out strings.Builder
	previous := log.Writer()
	log.SetOutput(&out)
	t.Cleanup(func() { log.SetOutput(previous) })
	return &out
}

func checkLeadWarning(t *testing.T, got string, r *Repo, id, event string) {
	t.Helper()
	if strings.Count(got, "\n") != 1 {
		t.Errorf("want one warning, got %q", got)
	}
	for _, want := range []string{"WARN", "repo=" + r.Name, "event=" + event, "error=", events.Path(r.Path)} {
		if !strings.Contains(got, want) {
			t.Errorf("warning lacks %q: %s", want, got)
		}
	}
	if id == "" && strings.Contains(got, "bead=") || id != "" && !strings.Contains(got, "bead="+id) {
		t.Errorf("wrong bead field for %q: %s", id, got)
	}
}

func eventTestBead(labels ...string) beads.Bead {
	return beads.Bead{
		ID: "sample-a", Title: "Export run history", Type: "task", Status: beads.StatusOpen, Revision: "1",
		Description: "Export run history as JSON.", AcceptanceCriteria: "- [ ] exports run history",
		Design: "queue.go. Out of scope: imports.", Labels: labels,
	}
}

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
			run := func(r *Repo) string {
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
				return reply
			}
			want := run(NewRepo(filepath.Join(t.TempDir(), "sample"), nil))
			r := NewRepo(filepath.Join(t.TempDir(), "sample"), nil)
			blockEventWrites(t, r)
			out := captureLeadLog(t)
			if got := run(r); got != want {
				t.Errorf("reply = %q, want %q", got, want)
			}
			checkLeadWarning(t, out.String(), r, tt.bead.ID, tt.event)
		})
	}
}

func TestPauseEventWriteFailure(t *testing.T) {
	ctrl := config.ControlFile(filepath.Join(t.TempDir(), "state.json"))
	bad := NewRepo(filepath.Join(t.TempDir(), "broken"), nil)
	good := NewRepo(filepath.Join(t.TempDir(), "working"), nil)
	blockEventWrites(t, bad)
	out := captureLeadLog(t)
	for _, tt := range []struct {
		on           bool
		event, reply string
	}{
		{true, events.FactoryPaused, "Paused: no new runs. Running agents finish their current bead."},
		{false, events.FactoryResumed, "Resumed: new runs start again."},
	} {
		out.Reset()
		if got := Pause(ctrl, []*Repo{bad, good}, tt.on); got != tt.reply {
			t.Errorf("reply = %q, want %q", got, tt.reply)
		}
		if c, err := ctrl.Load(); err != nil || c.Paused != tt.on {
			t.Fatalf("control = %+v, %v, want paused=%v", c, err, tt.on)
		}
		if !good.Log.SeenEvent("", tt.event) {
			t.Errorf("missing %s in working repo", tt.event)
		}
		checkLeadWarning(t, out.String(), bad, "", tt.event)
	}
}

func TestQueueBeadEventWriteFailure(t *testing.T) {
	t.Parallel()
	r := NewRepo(filepath.Join(t.TempDir(), "sample"), nil)
	blockEventWrites(t, r)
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
	if got := out.String(); strings.Count(got, "sample sample-a: record "+events.BeadQueued+":") != 1 {
		t.Errorf("want one queue event failure in dispatcher log, got %q", got)
	}
}
