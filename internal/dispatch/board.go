package dispatch

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/board"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/pipeline"
)

// BoardRepo is repo r as the lead's board reads and moves its beads.
func BoardRepo(r *Repo) board.Repo { return boardRepo{r} }

type boardRepo struct{ *Repo }

func (b boardRepo) Name() string { return b.Repo.Name }

// Beads are r's beads by column. A ready Backlog bead is read again in
// full, so the board checks the whole bar and shows the content Select
// compares.
func (b boardRepo) Beads(ctx context.Context) ([]pipeline.BoardBead, error) {
	all, err := b.BD.List(ctx, "open,in_progress,blocked,deferred,closed", "")
	if err != nil {
		return nil, err
	}
	now := time.Now()
	out := []pipeline.BoardBead{}
	for i := range all {
		x := &all[i]
		col := pipeline.Column(x, now)
		if col == "" {
			continue
		}
		if col == pipeline.ColBacklog && x.Has(beads.Ready) {
			full, err := b.BD.Show(ctx, x.ID)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", x.ID, err)
			}
			x = full
		}
		out = append(out, pipeline.Board(x, col))
	}
	return out, nil
}

func (b boardRepo) Select(ctx context.Context, id, seen string) (string, error) {
	return Select(ctx, b.Repo, id, seen)
}

func (b boardRepo) Drop(ctx context.Context, id string) (string, error) {
	return Drop(ctx, b.Repo, id)
}

// Stamp is the event log's size and time, which change with every event.
func (b boardRepo) Stamp() string {
	fi, err := os.Stat(events.Path(b.Path))
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%d@%d", fi.Size(), fi.ModTime().UnixNano())
}
