package dispatch

import (
	"context"
	"encoding/json"

	"github.com/ericschaal/factory/internal/pipeline"
)

// TurnsKey is where a repo's queue keeps its turns (pipeline.Turns), in its
// beads' key-value store.
const TurnsKey = "factory.queue"

// loadTurns reads r's queue turns; a repo whose queue never took a turn, or
// whose turns no longer read, starts again from the zero ones.
func loadTurns(ctx context.Context, r *Repo) (pipeline.Turns, error) {
	raw, found, err := r.BD.KVGet(ctx, TurnsKey)
	if err != nil || !found {
		return pipeline.Turns{}, err
	}
	var t pipeline.Turns
	if json.Unmarshal([]byte(raw), &t) != nil {
		return pipeline.Turns{}, nil
	}
	return t, nil
}

func storeTurns(ctx context.Context, r *Repo, t pipeline.Turns) error {
	out, err := json.Marshal(t)
	if err != nil {
		return err
	}
	return r.BD.KVSet(ctx, TurnsKey, string(out))
}
