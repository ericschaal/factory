package dispatch

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
)

func planEditUpdate(b *beads.Bead, s pipeline.State, spec beads.Spec, w runrec.Write) (beads.Update, pipeline.State, []string, error) {
	next := &beads.Bead{Title: spec.Title, Description: spec.Description, Design: spec.Design,
		AcceptanceCriteria: spec.Acceptance, Labels: spec.Labels}
	u, s, err := lifecycleMove(b, s, pipeline.LifecycleAction{Kind: pipeline.MoveChange, Spec: next, Planning: w.Planning})
	if err != nil {
		return u, s, nil, err
	}
	u.IfStatus, u.IfAssignee, u.IfRevision = b.Status, beads.Ptr(""), b.Revision
	u.Text = &beads.Text{Title: spec.Title, Description: spec.Description, Acceptance: spec.Acceptance, Design: spec.Design,
		Priority: spec.Priority, Type: spec.Type, Parent: spec.Parent}
	return u, s, pipeline.Respec(b, next), nil
}

func writePlanEdit(ctx context.Context, r *Repo, b *beads.Bead, s pipeline.State, start bool) error {
	if b.Revision == "" {
		return fmt.Errorf("bd did not report the bead revision")
	}
	u := beads.Update{IfRevision: b.Revision, State: s}
	if start {
		u.IfAssignee, u.IfStatus = beads.Ptr(""), b.Status
		u.Add = []string{pipeline.PlanEditPending}
	}
	return r.BD.Update(ctx, b.ID, actorDispatcher, u)
}

func (d *Dispatcher) recoverPlanEdits(ctx context.Context, r *Repo, all []beads.Bead) {
	for _, b := range all {
		if !b.Has(pipeline.PlanEditPending) || b.Has(beads.DropRequested) {
			continue
		}
		unlock, err := r.lockBacklog(ctx)
		if err == nil {
			err = resumePlanEdit(ctx, r, b.ID, d.Now(), func(err error) {
				d.logf("%s %s: plan edit committed, %v", r.Name, b.ID, err)
			})
			unlock()
		}
		if err != nil {
			d.logf("%s %s: recover plan edit: %v", r.Name, b.ID, err)
		}
	}
}

// The caller of resumePlanEdit holds the backlog lock. The
// pending marker and spec are replaced in the same revision-guarded update.
func resumePlanEdit(ctx context.Context, r *Repo, id string, now time.Time, warn func(error)) error {
	var justWritten string
	for {
		b, s, err := r.read(ctx, id)
		if err != nil {
			return err
		}
		if b.Status == beads.StatusClosed || b.Has(beads.DropRequested) {
			return nil
		}
		edit := s.PlanEdit
		if edit == nil {
			if b.Has(pipeline.PlanEditPending) {
				return fmt.Errorf("plan edit marker has no recovery record")
			}
			return nil
		}
		if !b.Has(pipeline.PlanEditPending) || b.Revision == "" {
			return fmt.Errorf("plan edit requires its pending marker and a bead revision")
		}
		target, written, conflict := edit.Next(b)
		if conflict != nil {
			if edit.Conflict == conflict.Error() {
				return nil
			}
			edit.Conflict = conflict.Error()
			return errors.Join(conflict, writePlanEdit(ctx, r, b, s, false))
		}
		switch {
		case target == "":
			return finishPlanEdit(ctx, r, b, s, now, warn)
		case written:
			edit.Applied++
			edit.Conflict = ""
			if err := writePlanEdit(ctx, r, b, s, false); err != nil {
				return err
			}
			justWritten = ""
		case justWritten == target:
			return fmt.Errorf("dependency on %s was not confirmed", target)
		default:
			if err := r.BD.BlockOn(ctx, actorDispatcher, id, []string{target}); err != nil {
				return fmt.Errorf("block on %s: %w", target, err)
			}
			justWritten = target
		}
	}
}

func finishPlanEdit(ctx context.Context, r *Repo, b *beads.Bead, s pipeline.State, now time.Time, warn func(error)) error {
	edit := s.PlanEdit
	original := *b
	original.Labels = slices.DeleteFunc(slices.Clone(b.Labels), func(l string) bool { return l == pipeline.PlanEditPending })
	s.PlanEdit = nil
	u, s, respec, err := planEditUpdate(&original, s, edit.Spec, edit.Record)
	if err != nil {
		return err
	}
	u.Remove = append(u.Remove, pipeline.PlanEditPending)
	return commitPlanEdit(ctx, r, b.ID, s, &edit.Record, u, respec, now, warn)
}

// commitPlanEdit commits planEditUpdate's update u of bead id and logs the
// labels respec it took off. warn hears each history write that failed after
// the commit, named by what it was to record.
func commitPlanEdit(ctx context.Context, r *Repo, id string, s pipeline.State, w *runrec.Write, u beads.Update, respec []string, now time.Time, warn func(error)) error {
	_, err := r.commit(ctx, id, actorDispatcher, s, w, u, now, func(err error) {
		warn(fmt.Errorf("record comment: %w", err))
	})
	if err != nil || len(respec) == 0 {
		return err
	}
	if err := r.Log.Add(events.Event{Bead: id, Title: u.Text.Title, Event: events.BeadRespecced, Detail: strings.Join(respec, " ")}); err != nil {
		warn(fmt.Errorf("record %s: %w", events.BeadRespecced, err))
	}
	return nil
}
