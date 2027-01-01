package dispatch

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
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

func (d *Dispatcher) queuePolicy() pipeline.QueuePolicy {
	g := d.Global()
	return pipeline.QueuePolicy{Slots: min(g.Cap, g.RepoCap), PathScheduling: g.PathScheduling}
}

// autoQueue puts the shaped beads that may join the queue by themselves in
// it: first those the lead asked to queue (pipeline.Requested), at once and
// with no turn taken; then, on a tick that queued none of those, the rest
// (pipeline.AutoQueue) while it has room, keeping the queue's turns for the
// next tick. A bead that falls short of the bar is logged once a day (each
// tick while the event log cannot be written) and left for refinement or the
// lead, and takes no turn (each candidate is read in full to check it). A
// failed join ends this tick's turns, so its level is not charged for it.
// Without the turns, nothing joins this tick; starts do not need them.
func (d *Dispatcher) autoQueue(ctx context.Context, r *Repo, notClosed []beads.Bead) {
	var cands []beads.Bead
	for i := range notClosed {
		b := &notClosed[i]
		if !pipeline.Queueable(b) {
			cands = append(cands, *b)
			continue
		}
		full, err := r.BD.Show(ctx, b.ID) // the list leaves out the spec
		if err == nil {
			_, err = pipeline.QueueStage(full)
		}
		if err != nil {
			day := d.Now().Format("2006-01-02")
			first, logErr := r.Log.Once(events.Event{Bead: b.ID, Event: events.QueueRefused, Detail: err.Error() + " (" + day + ")"})
			if logErr != nil {
				d.logf("%s %s: %v; record %s: %v", r.Name, b.ID, err, events.QueueRefused, logErr)
			} else if first {
				d.logf("%s %s: %v", r.Name, b.ID, err)
			}
			continue
		}
		cands = append(cands, *b)
	}
	requested := false
	for _, id := range pipeline.Requested(cands) {
		out, err := d.queueBead(ctx, r, id, d.Now(), "shaped, and the lead had queued it: it joined the queue")
		if err != nil {
			d.logf("%s %s: %v", r.Name, id, err)
		}
		requested = requested || out != ""
	}
	if requested {
		return // the list no longer shows what is in the queue
	}
	if !slices.ContainsFunc(cands, func(b beads.Bead) bool { return pipeline.Queueable(&b) }) {
		return
	}
	turns, err := loadTurns(ctx, r)
	if err != nil {
		d.logf("%s: the queue's turns: %v", r.Name, err)
		return
	}
	taken := turns
	for _, t := range pipeline.AutoQueue(cands, d.queuePolicy(), turns) {
		out, err := d.queueBead(ctx, r, t.ID, d.Now(), "shaped, with no risk: it joined the queue")
		if err != nil {
			d.logf("%s %s: %v", r.Name, t.ID, err)
		}
		if err != nil || out == "" {
			break
		}
		taken = t.Turns
	}
	if taken != turns {
		if err := storeTurns(ctx, r, taken); err != nil {
			d.logf("%s: the queue's turns: %v", r.Name, err)
		}
	}
}

// queueBead puts shaped bead id in the queue by itself, if it still may
// (pipeline.Queueable, its covered risks still backed by the stored brief,
// and the bar QueueStage checks): it takes its stage in
// the same guarded write Queue makes, with no risk to allow, recorded with
// handoff.
func (d *Dispatcher) queueBead(ctx context.Context, r *Repo, id string, now time.Time, handoff string) (string, error) {
	unlock, err := r.lockBacklog(ctx) // from the read through the guarded write
	if err != nil {
		return "", err
	}
	defer unlock()
	b, err := r.BD.Show(ctx, id)
	if err != nil {
		return "", err
	}
	s, _, err := pipeline.LoadState(b)
	if err != nil {
		return "", err
	}
	if !pipeline.Queueable(b) {
		return "", nil
	}
	// Past the stage nothing takes a stale covered mark off, and the tick's
	// own removal may have failed: the cover is held against the brief here.
	if lost, err := d.uncoverHeld(ctx, r, b, s); err != nil {
		return "", fmt.Errorf("%s cannot join the queue: its covered risks: %w", id, err)
	} else if len(lost) > 0 {
		return "", nil
	}
	stage, err := pipeline.QueueStage(b)
	if err != nil {
		return "", fmt.Errorf("%s cannot join the queue: %w", id, err)
	}
	w := runrec.Write{Run: newID(runrec.RunPrefix+"queue-", now), Skill: runrec.SkillDispatch, Mode: "queue", Model: "none",
		Started: now, Ended: now, Outcome: stage, Handoff: handoff}
	return giveStage(ctx, r, b, s, pipeline.MoveQueue, stage, w, events.BeadQueued)
}
