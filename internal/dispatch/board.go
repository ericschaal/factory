package dispatch

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/board"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/pipeline"
)

// BoardRepo is repo r as the lead's board reads and moves its beads.
func BoardRepo(r *Repo) board.Repo { return boardRepo{r} }

type boardRepo struct{ *Repo }

type boardUsage struct {
	stamp  string
	report pipeline.UsageReport
}

// Hand edits and changes in other repositories also refresh the board.
func (b boardRepo) usageReport(now time.Time) *pipeline.UsageReport {
	stamp := now.Format(time.DateOnly) + ":" + b.logStamp()
	if old := b.usage.Load(); old != nil && old.stamp == stamp {
		return &old.report
	}
	evs, err := events.Read(events.Path(b.Path))
	if err != nil {
		return nil
	}
	next := &boardUsage{stamp: stamp, report: pipeline.ReportUsage(evs, now)}
	b.usage.Store(next)
	return &next.report
}

func (b boardRepo) Name() string { return b.Repo.Name }

// Read is r's beads on the board, from one listing of its beads, and then
// with goals its brief and its idle goals, from one read of the brief and of
// the lead's Not yet answers. Each is one bd call after another, and the
// board calls goals after Read: under embedded Dolt, bd processes run at
// once contend and take longer together (BenchmarkBoardRead). Non-closed
// beads are read in full so the board checks the whole bar and hashes the
// same content Queue, Approve and guarded Drop compare; closed beads are
// read for recent Done, source links, epic titles and idle goals.
func (b boardRepo) Read(ctx context.Context) (board.Beads, func(context.Context) board.Goals) {
	open, openErr := b.BD.ListFull(ctx, "open,in_progress,blocked,deferred", "")
	closed, closedErr := b.BD.List(ctx, beads.StatusClosed, "")
	read := board.Beads{Err: errors.Join(openErr, closedErr), Line: loadLine(b.Path)}
	now := time.Now()
	read.Usage = b.usageReport(now)
	var all []beads.Bead
	if read.Err == nil {
		all = make([]beads.Bead, 0, len(open)+len(closed))
		seen := make(map[string]bool, len(open))
		for _, x := range slices.Concat(open, closed) {
			if !seen[x.ID] {
				seen[x.ID] = true
				all = append(all, x)
			}
		}
		read.Beads = b.boardBeads(ctx, all, now)
		if read.Usage != nil {
			for i, card := range read.Beads {
				if u, ok := read.Usage.Beads[card.ID]; ok {
					read.Beads[i].Usage = &u
				}
			}
		}
	}
	return read, func(ctx context.Context) board.Goals {
		var g board.Goals
		g.Brief, g.BriefErr = LoadBrief(ctx, b.Repo)
		var notYet map[string]time.Time
		notYet, g.IdleErr = loadNotYet(ctx, b.Repo)
		if read.Err == nil && g.BriefErr == nil && g.IdleErr == nil {
			g.Idle = pipeline.IdleGoals(all, g.Brief, notYet, now)
		}
		return g
	}
}

// boardBeads are the beads of all on the board at now.
func (b boardRepo) boardBeads(ctx context.Context, all []beads.Bead, now time.Time) []pipeline.BoardBead {
	titles := make(map[string]string, len(all))
	for _, x := range all {
		titles[x.ID] = x.Title
	}
	type visibleBead struct {
		index            int
		column           string
		dropFailed       bool
		needsDescription bool
	}
	var visible []visibleBead
	lookup := map[string]struct{}{}
	for i := range all {
		x := &all[i]
		s, _, _ := pipeline.LoadState(x) // an unreadable state shows no questions
		dropFailed := x.Has(beads.DropRequested) && b.Log.SeenEvent(x.ID, events.DropFailed)
		col := pipeline.Column(x, s, dropFailed, now)
		if col == "" {
			continue
		}
		needsDescription := x.Status == beads.StatusClosed && pipeline.SourceOf(x) == beadtype.FollowUp && x.Description == ""
		visible = append(visible, visibleBead{i, col, dropFailed, needsDescription})
		if needsDescription {
			lookup[x.ID] = struct{}{}
		}
		if id := pipeline.OriginID(x); id != "" {
			if _, listed := titles[id]; !listed {
				lookup[id] = struct{}{}
			}
		}
	}

	extras := b.readProvenance(ctx, slices.Sorted(maps.Keys(lookup)))
	byID := make(map[string]*beads.Bead, len(extras))
	for i := range extras {
		byID[extras[i].ID] = &extras[i]
	}
	out := make([]pipeline.BoardBead, 0, len(visible))
	for _, row := range visible {
		x := all[row.index]
		full := byID[x.ID]
		var v pipeline.BoardBead
		if row.needsDescription && full == nil {
			v = pipeline.BoardFromBrief(&x, row.column, now)
		} else {
			if row.needsDescription {
				x.Description = full.Description
			}
			v = pipeline.Board(&x, row.column, now)
		}
		if row.dropFailed {
			v.DropFailed = true
			v.Signal, v.Tone, v.Needs = pipeline.Signal(&x, v)
		}
		v.Epic = titles[x.Parent]
		out = append(out, v)
	}
	return pipeline.BoardPlaces(pipeline.BoardDeps(out, all, extras), all)
}

func (b boardRepo) readProvenance(ctx context.Context, ids []string) []beads.Bead {
	if len(ids) == 0 || ctx.Err() != nil {
		return nil
	}
	found, err := b.BD.ListByIDs(ctx, ids...)
	if err == nil || len(ids) == 1 {
		return found
	}
	mid := len(ids) / 2
	return append(b.readProvenance(ctx, ids[:mid]), b.readProvenance(ctx, ids[mid:])...)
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

// Bead is one bead in full, with its event history, newest first. It reads only this bead, its children and its events, not
// the closed beads or the rest of the log. Its links come from seen, the
// board's last read of it, and so does its epic's title while the bead keeps
// that epic; without seen, it reads the non-closed beads, which hold every
// link BeadLinks draws. Its bd calls run one after another, like Read's
// (BenchmarkBoardBead), while the log is read beside them.
func (b boardRepo) Bead(ctx context.Context, id string, seen *pipeline.BoardBead) (pipeline.BeadDetail, error) {
	var es []pipeline.Entry
	var runs []pipeline.UsageRun
	var wg sync.WaitGroup
	wg.Go(func() {
		entries, evs, err := b.eventEntries(id)
		if err == nil {
			es = entries
			runs = pipeline.UsageRuns(evs)
		}
	})
	x, s, readErr := b.read(ctx, id)
	var (
		open    []beads.Bead
		listErr error
	)
	if seen == nil {
		open, listErr = b.BD.List(ctx, "open,in_progress,blocked,deferred", "")
	}
	kids, kidErr := b.BD.Children(ctx, id)
	wg.Wait()
	if err := errors.Join(readErr, listErr, kidErr); err != nil {
		return pipeline.BeadDetail{}, err
	}
	// The panel names a parent and lists children in bd's built-in statuses
	// only.
	builtin := strings.Split(beads.StatusAll, ",")
	parent := ""
	if x.Parent != "" {
		i := slices.IndexFunc(open, func(o beads.Bead) bool { return o.ID == x.Parent })
		switch {
		case seen != nil && seen.Parent == x.Parent && seen.Epic != "":
			parent = seen.Epic
		case i >= 0:
			parent = open[i].Title
		default:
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
	if seen != nil {
		d.WaitsOn, d.Unlocks = seen.WaitsOn, seen.Unlocks
	} else {
		d.WaitsOn, d.Unlocks = pipeline.BeadLinks(id, open)
	}
	b.readOrigin(ctx, &d.BoardBead, seen, open)
	d.Children = children
	if dropFailed {
		d.DropFailed = true
		d.Signal, d.Tone, d.Needs = pipeline.Signal(x, d.BoardBead)
	}
	d.History = pipeline.History(es, nil)
	if len(runs) > 0 {
		u := pipeline.TotalUsage(runs)
		d.Usage = &u
		d.Runs = runs
	}
	if d.Replanning {
		d.PlannerSince = pipeline.PlannerSince(es)
	}
	return d, nil
}

func (b boardRepo) readOrigin(ctx context.Context, card, seen *pipeline.BoardBead, open []beads.Bead) {
	if card.From == nil {
		return
	}
	id := card.From.ID
	switch {
	case seen != nil && seen.From != nil && seen.From.ID == id && seen.From.Title != "":
		card.SetOriginFromBoard(*seen)
	default:
		i := slices.IndexFunc(open, func(o beads.Bead) bool { return o.ID == id })
		if i >= 0 {
			card.SetOrigin(&open[i])
		} else if origin, err := b.BD.Show(ctx, id); err == nil {
			card.SetOrigin(origin)
		}
	}
}

func (b boardRepo) Comments(ctx context.Context, id string) ([]pipeline.Entry, error) {
	notes, err := b.BD.Comments(ctx, id)
	if err != nil {
		return nil, err
	}
	es, _, err := b.eventEntries(id)
	if err != nil {
		return nil, err
	}
	cs := make([]pipeline.Entry, 0, len(notes))
	for _, n := range notes {
		cs = append(cs, pipeline.Entry{Time: n.CreatedAt, Who: n.Author, What: "comment", Detail: n.Text})
	}
	return pipeline.History(es, cs), nil
}

func (b boardRepo) eventEntries(id string) ([]pipeline.Entry, []events.Event, error) {
	var evs []events.Event
	var err error
	if b.Log == nil {
		evs, err = events.ReadBead(events.Path(b.Path), id)
	} else {
		evs, err = b.Log.ReadBead(id)
	}
	if err != nil {
		return nil, nil, err
	}
	es := make([]pipeline.Entry, 0, len(evs))
	for _, e := range evs {
		es = append(es, pipeline.Entry{Time: e.Time, What: e.Event, Detail: e.Detail, Link: e.Link})
	}
	return es, evs, nil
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

func (b boardRepo) logStamp() string {
	if fi, err := os.Stat(events.Path(b.Path)); err == nil {
		return fmt.Sprintf("%d@%d", fi.Size(), fi.ModTime().UnixNano())
	}
	return ""
}

// Stamp is the event log's size and time, which change with every event,
// and the merge line snapshot's time, which changes with every save.
func (b boardRepo) Stamp() string {
	s := b.logStamp()
	if fi, err := os.Stat(linePath(b.Path)); err == nil {
		s += fmt.Sprintf("+%d", fi.ModTime().UnixNano())
	}
	return s
}
