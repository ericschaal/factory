package dispatch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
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

// Read is r's beads on the board, its brief and its idle goals, from one
// listing of its beads and one read of the brief and of the lead's Not yet
// answers, all at once. Non-closed beads are read in full so the board
// checks the whole bar and hashes the same content Queue, Approve and
// guarded Drop compare; closed beads are read in brief for recent Done,
// epic titles, links and idle goals.
func (b boardRepo) Read(ctx context.Context) board.Snapshot {
	var (
		snap                      board.Snapshot
		open, closed              []beads.Bead
		notYet                    map[string]time.Time
		openErr, closedErr, nyErr error
		wg                        sync.WaitGroup
	)
	wg.Go(func() { open, openErr = b.BD.ListFull(ctx, "open,in_progress,blocked,deferred", "") })
	wg.Go(func() { closed, closedErr = b.BD.List(ctx, beads.StatusClosed, "") })
	wg.Go(func() { snap.Brief, snap.BriefErr = LoadBrief(ctx, b.Repo) })
	wg.Go(func() { notYet, nyErr = loadNotYet(ctx, b.Repo) })
	wg.Wait()
	snap.IdleErr = nyErr
	if snap.BeadsErr = errors.Join(openErr, closedErr); snap.BeadsErr != nil {
		return snap
	}
	all := make([]beads.Bead, 0, len(open)+len(closed))
	seen := make(map[string]bool, len(open))
	for _, x := range slices.Concat(open, closed) {
		if !seen[x.ID] {
			seen[x.ID] = true
			all = append(all, x)
		}
	}
	now := time.Now()
	snap.Beads = b.boardBeads(all, now)
	if snap.BriefErr == nil && nyErr == nil {
		snap.Idle = pipeline.IdleGoals(all, snap.Brief, notYet, now)
	}
	return snap
}

// boardBeads are the beads of all on the board at now.
func (b boardRepo) boardBeads(all []beads.Bead, now time.Time) []pipeline.BoardBead {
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
	return pipeline.BoardPlaces(pipeline.BoardDeps(out, all), all)
}

func (b boardRepo) AnswerGoal(ctx context.Context, id string, done bool) (string, error) {
	if done {
		return GoalDone(ctx, b.Repo, id, time.Now())
	}
	return GoalNotYet(ctx, b.Repo, id, time.Now())
}

func (b boardRepo) Queue(ctx context.Context, id, seen string) (string, error) {
	return Queue(ctx, b.Repo, id, seen)
}

func (b boardRepo) Approve(ctx context.Context, id, seen string) (string, error) {
	return Approve(ctx, b.Repo, id, seen)
}

// Bead is one bead in full, with its history: its events and comments,
// newest first. It reads the non-closed beads, which hold every link
// BeadLinks draws, and only this bead's children and events, not the
// closed beads or the rest of the log.
func (b boardRepo) Bead(ctx context.Context, id string) (pipeline.BeadDetail, error) {
	var (
		x                                        *beads.Bead
		s                                        pipeline.State
		open, kids                               []beads.Bead
		notes                                    []beads.Note
		evs                                      []events.Event
		readErr, listErr, kidErr, noteErr, evErr error
		wg                                       sync.WaitGroup
	)
	wg.Go(func() { x, s, readErr = b.read(ctx, id) })
	wg.Go(func() { open, listErr = b.BD.List(ctx, "open,in_progress,blocked,deferred", "") })
	wg.Go(func() { kids, kidErr = b.BD.Children(ctx, id) })
	wg.Go(func() { notes, noteErr = b.BD.Comments(ctx, id) })
	wg.Go(func() { evs, evErr = events.ReadBead(events.Path(b.Path), id) })
	wg.Wait()
	if err := errors.Join(readErr, listErr, kidErr, noteErr, evErr); err != nil {
		return pipeline.BeadDetail{}, err
	}
	// The panel names a parent and lists children in bd's built-in statuses
	// only.
	builtin := strings.Split(beads.StatusAll, ",")
	parent := ""
	if x.Parent != "" {
		if i := slices.IndexFunc(open, func(o beads.Bead) bool { return o.ID == x.Parent }); i >= 0 {
			parent = open[i].Title
		} else {
			switch p, err := b.BD.Show(ctx, x.Parent); {
			case err == nil && slices.Contains(builtin, p.Status):
				parent = p.Title
			case err != nil && !errors.Is(err, beads.ErrNotFound):
				return pipeline.BeadDetail{}, err
			}
		}
	}
	var children []pipeline.Ref
	for _, o := range kids {
		if !slices.Contains(builtin, o.Status) {
			continue
		}
		children = append(children, pipeline.Ref{ID: o.ID, Title: o.Title})
	}
	now := time.Now()
	dropFailed := x.Has(beads.DropRequested) && b.Log.SeenEvent(id, events.DropFailed)
	col := pipeline.Column(x, s, dropFailed, now)
	if col == "" {
		col = pipeline.ColDone
	}
	d := pipeline.Detail(x, col, s, now, func(string) string { return parent })
	d.WaitsOn, d.Unlocks = pipeline.BeadLinks(id, open)
	d.Children = children
	if dropFailed {
		d.DropFailed = true
		d.Signal, d.Tone, d.Needs = pipeline.Signal(x, d.BoardBead)
	}
	var es []pipeline.Entry
	for _, e := range evs {
		es = append(es, pipeline.Entry{Time: e.Time, What: e.Event, Detail: e.Detail, Link: e.Link})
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

func (b boardRepo) Later(ctx context.Context, id, seen string) (string, error) {
	return Later(ctx, b.Repo, id, seen)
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
