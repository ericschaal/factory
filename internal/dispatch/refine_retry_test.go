package dispatch

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/pipeline"
)

type failingIdeaStore struct {
	beadStore
	calls int
}

func (*failingIdeaStore) List(context.Context, string, string) ([]beads.Bead, error) { return nil, nil }
func (s *failingIdeaStore) File(context.Context, string, beads.Spec) (string, error) {
	s.calls++
	return "", errors.New("temporary database failure")
}

type refinementWorkspace struct{ Workspace }

func (refinementWorkspace) RepoDir(string) string           { return "" }
func (refinementWorkspace) InputPath(_, path string) string { return path }
func (refinementWorkspace) Prepare(context.Context, *Repo, string, []string, *agent.Spec, []string) error {
	return nil
}

type ideaBackend struct{ agent.Backend }

func (ideaBackend) Start(context.Context, agent.Spec) (agent.Run, error) { return ideaRun{}, nil }

type ideaRun struct{ agent.Run }

func (ideaRun) Kill() {}
func (ideaRun) Wait() agentrun.Result {
	return agentrun.Result{Structured: []byte(`{"moves":[],"ideas":[{"title":"Improve details","type":"task","description":"An in-scope improvement","urgent":"no","goal":""}],"notes":""}`)}
}

func TestRefineRetriesAfterIdeaWriteFails(t *testing.T) {
	r := NewRepo(t.TempDir(), nil)
	bd := &failingIdeaStore{}
	r.BD = bd
	d := New(&config.Global{}, []*Repo{r}, map[string]agent.Backend{"claude": ideaBackend{}}, nil, nil)
	d.Workspace = refinementWorkspace{}
	brief := contract.Brief{Purpose: "Make the project easier to use."}
	_, failed, _, applied, w := d.refineRound(t.Context(), r, time.Now, "refine-round", "workspace", "claude:sonnet", brief, nil, pipeline.QueuePolicy{Slots: 1})
	if bd.calls != 1 {
		t.Fatalf("file calls = %d, want 1; round report %q", bd.calls, failed)
	}
	fingerprint := pipeline.RoundFingerprint(nil, w.writes, pipeline.QueuePolicy{Slots: 1}, briefPrint(brief))
	last := pipeline.LastRefine{Fingerprint: pipeline.EndFingerprint(applied, w.outdated, fingerprint)}
	if !pipeline.RefineDue(pipeline.RefineNow{Fetched: true, FreeSlot: true, Fingerprint: fingerprint, Last: last, Now: time.Now().Add(24 * time.Hour)}) {
		t.Errorf("failed write suppressed retry; applied=%v, report=%q", applied, failed)
	}
}
