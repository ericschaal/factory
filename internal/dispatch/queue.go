package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/github"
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

// emptySeen says what a lead's action does with no view of the bead to check
// ("" for seen).
type emptySeen bool

const (
	emptySeenSkips   emptySeen = true  // the check is skipped, for the CLI
	emptySeenRefused emptySeen = false // the bead is refused as changed
)

// lockSeen takes r's Backlog lock, reads bead id and checks it is the bead
// the lead saw (seen, its pipeline.Hash). A bead that changed since is
// refused with pipeline.ErrStale and stale, the action's words for what did
// not happen. The caller holds the lock until it calls unlock; on an error
// the lock is already released.
func (r *Repo) lockSeen(ctx context.Context, id, seen string, empty emptySeen, stale string) (b *beads.Bead, unlock func(), err error) {
	unlock, err = r.lockBacklog(ctx)
	if err != nil {
		return nil, nil, err
	}
	b, err = r.BD.Show(ctx, id)
	if err != nil {
		unlock()
		return nil, nil, err
	}
	if (seen != "" || empty == emptySeenRefused) && pipeline.Hash(b) != seen {
		unlock()
		return nil, nil, fmt.Errorf("%s: %w; %s", id, pipeline.ErrStale, stale)
	}
	return b, unlock, nil
}

// Queue is the lead's Queue it on a Backlog bead (pipeline.DecideQueue): a
// shaped one takes its stage, and the risks it names are allowed, in one
// guarded write; a bead that adopts a branch has the branch's PR found or
// opened first; any other waits for refinement to shape it, with the lead's
// request on it (requestQueue). It says what it did. seen is the
// bead's content (pipeline.Hash) as the lead saw it on the board: a bead
// that changed since is refused, so the lead never allows what they did
// not see. "" skips that check, for factory queue.
func Queue(ctx context.Context, r *Repo, id, seen string) (string, error) {
	b, unlock, err := r.lockSeen(ctx, id, seen, emptySeenSkips, "nothing was written, look again")
	if err != nil {
		return "", err
	}
	defer unlock() // through the guarded write
	s, err := r.state(ctx, b)
	if err != nil {
		return "", err
	}
	m, err := pipeline.DecideQueue(b, s)
	switch {
	case err != nil:
		return "", fmt.Errorf("%s cannot be queued: %w", id, err)
	case m.Request:
		return requestQueue(ctx, r, b, s)
	}
	w := runrec.Write{Run: newID(runrec.RunPrefix+"select-", time.Now()), Skill: runrec.SkillPlan, Mode: "select", Model: "none",
		Started: time.Now(), Ended: time.Now(), Outcome: m.Stage, Handoff: "the lead queued it"}
	return giveStage(ctx, r, b, s, pipeline.MoveLeadQueue, m.Stage, w, events.BeadSelected, r.leadEvent)
}

// requestQueue is the lead's Queue it on bead b, with state s, that
// refinement must shape first: it goes to Shaping with the lead's request on
// it (pipeline.MoveQueueRequest), and the dispatcher queues it once shaped
// (pipeline.Requested).
func requestQueue(ctx context.Context, r *Repo, b *beads.Bead, s pipeline.State) (string, error) {
	u, _, err := lifecycleMove(b, s, pipeline.LifecycleAction{Kind: pipeline.MoveQueueRequest})
	if err != nil {
		return "", fmt.Errorf("%s cannot be queued: %w", b.ID, err)
	}
	u.IfAssignee, u.IfStatus, u.IfRevision = beads.Ptr(""), b.Status, b.Revision
	if err := r.BD.Update(ctx, b.ID, "", u); errors.Is(err, beads.ErrGuard) {
		return "", fmt.Errorf("%s: %w; queue request was skipped", b.ID, pipeline.ErrStale)
	} else if err != nil {
		return "", err
	}
	r.leadEvent(events.Event{Bead: b.ID, Title: b.Title, Event: events.QueueAsked})
	return fmt.Sprintf("%s goes to be shaped: %s.\nIt joins the queue once refinement has shaped it; a risk it names waits for your Approve.", b.ID, b.Title), nil
}

// Approve is the lead's yes to the risks shaped bead id names
// (pipeline.DecideApprove): they are marked approved, and the bead then
// joins the queue on its fair-share turn, like a bead that names none
// (pipeline.Queueable). seen is the bead's content as the lead saw it, as
// for Queue; "" skips that check.
func Approve(ctx context.Context, r *Repo, id, seen string) (string, error) {
	b, unlock, err := r.lockSeen(ctx, id, seen, emptySeenSkips, "nothing was written, look again")
	if err != nil {
		return "", err
	}
	defer unlock() // through the guarded write
	risks, err := pipeline.DecideApprove(b)
	if err != nil {
		return "", fmt.Errorf("%s %w", id, err)
	}
	s, err := r.state(ctx, b)
	if err != nil {
		return "", err
	}
	u, _, err := lifecycleMove(b, s, pipeline.LifecycleAction{Kind: pipeline.MoveApprove})
	if err != nil {
		return "", fmt.Errorf("%s cannot be approved: %w", id, err)
	}
	u.IfAssignee, u.IfStatus, u.IfRevision = beads.Ptr(""), b.Status, b.Revision
	if err := r.BD.Update(ctx, id, "", u); errors.Is(err, beads.ErrGuard) {
		return "", fmt.Errorf("%s: %w; approval was skipped", id, pipeline.ErrStale)
	} else if err != nil {
		return "", err
	}
	words := beadtype.RiskWords(b.Labels)
	r.leadEvent(events.Event{Bead: id, Title: b.Title, Event: events.BeadApproved, Detail: strings.Join(risks, ", ")})
	return fmt.Sprintf("%s approved: %s.\nAllowed: it %s.\nIt joins the queue on its turn.", id, b.Title, strings.Join(words, "; it ")), nil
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
	s, err := r.state(ctx, b)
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
	return giveStage(ctx, r, b, s, pipeline.MoveQueue, stage, w, events.BeadQueued, func(ev events.Event) {
		d.recordBeadEvent(r, ev)
	})
}

// giveStage gives Backlog bead b, with state s, its stage by move kind
// (pipeline.MoveLeadQueue or pipeline.MoveQueue) in one write guarded on its
// status and on nobody holding it, recorded as w and logged as ev; a bead
// that adopts a branch has the branch's PR found or opened first.
func giveStage(ctx context.Context, r *Repo, b *beads.Bead, s pipeline.State, kind pipeline.MoveKind, stage string, w runrec.Write, ev string, record func(events.Event)) (string, error) {
	id := b.ID
	u, s, err := lifecycleMove(b, s, pipeline.LifecycleAction{Kind: kind})
	if err != nil {
		return "", fmt.Errorf("%s cannot be queued: %w", id, err)
	}
	if !slices.Contains(u.Add, stage) {
		return "", fmt.Errorf("%s cannot be queued: the move gives it %v, not %s", id, u.Add, stage)
	}
	u.IfAssignee, u.IfStatus, u.IfRevision = beads.Ptr(""), b.Status, b.Revision
	if branch := b.Adopts(); branch != "" {
		pr, err := adopt(ctx, r, branch, b.ID, b.Title, b.Description, b.AcceptanceCriteria)
		if errors.Is(err, errPRNotOpen) {
			return "", fmt.Errorf("%s cannot be queued: %w; drop it, or change it without the branch", id, err)
		} else if err != nil {
			return "", err
		}
		w.Mode, w.PR, w.Head = "adopt", pr.URL, pr.HeadRefOid
		w.Handoff = "the lead queued it; adopted branch " + branch
	}
	if _, err := r.commit(ctx, id, actorDispatcher, s, &w, u, time.Now(), func(err error) {
		slog.Warn("write queue record comment", "repo", r.Name, "bead", id, "error", err)
	}); errors.Is(err, beads.ErrGuard) {
		return "", fmt.Errorf("%s: %w; bead was not queued", id, pipeline.ErrStale)
	} else if err != nil {
		return "", err
	}
	record(events.Event{Bead: id, Title: b.Title, Event: ev, Detail: stage})
	out := fmt.Sprintf("%s queued: %s, at %s.", id, b.Title, stage)
	if risks := beadtype.RiskWords(b.Labels); len(risks) > 0 {
		out += "\nAllowed: it " + strings.Join(risks, "; it ") + "."
	}
	return out, nil
}

// errPRNotOpen is adopt's error when the branch's PR is closed or merged: a
// lasting state, so retrying the adoption cannot help.
var errPRNotOpen = errors.New("adopt only open work")

// adopt finds the branch's open PR, or opens one for bead id with its
// acceptance criteria marked as inferred. The branch itself is left as it is.
func adopt(ctx context.Context, r *Repo, branch, id, title, description, acceptance string) (*github.PR, error) {
	pr, err := r.GH.FindPR(ctx, branch)
	if err != nil {
		return nil, err
	}
	if pr != nil && pr.State == github.PROpen {
		return pr, nil
	}
	if pr != nil {
		return nil, fmt.Errorf("branch %s's PR #%d is %s; %w", branch, pr.Number, strings.ToLower(pr.State), errPRNotOpen)
	}
	body := fmt.Sprintf("Bead: %s — %s\n\n%s\n\n## Acceptance criteria (inferred from the branch)\n%s", id, title,
		strings.TrimSpace(description), acceptance)
	return r.GH.CreatePR(ctx, branch, r.Branch(), title, body)
}
