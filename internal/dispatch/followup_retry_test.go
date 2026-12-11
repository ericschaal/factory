package dispatch

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
)

type followupRetryStore struct {
	beadStore
	beads      []beads.Bead
	writeFound error
	creates    int
}

func (s *followupRetryStore) List(_ context.Context, status, _ string) ([]beads.Bead, error) {
	if status != beads.StatusAll {
		return nil, errors.New("list excluded closed beads")
	}
	return s.beads, nil
}

func (s *followupRetryStore) File(_ context.Context, _ string, spec beads.Spec) (string, error) {
	s.creates++
	const id = "sample-child"
	s.beads = append(s.beads, beads.Bead{ID: id, Title: spec.Title, Status: beads.StatusOpen, Metadata: spec.Metadata})
	return id, nil
}

func (s *followupRetryStore) Update(context.Context, string, string, beads.Update) error {
	return s.writeFound
}

func (s *followupRetryStore) Comment(context.Context, string, string, string) error { return nil }

func TestFoundFollowupReconcilesClosedBeadAfterLostAcknowledgment(t *testing.T) {
	store := &followupRetryStore{writeFound: errors.New("write to source bead failed")}
	path := t.TempDir()
	r := &Repo{Name: "sample", Path: path, BD: store, Log: events.Open(path, "sample")}
	d := &Dispatcher{Out: io.Discard}
	v := pipeline.View{
		Bead:  &beads.Bead{ID: "sample-source", Status: beads.StatusOpen},
		State: pipeline.State{Found: []runrec.Bead{{Title: "Update guide", DiscoveredFrom: "sample-source"}}},
	}

	if s, _ := d.fileFound(t.Context(), r, v); store.creates != 1 || len(s.Found) != 1 {
		t.Fatalf("first apply created %d beads and has %d pending follow-ups", store.creates, len(s.Found))
	}
	store.beads[0].Status, store.beads[0].Title = beads.StatusClosed, "Guide work completed"
	store.writeFound = nil
	if s, done := d.fileFound(t.Context(), r, v); !done || len(s.Found) != 0 || store.creates != 1 {
		t.Fatalf("retry created %d beads and has %d pending follow-ups, done = %v", store.creates, len(s.Found), done)
	}
}

func TestFoundBeadsRecognizesLegacySourceLinks(t *testing.T) {
	titles, keys := foundBeads([]beads.Bead{
		{Title: "Update guide", Status: beads.StatusClosed, Dependencies: []beads.Dep{{Type: "discovered-from", DependsOn: "source-a"}}},
		{Title: "Unrelated task", Status: beads.StatusClosed},
		{Title: "Open follow-up", Status: beads.StatusOpen},
	})
	if !keys[followupKey("source-a", "Update guide")] || keys[followupKey("source-b", "Update guide")] {
		t.Errorf("legacy follow-ups by source: %v", keys)
	}
	if len(titles) != 1 || !titles["Open follow-up"] {
		t.Errorf("open bead title fallback: %v", titles)
	}
}
