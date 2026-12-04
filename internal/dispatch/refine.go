package dispatch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/notify"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
	"github.com/ericschaal/factory/internal/schema"
)

// Backlog refinement: the product owner's second job. When the backlog
// changes (at most hourly), or when the lead runs `factory refine`, a
// headless refine-backlog run reads the beads nobody has queued and returns
// moves: make one ready, rewrite, defer, close a follow-up, file an idea.
// The dispatcher checks them whole, then applies each with a guard, skipping
// a bead that changed since the brief. Its event-log entries are the only
// record of a round: refine.started, one refine.move per applied move, and
// refine.ended with the backlog's fingerprint.

// RefineSchema is the JSON Schema of a refinement result.
var RefineSchema = schema.For[contract.Refine]()

// CharterPath is the repo's charter: what refinement's ideas may be about.
// Without one, refinement does not run.
func CharterPath(repo string) string { return filepath.Join(repo, ".factory", "charter.md") }

// lastRefine is the last round in the repo's event log, read once and then
// kept as this dispatcher writes new rounds.
func (d *Dispatcher) lastRefine(r *Repo) pipeline.LastRefine {
	d.mu.Lock()
	defer d.mu.Unlock()
	if l, ok := d.refineLast[r.Name]; ok {
		return l
	}
	l := readLastRefine(r)
	d.refineLast[r.Name] = l
	return l
}

func readLastRefine(r *Repo) pipeline.LastRefine {
	evs, _ := events.Read(events.Path(r.Path))
	var l pipeline.LastRefine
	for _, e := range evs {
		switch {
		case e.Event == events.RefineStarted:
			l = pipeline.LastRefine{Run: e.Run, Started: e.Time}
		case e.Event == events.RefineEnded && e.Run == l.Run:
			l.Ended, l.Fingerprint = e.Time, e.Detail
		}
	}
	return l
}

func (d *Dispatcher) noteRefine(r *Repo, e events.Event) {
	_ = r.Log.Add(e)
	d.mu.Lock()
	defer d.mu.Unlock()
	l := d.refineLast[r.Name]
	switch e.Event {
	case events.RefineStarted:
		l = pipeline.LastRefine{Run: e.Run, Started: d.Now()}
	case events.RefineEnded:
		l.Ended, l.Fingerprint = d.Now(), e.Detail
	}
	d.refineLast[r.Name] = l
}

// refining counts the refinement rounds going, in all repos or in one.
func (d *Dispatcher) refining(r *Repo) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	if r != nil {
		if _, ok := d.refines[r.Name]; ok {
			return 1
		}
		return 0
	}
	return len(d.refines)
}

// maybeRefine starts a refinement round when pipeline.RefineDue says so. It
// runs after the tick's starts, so a round only takes a slot no bead wanted.
func (d *Dispatcher) maybeRefine(ctx context.Context, r *Repo, ctrl *config.Control, fetched bool) {
	charter, _ := os.ReadFile(CharterPath(r.Path))
	now := d.Now()
	last := d.lastRefine(r)
	if last.Lost(now, d.Timeout) && d.refining(r) == 0 {
		// Left by a restart: stop the process if it is still there.
		agent.KillStale(pidPath(r, last.Run))
		d.noteRefine(r, events.Event{Event: events.RefineEnded, Run: last.Run, Detail: "lost"})
		last = d.lastRefine(r)
	}
	n := pipeline.RefineNow{
		Charter:  strings.TrimSpace(string(charter)) != "",
		Fetched:  fetched,
		Paused:   d.paused(ctrl, r.Cfg.Models.Plan.First()) != "",
		FreeSlot: ctrl.Cap-len(d.liveRuns())-d.refining(nil) > 0 && d.Global.RepoCap-len(d.liveIn(r))-d.refining(r) > 0,
		Forced:   slices.Contains(ctrl.Refine, r.Name),
		Last:     last, Now: now, Timeout: d.Timeout,
	}
	if d.refining(r) > 0 || !n.Possible() {
		return
	}
	all, err := r.BD.ListFull(ctx, "open,in_progress,blocked,deferred")
	if err != nil {
		d.logf("%s: refinement: bd list: %v", r.Name, err)
		return
	}
	all = pipeline.Undropped(all) // the tick's drop step has them
	slots := min(ctrl.Cap, d.Global.RepoCap)
	n.Fingerprint, n.ReadySlots = pipeline.Fingerprint(all, slots), pipeline.ReadySlots(all, slots)
	if !pipeline.RefineDue(n) {
		return
	}
	// Refinement judges beads against the code, so it reads origin's default
	// branch as fetched now, not the lead's checkout, which may be behind,
	// in a new workspace of its own. A failure keeps a forced request for
	// the next tick.
	ws := refineWS(r)
	err = r.fetch(ctx)
	if err == nil {
		err = r.syncMirror(ctx)
	}
	if err == nil {
		err = d.Workspace.Remove(ctx, ws)
	}
	if err == nil {
		_, err = d.Workspace.Clone(ctx, r, ws, r.Cfg.Repo.DefaultBranch, r.Cfg.Repo.DefaultBranch)
	}
	if err != nil {
		d.logf("%s: refinement: %v", r.Name, err)
		return
	}
	if n.Forced {
		_, _ = d.Control.Update(func(c *config.Control) {
			c.Refine = slices.DeleteFunc(c.Refine, func(s string) bool { return s == r.Name })
		})
	}
	id := newID(runrec.RunPrefix+"refine-", now)
	d.mu.Lock()
	d.refines[r.Name] = &refineRun{}
	d.mu.Unlock()
	d.noteRefine(r, events.Event{Event: events.RefineStarted, Run: id, Link: logPath(r, id)})
	d.refineWG.Add(1)
	go d.refine(context.Background(), r, id, ws, string(charter), all, slots)
}

// refineRun is a round going: its current agent run, once started.
type refineRun struct{ run agent.Run }

// stopRefines stops the rounds going and waits for each to end itself in
// the event log, so a restart does not leave one that blocks the next.
func (d *Dispatcher) stopRefines() {
	d.mu.Lock()
	for _, rr := range d.refines {
		if rr.run != nil {
			go rr.run.Kill()
		}
	}
	d.mu.Unlock()
	d.refineWG.Wait()
}

// refine runs one round in the workspace ws, applies it, ends it in the event
// log with the backlog's fingerprint as it is now (so its own writes do not
// start another), and sends the lead one short message.
func (d *Dispatcher) refine(ctx context.Context, r *Repo, id, ws, charter string, all []beads.Bead, slots int) {
	defer d.refineWG.Done()
	notice, failure, res, applied := d.refineRound(ctx, r, id, ws, charter, all, slots)
	if err := d.Workspace.Remove(ctx, ws); err != nil {
		d.logf("%s: removing the refinement's workspace: %v", r.Name, err)
	}
	// A round that applied nothing (a failure, a limit, a stop) ends without
	// a fingerprint: the next one starts after the hour even if the backlog
	// did not change.
	fp := "not applied"
	if applied {
		fp = "unread"
		if now, err := r.BD.ListFull(ctx, "open,in_progress,blocked,deferred"); err == nil {
			fp = pipeline.Fingerprint(now, slots)
		}
	}
	ev := events.Event{Event: events.RefineEnded, Run: id, Detail: fp}
	if res.Usage != (agentrun.Usage{}) {
		ev.Usage = &res.Usage
	}
	d.noteRefine(r, ev)
	d.mu.Lock()
	delete(d.refines, r.Name)
	d.mu.Unlock()
	var limit *agentrun.LimitError
	if errors.As(res.Err, &limit) {
		d.pauseForLimit(ctx, r.Cfg.Models.Plan.First(), limit)
	}
	if failure != "" {
		d.logf("%s: %s", r.Name, failure) // nothing for the lead to do: the next round tries again
	}
	if notice != nil {
		notice.Title = r.Name
		d.send(ctx, notice.Message())
	}
}

// The refinement agent only reads: everything else is refused outright,
// whatever the user's own Claude settings allow.
var refineForbidden = []string{"Bash", "Edit", "Write", "NotebookEdit", "WebFetch", "WebSearch", "Task", "Agent"}

// refineRound briefs and runs the agent, repairs a rejected result in the
// same session, and applies a valid one. It returns the lead's notice (nil
// when the round changed nothing), why the round failed if it did, the run's
// last result, and whether a result was applied.
func (d *Dispatcher) refineRound(ctx context.Context, r *Repo, id, ws, charter string, all []beads.Bead, slots int) (*notify.Notice, string, agentrun.Result, bool) {
	in := contract.RefineInput{Charter: charter, Backlog: pipeline.Backlog(all), Ready: pipeline.ReadySlots(all, slots)}
	closed, err := r.BD.List(ctx, "closed", "")
	if err != nil {
		return nil, "Backlog refinement failed: bd list: " + err.Error(), agentrun.Result{}, false
	}
	for _, b := range append(all, closed...) {
		in.Titles = append(in.Titles, strings.ToLower(strings.TrimSpace(b.Title)))
	}
	if err := os.MkdirAll(runDir(r, id), 0o755); err != nil {
		return nil, "Backlog refinement failed: " + err.Error(), agentrun.Result{}, false
	}
	if err := os.WriteFile(briefPath(r, id), []byte(in.Brief()), 0o644); err != nil {
		return nil, "Backlog refinement failed: " + err.Error(), agentrun.Result{}, false
	}
	model := r.Cfg.Models.Plan.First()
	spec := agent.Spec{Dir: d.Workspace.RepoDir(ws), Skill: "refine-backlog", Prompt: d.Workspace.InputPath(ws, briefPath(r, id)), AddDirs: []string{runDir(r, id)},
		AllowedTools: []string{"Read", "Grep", "Glob"}, DisallowedTools: refineForbidden,
		JSONSchema: RefineSchema, PluginDir: r.PluginDir, LogPath: logPath(r, id), PIDPath: pidPath(r, id)}
	if err := d.prepareSpec(ctx, r, id, ws, model, &spec, []string{"brief.md"}); err != nil {
		return nil, "Backlog refinement could not start: " + err.Error(), agentrun.Result{}, false
	}
	for turn := 0; ; turn++ {
		run, err := d.start(ctx, model, spec)
		if err != nil {
			return nil, "Backlog refinement could not start: " + err.Error(), agentrun.Result{}, false
		}
		d.mu.Lock()
		if rr := d.refines[r.Name]; rr != nil {
			rr.run = run
		}
		d.mu.Unlock()
		stop := time.AfterFunc(d.Timeout, run.Kill)
		res := run.Wait()
		stop.Stop()
		var limit *agentrun.LimitError
		if errors.As(res.Err, &limit) {
			return nil, "", res, false
		}
		err = errNoResult
		var out contract.Refine
		if res.Structured != nil {
			if out, err = schema.Decode[contract.Refine](res.Structured); err == nil {
				err = out.Check(in)
			}
		}
		if err == nil {
			return d.applyRefine(ctx, r, id, in, out, model, res.SessionID), "", res, true
		}
		if res.Killed {
			return nil, "Backlog refinement stopped: it ran past the timeout, or the dispatcher stopped.", res, false
		}
		if turn == pipeline.MaxRepairs {
			return nil, "Backlog refinement failed: " + oneLine(err.Error(), 400) + "\nLog: " + spec.LogPath, res, false
		}
		if errors.Is(err, errNoResult) {
			err = nil
		}
		spec.Resume, spec.SessionID, spec.Skill, spec.Prompt = true, res.SessionID, "", pipeline.RepairPrompt(err)
	}
}

// applyRefine applies a checked result: each move in one guarded write that
// holds only while the bead is as the brief showed it, then the ideas. It
// returns the lead's message.
func (d *Dispatcher) applyRefine(ctx context.Context, r *Repo, id string, in contract.RefineInput, out contract.Refine, model, session string) *notify.Notice {
	brief := map[string]contract.BacklogBead{}
	for _, b := range in.Backlog {
		brief[b.ID] = b
	}
	done := map[string]int{}
	var ready []string // the beads made ready, for the lead
	skipped := 0
	for _, m := range out.Moves {
		cur, err := r.BD.Show(ctx, m.ID)
		if err != nil || pipeline.Hash(cur) != brief[m.ID].Hash {
			skipped++
			continue
		}
		s, err := r.state(ctx, cur)
		if err != nil {
			skipped++
			continue
		}
		u := refineUpdate(cur, m)
		w := runrec.Write{Run: id, Skill: runrec.SkillRefine, Mode: m.Action, Model: model, Session: session,
			Started: d.Now(), Ended: d.Now(), Outcome: m.Action, Handoff: m.Reason + "\n\n" + before(cur)}
		if err := d.commit(ctx, r, m.ID, actorDispatcher, s, &w, u); err != nil {
			if !errors.Is(err, beads.ErrGuard) {
				d.logf("%s %s: refinement %s: %v", r.Name, m.ID, m.Action, err)
			}
			skipped++
			continue
		}
		done[m.Action]++
		title := cur.Title
		if m.Spec != nil {
			title = m.Spec.Title
		}
		_ = r.Log.Add(events.Event{Bead: m.ID, Title: title, Event: events.RefineMove, Run: id, Detail: m.Action + ": " + oneLine(m.Reason, 200)})
		if m.Action == "ready" {
			ready = append(ready, fmt.Sprintf("%s (%s)", title, m.ID))
		}
	}
	for _, idea := range out.Ideas {
		bid, err := r.BD.File(ctx, pipeline.ActorRefine, beads.Spec{Title: idea.Title, Type: idea.Type, Description: idea.Description,
			Priority: idea.Priority, Status: "deferred"})
		if err != nil {
			d.logf("%s: refinement idea %q: %v", r.Name, idea.Title, err)
			skipped++
			continue
		}
		done["idea"]++
		_ = r.Log.Add(events.Event{Bead: bid, Title: idea.Title, Event: events.RefineMove, Run: id, Detail: "idea: filed deferred"})
	}
	if notes := strings.TrimSpace(out.Notes); notes != "" {
		_ = r.Log.Add(events.Event{Event: events.RefineNotes, Run: id, Detail: oneLine(notes, 1000)})
	}
	if skipped > 0 {
		d.logf("%s: refinement %s skipped %d moves: changed since the brief, or could not be written", r.Name, id, skipped)
	}
	return refineMessage(done, ready)
}

// refineUpdate is a move as one guarded bd update: only while the bead has
// the status it had when read, and nobody holds it.
func refineUpdate(cur *beads.Bead, m contract.Move) beads.Update {
	u := beads.Update{IfAssignee: beads.Ptr(""), IfStatus: cur.Status}
	if s := m.Spec; s != nil {
		u.Text = &beads.Text{Title: s.Title, Description: s.Description, Acceptance: s.Acceptance(), Design: s.Design, Priority: s.Priority}
		size := "size:" + s.Size
		for _, l := range []string{"size:s", "size:m"} {
			if l != size && cur.Has(l) {
				u.Remove = append(u.Remove, l)
			}
		}
		u.Add = append(u.Add, size)
		switch {
		case s.Advanced:
			u.Add = append(u.Add, beads.TierAdvanced)
		case cur.Has(beads.TierAdvanced):
			u.Remove = append(u.Remove, beads.TierAdvanced)
		}
	}
	switch m.Action {
	case "ready":
		u.Status = "open"
		u.Add = append(u.Add, beads.StageImplement, pipeline.Refined)
	case "defer":
		u.Status = "deferred"
	case "close":
		u.Status = "closed"
	}
	return u
}

// before is the bead as it was, kept in the move's record so the lead can
// put it back by hand.
func before(b *beads.Bead) string {
	return fmt.Sprintf("Before: %s, P%d, labels %s\nTitle: %s\nDescription:\n%s\nDesign:\n%s\nCriteria:\n%s",
		b.Status, b.Priority, strings.Join(b.Labels, " "), b.Title, b.Description, b.Design, b.AcceptanceCriteria)
}

// refineReady is how many beads made ready the refinement notice names.
const refineReady = 3

// refineMessage is the lead's notice of a round: a count line, and the beads
// made ready, since those are what the factory builds next. The rest is in
// the event log. A round that changed nothing sends nothing.
func refineMessage(done map[string]int, ready []string) *notify.Notice {
	var parts []string
	for _, k := range []struct{ key, word string }{{"ready", "made ready"}, {"update", "updated"}, {"defer", "deferred"}, {"close", "closed"}, {"idea", "new ideas"}} {
		if n := done[k.key]; n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, k.word))
		}
	}
	if len(parts) == 0 {
		return nil
	}
	if more := len(ready) - refineReady; more > 0 {
		ready = append(ready[:refineReady], fmt.Sprintf("and %d more", more))
	}
	n := &notify.Notice{Kind: notify.Refined, Line: strings.Join(parts, ", ") + "."}
	for _, l := range ready {
		n.Body = append(n.Body, "Ready: "+l)
	}
	return n
}

// RequestRefine asks the dispatcher for a refinement round in r now, skipping
// the backlog-changed and hourly checks. The round still waits for a free
// slot, and for a pause or usage limit to end.
func RequestRefine(ctrl config.ControlFile, r *Repo) (string, error) {
	if b, err := os.ReadFile(CharterPath(r.Path)); err != nil || strings.TrimSpace(string(b)) == "" {
		return "", fmt.Errorf("%s has no %s, so refinement is off there", r.Name, filepath.Join(".factory", "charter.md"))
	}
	if _, err := ctrl.Update(func(c *config.Control) {
		if !slices.Contains(c.Refine, r.Name) {
			c.Refine = append(c.Refine, r.Name)
		}
	}); err != nil {
		return "", err
	}
	msg := "Refinement asked for " + r.Name + ": it starts at the dispatcher's next tick with a free run slot, and reports on Telegram."
	if readLastRefine(r).Live(time.Now(), DefaultTimeout) {
		msg = "A refinement round is running in " + r.Name + " now; another starts after it, at the next tick with a free run slot."
	}
	return msg, nil
}
