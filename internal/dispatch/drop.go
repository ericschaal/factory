package dispatch

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/filelock"
	"github.com/ericschaal/factory/internal/github"
	"github.com/ericschaal/factory/internal/notify"
	"github.com/ericschaal/factory/internal/pipeline"
)

// drop is the lead's drop: /drop or an escalation's Stop button. It requests
// the drop, which the tick carries out.
func (d *Dispatcher) drop(ctx context.Context, r *Repo, id string) string {
	tag := notify.Tag(r.Name, id)
	b, step, err := requestDrop(ctx, r, id, "", func(b *beads.Bead) bool { return d.runOf(r, b) != nil })
	switch {
	case err != nil:
		return tag + ": " + err.Error()
	case step == pipeline.DropClosed:
		return tooLateToDrop(tag, b)
	case step == pipeline.DropStopRun:
		return fmt.Sprintf("%s: drop under way; stopping its run %s.", tag, b.Assignee)
	case step == pipeline.DropWaitRun:
		return fmt.Sprintf("%s: drop under way; it waits for %s to let go of the bead.", tag, b.Assignee)
	}
	return tag + ": drop under way."
}

// Drop is factory drop: the lead's drop from the terminal. It writes the
// same request as /drop, for the dispatcher to carry out. A closed bead is
// no error: the message says why it cannot be dropped. A non-empty seen
// refuses a bead that changed since (see requestDrop).
func Drop(ctx context.Context, r *Repo, id, seen string) (string, error) {
	tag := notify.Tag(r.Name, id)
	// Only the dispatcher knows its live runs; here only DropClosed matters.
	b, step, err := requestDrop(ctx, r, id, seen, func(*beads.Bead) bool { return false })
	if err != nil {
		return "", err
	}
	if step == pipeline.DropClosed {
		return tooLateToDrop(tag, b), nil
	}
	when := "on its next tick"
	if !Running() {
		when = "when factory run starts"
	}
	return tag + ": drop requested; the dispatcher checks its PR and processes the request " + when + ".", nil
}

// requestDrop reads bead id and, unless it is closed, writes the lead's drop
// request on it in one update and logs drop.requested when it was not already
// requested. When seen is non-empty, a bead whose content (pipeline.Hash)
// differs, or whose status or assignee changes before the write, is refused
// with pipeline.ErrStale. live says whether a claim is a live run of the
// caller. It returns the bead as read and what DropRequest decided.
func requestDrop(ctx context.Context, r *Repo, id, seen string, live func(*beads.Bead) bool) (*beads.Bead, pipeline.DropStep, error) {
	b, err := r.BD.Show(ctx, id)
	if err != nil {
		return nil, 0, err
	}
	// The lookup may accept a shorthand. Both paths must lock the same ID.
	id = b.ID
	lock, err := r.tryMergeDrop(id)
	if errors.Is(err, filelock.ErrLocked) {
		return nil, 0, errors.New("a merge or another drop is in progress; try Drop again after it finishes")
	}
	if err != nil {
		return nil, 0, fmt.Errorf("lock the bead to request Drop: %w", err)
	}
	defer lock.Close()
	b, err = r.BD.Show(ctx, id)
	if err != nil {
		return nil, 0, err
	}
	if seen != "" && pipeline.Hash(b) != seen {
		return b, 0, fmt.Errorf("%s: %w; nothing was dropped, look again", id, pipeline.ErrStale)
	}
	step := pipeline.DropRequest(b, live(b))
	if step == pipeline.DropClosed {
		return b, step, nil
	}
	s, _, _ := pipeline.LoadState(b) // a bead whose state cannot be read is dropped all the same
	u, _, err := lifecycleMove(b, s, pipeline.LifecycleAction{Kind: pipeline.MoveDropRequest})
	if err != nil {
		return b, 0, fmt.Errorf("%s: %w", id, err)
	}
	if seen != "" {
		// bd's guards need a field to write: the move's status, unchanged.
		u.IfAssignee, u.IfStatus = beads.Ptr(b.Assignee), b.Status
	} else {
		// Unguarded, a status write could undo a claim made since the read.
		u.Status = ""
		if len(u.Add) == 0 {
			return b, step, nil // requested already
		}
	}
	if err := r.BD.Update(ctx, id, "", u); err != nil {
		if seen != "" && errors.Is(err, beads.ErrGuard) {
			return b, 0, fmt.Errorf("%s: %w; nothing was dropped, look again", id, pipeline.ErrStale)
		}
		return nil, 0, err
	}
	if !b.Has(beads.DropRequested) {
		_ = r.Log.Add(events.Event{Bead: id, Title: b.Title, Event: events.DropRequested, Detail: b.Stage()})
	}
	return b, step, nil
}

// tooLateToDrop says why closed bead b, tagged tag, cannot be dropped.
func tooLateToDrop(tag string, b *beads.Bead) string {
	switch pipeline.ClosedAs(b.CloseReason) {
	case pipeline.ClosedMerged:
		return tag + " already merged: too late to drop it."
	case pipeline.ClosedDropped:
		return tag + " is already dropped."
	}
	return tag + " is already closed: " + oneLine(b.CloseReason, 160)
}

// dropRequested carries out the drop requests on beads in any status but
// closed, before anything else is observed, so nothing merges, moves or
// starts on a bead the lead dropped. Any live run on the bead is stopped,
// once; its end frees any claim it holds (finish) and a later tick drops the
// bead. Another claim is waited for. The lead hears once when a drop is done
// (a dropped bead is closed and no longer listed), and once per distinct error
// while it fails. bs are the beads the tick listed with drop-requested, after
// recovery; it returns them as listed.
func (d *Dispatcher) dropRequested(ctx context.Context, r *Repo, bs []beads.Bead) []beads.Bead {
	for i := range bs {
		b := &bs[i]
		live := d.runsOn(r, b.ID)
		switch pipeline.DropRequest(b, len(live) > 0) {
		case pipeline.DropNow:
		case pipeline.DropStopRun:
			for _, lr := range live {
				if !lr.dropped {
					lr.dropped = true
					d.logf("%s %s: drop requested, stopping run %s", r.Name, b.ID, lr.id)
					go lr.run.Kill()
				}
			}
			continue
		default:
			continue
		}
		s, stateErr := r.state(ctx, b)
		if stateErr != nil {
			// Still dropped: the PR is found by its branch instead.
			d.logf("%s %s: drop: %v", r.Name, b.ID, stateErr)
		}
		pr, err := r.findPR(ctx, b, s.PR)
		if err != nil {
			d.dropFailed(ctx, r, b, err)
			continue
		}
		dropped, dependents, err := d.dropBead(ctx, r, pipeline.View{Bead: b, State: s, PR: pr}, stateErr, pipeline.LeadDrop)
		if err != nil {
			d.dropFailed(ctx, r, b, err)
			continue
		}
		if dropped {
			n := notify.Notice{Kind: notify.Dropped, Repo: r.Name, Bead: b.ID, Title: b.Title, Line: "Dropped, as you asked.", Body: dependents}
			if pr != nil {
				n.Link = pr.URL
			}
			d.send(ctx, n.Message())
		}
	}
	return bs
}

// dropBead is the one drop step: close the bead's PR with a comment if it
// is open, remove the workspace and branches, take the beads it blocks out of
// the queue (unreadyDependents), close the bead as dropped for why, and strip
// its pipeline labels: those the next tick does not need to retry the drop
// before the close (pipeline.DropLabelsBeforeClose), the rest after, read
// from the closed bead. A PR that
// merged first is closed out as merged instead, and dropped is false; unless
// stateErr says v.State was not read, as the close-out would file none of its
// follow-ups: then the bead is left alone, request and all, and the lead told
// (unreadable). Each step can run twice, and the bead closes last, so a drop
// that stopped halfway is finished by the next one. dependents are the lines
// for the lead's notice about the beads it blocks, none when it blocks
// nothing open.
func (d *Dispatcher) dropBead(ctx context.Context, r *Repo, v pipeline.View, stateErr error, why string) (dropped bool, dependents []string, err error) {
	b, pr := v.Bead, v.PR
	if pr != nil && pr.State == github.PROpen {
		if err := r.GH.ClosePR(ctx, pr.Number, "Closed: the bead "+b.ID+" was dropped ("+why+")."); err != nil {
			// It may have merged under us: read it again.
			if pr, err2 := r.GH.PR(ctx, pr.URL); err2 == nil && pr.State == github.PRMerged {
				v.PR = pr
			} else {
				return false, nil, err
			}
		}
	}
	if _, ok := pipeline.DropPR(v.PR, why).(pipeline.PostMerge); ok {
		if stateErr != nil {
			d.unreadable(ctx, r, b, stateErr)
			return false, nil, nil
		}
		return false, nil, d.mergedFirst(ctx, r, v)
	}
	branch, link := "bead/"+b.ID, ""
	if pr != nil {
		branch, link = pr.HeadRefName, pr.URL
	}
	if err := d.removeBead(ctx, r, b.ID, branch); err != nil {
		d.logf("%s %s: cleanup: %v", r.Name, b.ID, err)
	}
	dependents, err = d.unreadyDependents(ctx, r, b)
	if err != nil {
		return false, nil, err
	}
	if err := d.unblock(ctx, r, b); err != nil {
		return false, nil, err
	}
	before := pipeline.DropLabelsBeforeClose(b)
	if len(before) > 0 {
		if err := r.BD.Update(ctx, b.ID, actorDispatcher, beads.Update{Remove: before}); err != nil {
			return false, nil, err
		}
	}
	if err := r.BD.Close(ctx, b.ID, actorDispatcher, pipeline.DroppedReason(why)); err != nil {
		return false, nil, err
	}
	// The rest go from the bead as it is now, closed: the lead's drop request
	// can land after b was listed (a PR closed on GitHub drops the bead
	// too), and a closed bead takes no new request.
	closed, err := r.BD.Show(ctx, b.ID)
	if err != nil {
		d.logf("%s %s: strip labels: %v", r.Name, b.ID, err)
	} else if after := pipeline.DropLabels(closed); len(after) > 0 {
		if err := r.BD.Update(ctx, b.ID, actorDispatcher, beads.Update{Remove: after}); err != nil {
			d.logf("%s %s: strip labels: %v", r.Name, b.ID, err)
		}
	}
	_ = r.Log.Add(events.Event{Bead: b.ID, Title: b.Title, Event: events.BeadClosed, Detail: "dropped", Link: link})
	return true, dependents, nil
}

// mergedFirst closes out a bead whose PR merged before its drop: the drop
// request goes, and the lead hears why on that write, so once; then
// postMerge, which a later tick finishes if it stops halfway.
func (d *Dispatcher) mergedFirst(ctx context.Context, r *Repo, v pipeline.View) error {
	b := v.Bead
	if b.Has(beads.DropRequested) {
		if err := r.BD.Update(ctx, b.ID, actorDispatcher, beads.Update{Remove: []string{beads.DropRequested}}); err != nil {
			return err
		}
		d.send(ctx, notify.Message{Thread: notify.Tag(r.Name, b.ID),
			Text: notify.Tag(r.Name, b.ID) + " merged before the drop could close its PR " + v.PR.URL + ", so it was not dropped."})
	}
	d.postMerge(ctx, r, v)
	return nil
}

// unblock removes b's own blocks links to beads that are still open: bd
// refuses to close a bead an open bead blocks, and a dropped bead waits on
// nothing. Its links to closed beads stay, as history; the beads b blocks
// are unreadyDependents' business.
func (d *Dispatcher) unblock(ctx context.Context, r *Repo, b *beads.Bead) error {
	deps, err := r.BD.Deps(ctx, b.ID)
	if err != nil {
		return err
	}
	for _, dep := range deps {
		if dep.Type != "blocks" {
			continue
		}
		on, err := r.BD.Show(ctx, dep.DependsOn)
		if err != nil {
			return err
		}
		if on.Status == beads.StatusClosed {
			continue
		}
		if err := r.BD.Unblock(ctx, actorDispatcher, b.ID, dep.DependsOn); err != nil {
			return err
		}
	}
	return nil
}

// unreadyDependents sends each bead that b blocks back to Shaping (its
// stage:implement off, and refinement's mark, so its spec is shaped again)
// when nothing has started (pipeline.DropDependent), in a write guarded on it
// still being open and unassigned, while b is still open and so still blocks
// them. A dependent claimed in between is left as it is; one the move table
// refuses fails the drop, so b stays open and blocks it. Each put-back is
// logged (events.BeadUnreadied), so a retry of a drop that failed later still
// names it. It returns a line for each bead put back and each left, for the
// lead to re-plan or drop.
func (d *Dispatcher) unreadyDependents(ctx context.Context, r *Repo, b *beads.Bead) ([]string, error) {
	blocked, err := r.BD.Blocks(ctx, b.ID)
	if err != nil {
		return nil, err
	}
	var lines []string
	for _, x := range blocked {
		dep, err := r.BD.Show(ctx, x.ID)
		if err != nil {
			return nil, err
		}
		step := pipeline.DropDependent(dep, r.Log.Seen(dep.ID, events.BeadUnreadied, b.ID))
		putBack := fmt.Sprintf("Not ready any more, as it builds on this: %s %q", dep.ID, dep.Title)
		switch step {
		case pipeline.DependentUnreadied:
			lines = append(lines, putBack)
		case pipeline.DependentUnready:
			s, _, _ := pipeline.LoadState(dep) // one that cannot be read is put back all the same
			u, _, err := lifecycleMove(dep, s, pipeline.LifecycleAction{Kind: pipeline.MoveUnready})
			if err != nil {
				// Closing b would let it start as it stands: the drop waits
				// until the lead mends it.
				return nil, fmt.Errorf("cannot take %s, which builds on it, out of the queue: %w", dep.ID, err)
			}
			// bd's guards need a field to write: the move's status, open.
			u.IfAssignee, u.IfStatus = beads.Ptr(""), beads.StatusOpen
			switch err := r.BD.Update(ctx, dep.ID, actorDispatcher, u); {
			case errors.Is(err, beads.ErrGuard):
				step = pipeline.DependentLeave // claimed since it was read
			case err != nil:
				return nil, err
			default:
				if err := r.Log.Add(events.Event{Bead: dep.ID, Title: dep.Title, Event: events.BeadUnreadied, Detail: b.ID}); err != nil {
					d.logf("%s %s: log: %v", r.Name, dep.ID, err)
				}
				lines = append(lines, putBack)
			}
		}
		if step == pipeline.DependentLeave {
			where := strings.TrimSpace(strings.TrimPrefix(dep.Stage(), "stage:") + " " + dep.Status)
			if dep.Assignee != "" {
				where += ", held by " + dep.Assignee
			}
			lines = append(lines, fmt.Sprintf("Left as it is (%s): %s %q", where, dep.ID, dep.Title))
		}
	}
	if len(lines) > 0 {
		lines = append(lines, "Re-plan or drop them.")
	}
	return lines, nil
}

// dropFailed logs a drop that failed and tells the lead once per distinct
// error: the drop is tried again each tick and the bead waits meanwhile.
func (d *Dispatcher) dropFailed(ctx context.Context, r *Repo, b *beads.Bead, err error) {
	d.logf("%s %s: drop: %v", r.Name, b.ID, err)
	detail := oneLine(err.Error(), 160)
	d.noticeOnce(ctx, r,
		events.Event{Bead: b.ID, Title: b.Title, Event: events.DropFailed, Detail: detail},
		notify.Notice{Kind: notify.Failed, Repo: r.Name, Bead: b.ID, Title: b.Title,
			Line: "Your drop failed: " + detail,
			Body: []string{"The factory tries it again each tick; until it goes through, the bead waits."}})
}
