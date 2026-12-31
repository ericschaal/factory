package dispatch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/events"
)

type leftoverStore struct {
	beadStore
	err error
}

func (s *leftoverStore) Show(_ context.Context, id string) (*beads.Bead, error) {
	if id == "t-missing" {
		return nil, fmt.Errorf("show: %w", beads.ErrNotFound)
	}
	if s.err != nil {
		return nil, s.err
	}
	return &beads.Bead{ID: id, Status: beads.StatusClosed}, nil
}

func TestCleanLeftoversRetriesFailedLookup(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	r := NewRepo(t.TempDir(), nil)
	run(t, r.Path, "git", "init", "-q")
	store := &leftoverStore{err: errors.New("store offline")}
	r.BD = store
	ws := newFakeWorkspace(t.TempDir())
	var out bytes.Buffer
	d := &Dispatcher{Out: &out, Workspace: ws}
	retry, missing := beadWS(r, "t-retry"), beadWS(r, "t-missing")
	for _, id := range []string{retry, missing} {
		if err := ws.Make(t.Context(), id); err != nil {
			t.Fatal(err)
		}
	}
	d.cleanLeftovers(t.Context(), r, nil)
	if !ws.exists(retry) || !ws.exists(missing) {
		t.Fatal("removed a workspace without a successful lookup")
	}
	log := out.String()
	if !strings.Contains(log, r.Name+" t-retry: lookup for cleanup: store offline") || strings.Count(log, "\n") != 1 {
		t.Errorf("unexpected cleanup log:\n%s", log)
	}
	store.err = nil
	d.cleanLeftovers(t.Context(), r, nil)
	if ws.exists(retry) || !ws.exists(missing) {
		t.Errorf("want only the missing bead's workspace left, log:\n%s", out.String())
	}
}

type recoveryListStore struct {
	completionStore
	listed bool
}

func (s *recoveryListStore) List(_ context.Context, status, _ string) ([]beads.Bead, error) {
	if status != "" {
		return nil, errors.New("pending unavailable")
	}
	if s.listed {
		return nil, errors.New("refresh failed")
	}
	s.listed = true
	return []beads.Bead{*s.bead}, nil
}

func TestTickRepoKeepsListAfterRecoveryReadFailure(t *testing.T) {
	r := NewRepo(t.TempDir(), defaultRepo())
	b := &beads.Bead{
		ID: "t-lost", Status: beads.StatusInProgress, Assignee: "factory-lost",
		Labels: []string{beads.StageImplement}, CreatedAt: time.Now(),
	}
	r.Log.First = b.CreatedAt.Add(-time.Hour)
	r.BD = &recoveryListStore{completionStore: completionStore{bead: b}}
	var out bytes.Buffer
	d := New(&config.Global{}, []*Repo{r}, nil, nil, &out)
	d.Control = config.ControlFile(filepath.Join(r.Path, "control.json"))
	d.tickRepo(t.Context(), r, &config.Control{})
	if !strings.Contains(out.String(), r.Name+": bd list after recovery: refresh failed") {
		t.Errorf("missing relist error:\n%s", out.String())
	}
	if !r.Log.SeenEvent(b.ID, events.BeadFiled) {
		t.Errorf("did not notice %s from the original list", b.ID)
	}
}
