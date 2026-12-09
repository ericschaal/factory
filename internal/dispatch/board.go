package dispatch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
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

// Beads are r's beads by state. Ready beads and those in Later with no
// stage are read again in full, so the board checks the whole bar and shows the
// content Select, Approve and guarded Drop compare.
func (b boardRepo) Beads(ctx context.Context) ([]pipeline.BoardBead, error) {
	all, err := b.BD.List(ctx, "open,in_progress,blocked,deferred,closed", "")
	if err != nil {
		return nil, err
	}
	now := time.Now()
	titles := map[string]string{}
	for _, x := range all {
		titles[x.ID] = x.Title
	}
	out := []pipeline.BoardBead{}
	for i := range all {
		x := &all[i]
		if x.Type == "epic" || x.Status == beads.StatusClosed && now.Sub(x.UpdatedAt) > pipeline.DoneFor {
			continue
		}
		s, _, _ := pipeline.LoadState(x) // an unreadable state shows no questions
		if x.Status != beads.StatusClosed && x.Stage() == "" && (x.Has(beads.Ready) || x.Status == beads.StatusDeferred || x.Has(beads.SetAside)) {
			full, err := b.BD.Show(ctx, x.ID)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", x.ID, err)
			}
			x = full
		}
		dropFailed := x.Has(beads.DropRequested) && b.Log.SeenEvent(x.ID, events.DropFailed)
		col := pipeline.Column(x, s, dropFailed, now)
		if col == "" {
			continue
		}
		v := pipeline.Board(x, col, now)
		if dropFailed {
			v.DropFailed = true
			v.Signal, v.Tone, v.Needs = pipeline.Signal(x, v)
		}
		v.Epic = titles[x.Parent]
		out = append(out, v)
	}
	return pipeline.BoardDeps(out, all), nil
}

func (b boardRepo) Select(ctx context.Context, id, seen string) (string, error) {
	return Select(ctx, b.Repo, id, seen)
}

func (b boardRepo) Approve(ctx context.Context, id, seen string) (string, error) {
	return Approve(ctx, b.Repo, id, seen)
}

// Bead is one bead in full, with its history: its events and comments,
// newest first.
func (b boardRepo) Bead(ctx context.Context, id string) (pipeline.BeadDetail, error) {
	var (
		x                                *beads.Bead
		s                                pipeline.State
		all                              []beads.Bead
		notes                            []beads.Note
		evs                              []events.Event
		readErr, listErr, noteErr, evErr error
		wg                               sync.WaitGroup
	)
	wg.Go(func() { x, s, readErr = b.read(ctx, id) })
	wg.Go(func() { all, listErr = b.BD.List(ctx, "open,in_progress,blocked,deferred,closed", "") })
	wg.Go(func() { notes, noteErr = b.BD.Comments(ctx, id) })
	wg.Go(func() { evs, evErr = events.Read(events.Path(b.Path)) })
	wg.Wait()
	if err := errors.Join(readErr, listErr, noteErr, evErr); err != nil {
		return pipeline.BeadDetail{}, err
	}
	titles := map[string]string{}
	var children []pipeline.Ref
	for _, o := range all {
		titles[o.ID] = o.Title
		if o.Parent == id {
			children = append(children, pipeline.Ref{ID: o.ID, Title: o.Title})
		}
	}
	now := time.Now()
	dropFailed := x.Has(beads.DropRequested) && b.Log.SeenEvent(id, events.DropFailed)
	col := pipeline.Column(x, s, dropFailed, now)
	if col == "" {
		col = pipeline.ColDone
	}
	d := pipeline.Detail(x, col, s, now, func(id string) string { return titles[id] })
	d.WaitsOn, d.Unlocks = pipeline.BeadLinks(id, all)
	d.Children = children
	if dropFailed {
		d.DropFailed = true
		d.Signal, d.Tone, d.Needs = pipeline.Signal(x, d.BoardBead)
	}
	var es []pipeline.Entry
	for _, e := range evs {
		if e.Bead == id {
			es = append(es, pipeline.Entry{Time: e.Time, What: e.Event, Detail: e.Detail, Link: e.Link})
		}
	}
	var cs []pipeline.Entry
	for _, n := range notes {
		cs = append(cs, pipeline.Entry{Time: n.CreatedAt, Who: n.Author, What: "comment", Detail: n.Text})
	}
	d.History = pipeline.History(es, cs)
	if d.Replanning {
		d.PlannerSince = pipeline.PlannerSince(es)
	}
	return d, nil
}

// Answer answers the question qid the bead waits on: with an option's
// letter or "ok" (Choose), or else with the lead's own words.
func (b boardRepo) Answer(ctx context.Context, id, qid, choice, text string) (string, error) {
	if choice != "" {
		_, msg, err := Choose(ctx, b.Repo, id, qid, choice)
		return msg, err
	}
	if strings.TrimSpace(text) == "" {
		return "", errors.New("say what to do")
	}
	if _, _, err := b.waiting(ctx, id, qid); err != nil {
		return "", err
	}
	return Answer(ctx, b.Repo, id, text)
}

func (b boardRepo) Replan(ctx context.Context, id, seen string, answers []pipeline.LeadAnswer, note string) (string, error) {
	return RequestReplan(ctx, b.Repo, id, seen, answers, note)
}

func (b boardRepo) TakeBack(ctx context.Context, id string) (string, error) {
	return CancelReplan(ctx, b.Repo, id)
}

func (b boardRepo) Park(ctx context.Context, id, seen string) (string, error) {
	return Park(ctx, b.Repo, id, seen)
}

func (b boardRepo) Drop(ctx context.Context, id, seen string) (string, error) {
	return Drop(ctx, b.Repo, id, seen)
}

// Stamp is the event log's size and time, which change with every event.
func (b boardRepo) Stamp() string {
	fi, err := os.Stat(events.Path(b.Path))
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%d@%d", fi.Size(), fi.ModTime().UnixNano())
}
