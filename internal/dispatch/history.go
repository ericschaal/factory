package dispatch

import (
	"context"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/runrec"
)

// history returns the bead's history, reading `bd comments` only when the
// bead has comments the cached copy lacks. Comments are append-only (bd has
// no command to edit or delete one), so a cached history with as many
// comments as the bead's comment_count is current. b must come from a list
// or show made this tick: its count is what proves the cache current.
//
// This takes the per-bead `bd comments` call out of a tick where nothing
// changed. Paths that act on a run's outcome keep reading bd directly.
func (r *Repo) history(ctx context.Context, b *beads.Bead) (*runrec.History, error) {
	r.histMu.Lock()
	h := r.hist[b.ID]
	r.histMu.Unlock()
	if h != nil && len(h.Comments) == b.CommentCount {
		return h, nil
	}
	h, err := r.BD.History(ctx, b.ID)
	if err != nil {
		return nil, err
	}
	r.histMu.Lock()
	if r.hist == nil {
		r.hist = map[string]*runrec.History{}
	}
	r.hist[b.ID] = h
	r.histMu.Unlock()
	return h, nil
}
