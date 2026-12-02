package dispatch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/notify"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
)

// liveRun is a run this dispatcher started and has not reaped.
type liveRun struct {
	id       string
	repo     *Repo
	bead     *beads.Bead
	start    pipeline.Start
	session  string
	run      agent.Run
	started  time.Time
	active   time.Duration // time awake: sleep does not count toward the timeout
	timedOut bool
	done     chan agent.Result
	review   *contract.ReviewInput // a review run's input
	repairs  int                   // repair turns so far
}

var errNoResult = errors.New("the run ended without returning a result")

func runsDir(r *Repo) string            { return filepath.Join(r.Path, ".factory", "runs") }
func logPath(r *Repo, id string) string { return filepath.Join(runsDir(r), id+".log") }
func pidPath(r *Repo, id string) string { return filepath.Join(runsDir(r), id+".pid") }

// superviseRuns advances each run's awake time, kills runs past the timeout,
// and reaps the ones that ended.
func (d *Dispatcher) superviseRuns(ctx context.Context) {
	now := d.Now()
	delta := time.Duration(0)
	if !d.lastTick.IsZero() {
		delta = now.Sub(d.lastTick)
		// A long gap is the laptop waking up, not work time.
		if max := 2 * d.Interval; delta > max {
			delta = max
		}
	}
	d.lastTick = now
	for _, lr := range d.liveRuns() {
		lr.active += delta
		if !lr.timedOut && lr.active > d.Timeout {
			lr.timedOut = true
			d.logf("%s %s: timed out after %s, stopping", lr.repo.Name, lr.bead.ID, d.Timeout)
			go lr.run.Kill()
		}
	}
	for _, lr := range d.liveRuns() {
		select {
		case res := <-lr.done:
			d.endRun(ctx, lr, pipeline.Exit{Result: res, TimedOut: lr.timedOut})
		default:
		}
	}
}

func (d *Dispatcher) liveRuns() []*liveRun {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]*liveRun, 0, len(d.runs))
	for _, lr := range d.runs {
		out = append(out, lr)
	}
	return out
}

func (d *Dispatcher) liveIn(r *Repo) []*liveRun {
	var out []*liveRun
	for _, lr := range d.liveRuns() {
		if lr.repo == r {
			out = append(out, lr)
		}
	}
	return out
}

// heartbeat keeps each live run's claim lease fresh. It runs as the run's
// actor: only the holder may heartbeat, and a lease that expired while the
// laptop slept is renewed (checked against bd 1.3.4).
func (d *Dispatcher) heartbeat(ctx context.Context, r *Repo) {
	for _, lr := range d.liveIn(r) {
		if err := r.BD.Heartbeat(ctx, lr.bead.ID, lr.id); err != nil {
			// The run may already have released the bead; the reap will tell.
			continue
		}
	}
}

// recover reaps claims held by factory runs this dispatcher is not running:
// left behind by a restart or a crash. A leftover process is stopped first.
// Only claims with the factory's run-id prefix are touched, so a run started
// by hand is left alone.
func (d *Dispatcher) recover(ctx context.Context, r *Repo, inProgress []beads.Bead) {
	live := map[string]bool{}
	for _, lr := range d.liveIn(r) {
		live[lr.id] = true
	}
	for i := range inProgress {
		b := &inProgress[i]
		if !strings.HasPrefix(b.Assignee, runPrefix) || live[b.Assignee] {
			continue
		}
		killed := agent.KillStale(pidPath(r, b.Assignee))
		if killed {
			d.logf("%s %s: stopped leftover run %s", r.Name, b.ID, b.Assignee)
		}
		lr := &liveRun{id: b.Assignee, repo: r, bead: b, started: b.StartedAt}
		e := pipeline.Exit{Lost: true}
		// A review run that ended before the restart left its result in its
		// log: apply it rather than throw the review away.
		if in := loadReview(r, b.Assignee); in != nil && !killed {
			var res agent.Result
			agent.ParseLog(logPath(r, b.Assignee), &res, d.Now())
			if res.Structured != nil {
				lr.review, lr.session = in, res.SessionID
				lr.start = pipeline.Start{Skill: runrec.SkillReview, Mode: "review", Model: res.Model}
				e = pipeline.Exit{Result: res}
			}
		}
		d.finish(ctx, lr, e)
	}
}

// startRun claims a bead and launches its run.
func (d *Dispatcher) startRun(ctx context.Context, r *Repo, b *beads.Bead, s pipeline.Start, h *runrec.History) {
	id := newID(runPrefix, d.Now())
	if err := r.BD.Claim(ctx, b.ID, id); err != nil {
		d.logf("%s %s: claim failed: %v", r.Name, b.ID, err)
		return
	}
	lr := &liveRun{id: id, repo: r, bead: b, start: s, started: d.Now(), done: make(chan agent.Result, 1)}
	if err := d.launch(ctx, lr, h); err != nil {
		d.logf("%s %s: could not start: %v", r.Name, b.ID, err)
		d.finishFailed(ctx, lr, pipeline.Exit{}, "the dispatcher could not start the run: "+err.Error())
		d.cleanupRun(lr)
		return
	}
	d.mu.Lock()
	d.runs[id] = lr
	d.mu.Unlock()
	_ = r.Log.Add(events.Event{Bead: b.ID, Title: b.Title, Event: events.RunStarted, Run: id, Model: s.Model,
		Detail: fmt.Sprintf("%s %s", s.Skill, s.Mode), Link: logPath(r, id)})
}

// launch prepares the working directory and starts the agent. A changes run
// resumes the author's session when it has one.
func (d *Dispatcher) launch(ctx context.Context, lr *liveRun, h *runrec.History) error {
	r, s := lr.repo, lr.start
	dir := r.Path
	tools := []string{"Read", "Grep", "Glob", "Bash"}
	if s.Skill == runrec.SkillImplement {
		branch, err := d.beadBranch(ctx, r, lr.bead.ID, h)
		if err != nil {
			return err
		}
		if err := r.Git.Fetch(ctx); err != nil {
			return err
		}
		if dir, err = r.Git.PrepareWorktree(ctx, lr.bead.ID, branch, r.Cfg.Repo.DefaultBranch); err != nil {
			return err
		}
		tools = []string{"Read", "Edit", "Write", "Grep", "Glob", "Bash"}
	}
	lr.session = s.Session
	resume := s.Session != ""
	if !resume {
		lr.session = newSessionID()
	}
	spec := agent.Spec{
		Dir: dir, Model: s.Model, Prompt: fmt.Sprintf("/factory:%s %s", s.Skill, lr.bead.ID),
		SessionID: lr.session, Resume: resume,
		AddDirs:      []string{r.Path, r.Git.WorktreesDir()},
		AllowedTools: tools, PluginDir: r.PluginDir,
		Env:     []string{"FACTORY_RUN_ID=" + lr.id, "FACTORY_MODEL=" + s.Model, "FACTORY_SESSION_ID=" + lr.session},
		LogPath: logPath(r, lr.id), PIDPath: pidPath(r, lr.id),
	}
	if s.Skill == runrec.SkillReview {
		in, err := d.prepareReview(ctx, lr, h)
		if err != nil {
			return err
		}
		lr.review = in
		spec.Dir, spec.JSONSchema = in.Worktree, reviewSchema
		spec.Prompt = "/factory:review-pr " + briefPath(r, lr.id)
		spec.Env = nil // the brief carries everything; the run touches no bd
	}
	return d.startAgent(ctx, lr, spec)
}

// startAgent starts the run's agent process.
func (d *Dispatcher) startAgent(ctx context.Context, lr *liveRun, spec agent.Spec) error {
	if err := os.MkdirAll(lr.repo.Git.WorktreesDir(), 0o755); err != nil {
		return err
	}
	run, err := d.Backend.Start(ctx, spec)
	if err != nil {
		return err
	}
	lr.run = run
	go func() { lr.done <- run.Wait() }()
	return nil
}

// beadBranch is the bead's branch: its PR's head branch, else bead/<id>.
func (d *Dispatcher) beadBranch(ctx context.Context, r *Repo, id string, h *runrec.History) (string, error) {
	if u := h.PR(); u != "" {
		pr, err := r.GH.PR(ctx, u)
		if err != nil {
			return "", err
		}
		return pr.HeadRefName, nil
	}
	return "bead/" + id, nil
}

// endRun handles a run whose process ended.
func (d *Dispatcher) endRun(ctx context.Context, lr *liveRun, e pipeline.Exit) {
	d.mu.Lock()
	delete(d.runs, lr.id)
	d.mu.Unlock()
	d.finish(ctx, lr, e)
}

// finish judges the run from the bead's state and applies the outcome. If bd
// cannot be read, the run is put back to be judged on the next tick.
func (d *Dispatcher) finish(ctx context.Context, lr *liveRun, e pipeline.Exit) {
	r := lr.repo
	after, err := r.BD.Show(ctx, lr.bead.ID)
	var h *runrec.History
	if err == nil {
		h, err = r.BD.History(ctx, lr.bead.ID)
	}
	if err != nil {
		d.logf("%s %s: cannot read the bead after run %s, retrying: %v", r.Name, lr.bead.ID, lr.id, err)
		if lr.done != nil {
			ch := make(chan agent.Result, 1)
			ch <- e.Result
			lr.done = ch
			d.mu.Lock()
			d.runs[lr.id] = lr
			d.mu.Unlock()
		}
		return
	}
	if lr.review != nil && after.Status == "in_progress" && after.Assignee == lr.id &&
		!e.TimedOut && !e.Lost && !e.Result.Limit && !e.Result.ResumeFailed {
		d.finishReview(ctx, lr, h, e)
		return
	}
	o := pipeline.Classify(lr.id, after, h, e)
	dur := d.Now().Sub(lr.started).Round(time.Second)
	ev := events.Event{Bead: after.ID, Title: after.Title, Run: lr.id, Model: lr.start.Model, Link: logPath(r, lr.id)}
	switch o.Kind {
	case pipeline.ResumeFailed:
		// The author's session is gone: start fresh from the record and branch,
		// still holding the claim.
		// Keep the failed attempt's log apart, so the fresh run's log is
		// judged on its own.
		_ = os.Rename(logPath(r, lr.id), strings.TrimSuffix(logPath(r, lr.id), ".log")+".resume-failed.log")
		lr.start.Session = ""
		lr.done = make(chan agent.Result, 1)
		lr.started, lr.active, lr.timedOut = d.Now(), 0, false
		if err := d.launch(ctx, lr, h); err != nil {
			d.finishFailed(ctx, lr, e, "could not restart after the session was not found: "+err.Error())
			d.cleanupRun(lr)
			return
		}
		d.mu.Lock()
		d.runs[lr.id] = lr
		d.mu.Unlock()
		ev.Event, ev.Detail = events.RunRetried, "author session not found, fresh session"
		_ = r.Log.Add(ev)
		return // the new process owns the pid file
	case pipeline.Interrupted:
		why := "the dispatcher stopped while it ran"
		if e.Result.Limit {
			why = "usage limit: " + e.Result.LimitLine
		}
		d.writeRecord(ctx, lr, h, runrec.ModeInterrupted, "interrupted ("+why+"); not counted as a failure", nil)
		if err := d.release(ctx, lr, "open"); err != nil {
			d.logf("%s %s: release: %v", r.Name, after.ID, err)
		}
		ev.Event, ev.Detail = events.RunEnded, "interrupted: "+why
		_ = r.Log.Add(ev)
		if e.Result.Limit {
			d.pauseForLimit(ctx, e.Result)
		}
	case pipeline.Failed:
		d.finishFailed(ctx, lr, e, "")
	case pipeline.Escalated:
		ev.Event, ev.Detail = events.RunEnded, fmt.Sprintf("needs-human after %s", dur)
		_ = r.Log.Add(ev)
		d.escalated(ctx, r, after, o.Record)
	case pipeline.Advanced:
		detail := fmt.Sprintf("%s after %s", after.Stage(), dur)
		if o.Record != nil {
			detail = fmt.Sprintf("%s after %s", o.Record.Outcome(), dur)
		}
		ev.Event, ev.Detail = events.RunEnded, detail
		_ = r.Log.Add(ev)
		if o.Record != nil && o.Record.Skill() == runrec.SkillReview && o.Record.Verdict() != "" {
			_ = r.Log.Add(events.Event{Bead: after.ID, Title: after.Title, Event: events.ReviewVerdict,
				Detail: o.Record.Verdict() + " (round " + o.Record.Get("round") + ")", Link: o.Record.PR(), Model: lr.start.Model})
		}
	}
	d.cleanupRun(lr)
}

// finishFailed records a crash or timeout and retries once; the second
// failure in a row goes to the lead.
func (d *Dispatcher) finishFailed(ctx context.Context, lr *liveRun, e pipeline.Exit, why string) {
	r := lr.repo
	h, err := r.BD.History(ctx, lr.bead.ID)
	if err != nil {
		h = runrec.NewHistory(nil)
	}
	after := lr.bead
	o := pipeline.Classify(lr.id, &beads.Bead{ID: after.ID, Status: "in_progress", Assignee: lr.id}, h, e)
	if why == "" {
		why = "the run ended without the outcome contract"
		if e.TimedOut {
			why = fmt.Sprintf("the run was stopped at the %s timeout; its branch is kept", d.Timeout)
		}
		if e.Result.Text != "" {
			why += ". Its last message: " + oneLine(e.Result.Text, 300)
		}
	}
	ev := events.Event{Bead: after.ID, Title: after.Title, Run: lr.id, Model: lr.start.Model, Link: logPath(r, lr.id)}
	if o.Escalate {
		q := contract.NewQuestion(fmt.Sprintf("%s failed twice in a row at %s. How should it proceed?", lr.start.Skill, after.Stage()),
			"A, because the run log usually shows a fixable cause.",
			"Retry: answer with guidance, and the bead goes back to work.",
			"Drop: close the bead (/drop).")
		d.writeRecord(ctx, lr, h, o.Mode, why, q)
		if err := d.release(ctx, lr, "blocked"); err != nil {
			d.logf("%s %s: escalate: %v", r.Name, after.ID, err)
		}
		ev.Event, ev.Detail = events.RunCrashed, fmt.Sprintf("%s, failure %d → needs-human", o.Mode, o.Failures)
		_ = r.Log.Add(ev)
		_ = r.Log.Add(events.Event{Bead: after.ID, Title: after.Title, Event: events.Escalated, Detail: "failed twice"})
		d.send(ctx, notify.Message{
			Text:    fmt.Sprintf("%s %q\nStuck: %s failed twice at %s.\n%s\nLog: %s\nReply with guidance, or /drop to close the bead.", notify.Tag(r.Name, after.ID), after.Title, lr.start.Skill, after.Stage(), why, logPath(r, lr.id)),
			Options: []notify.Option{{Label: "Retry", Data: answerData(r.Name, after.ID, "retry")}, {Label: "Drop", Data: answerData(r.Name, after.ID, "drop")}},
		})
		return
	}
	d.writeRecord(ctx, lr, h, o.Mode, why+" Retrying once in a fresh run.", nil)
	if err := d.release(ctx, lr, "open"); err != nil {
		d.logf("%s %s: release: %v", r.Name, after.ID, err)
	}
	ev.Event, ev.Detail = events.RunRetried, fmt.Sprintf("%s, failure %d → retry", o.Mode, o.Failures)
	_ = r.Log.Add(ev)
}

// writeRecord posts the dispatcher's record for a run, at most once per run
// id: a tick that dies after writing it must not count the failure twice.
func (d *Dispatcher) writeRecord(ctx context.Context, lr *liveRun, h *runrec.History, mode, handoff string, question *contract.Question) {
	if h.Latest(func(x *runrec.Record) bool { return x.Run() == lr.id && x.Skill() == runrec.SkillDispatch }) != nil {
		return
	}
	r := lr.repo
	w := runrec.Write{Run: lr.id, Mode: mode, Model: lr.start.Model, Session: lr.session, Outcome: mode,
		PR: h.PR(), Started: lr.started, Ended: d.Now(), Handoff: handoff, Question: question}
	if question != nil {
		w.Outcome = beads.NeedsHuman
	}
	if err := r.BD.Comment(ctx, lr.bead.ID, lr.id, w.String()); err != nil {
		d.logf("%s %s: run record: %v", r.Name, lr.bead.ID, err)
	}
}

// release frees the run's claim as the run itself, guarded so it writes
// nothing if the claim moved: to open, or blocked with needs-human.
func (d *Dispatcher) release(ctx context.Context, lr *liveRun, status string) error {
	u := beads.Update{IfAssignee: beads.Ptr(lr.id), Status: status, Assignee: beads.Ptr("")}
	if status == "blocked" {
		u.Add = []string{beads.NeedsHuman}
	}
	err := lr.repo.BD.Update(ctx, lr.bead.ID, lr.id, u)
	if err == beads.ErrGuard {
		return nil
	}
	return err
}

// pauseForLimit stops new runs until the limit resets, or for an hour when
// the reset time is unknown (the next start is the probe).
func (d *Dispatcher) pauseForLimit(ctx context.Context, res agent.Result) {
	until := res.LimitReset
	if until.IsZero() || until.Before(d.Now()) {
		until = d.Now().Add(LimitProbe)
	}
	c, err := config.UpdateControl(func(c *config.Control) {
		if c.LimitUntil.Before(until) {
			c.LimitUntil = until
		}
	})
	if err != nil {
		d.logf("control state: %v", err)
		return
	}
	for _, r := range d.Repos {
		_ = r.Log.Add(events.Event{Event: events.FactoryPaused, Detail: "usage limit until " + c.LimitUntil.Local().Format("15:04")})
	}
	d.send(ctx, notify.Message{Text: fmt.Sprintf("Usage limit hit: new runs paused until %s. The interrupted run will be retried.", c.LimitUntil.Local().Format("Mon 15:04"))})
}

// Shutdown stops every live run and puts its bead back. Interrupted runs are
// not failures.
func (d *Dispatcher) Shutdown() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	for _, lr := range d.liveRuns() {
		lr.run.Kill()
		res := lr.run.Wait()
		d.mu.Lock()
		delete(d.runs, lr.id)
		d.mu.Unlock()
		d.finish(ctx, lr, pipeline.Exit{Result: res, Lost: true})
	}
}

func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		s = s[:n] + "…"
	}
	return s
}

// clip shortens a multi-line message to n bytes, keeping its lines
// (Telegram's limit is 4096).
func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		s = s[:n] + "…"
	}
	return s
}

// finishReview checks a review run's result. A valid one is applied; an
// invalid or missing one goes back to the same session with the errors, up
// to pipeline.MaxRepairs times, and then the run counts as failed.
func (d *Dispatcher) finishReview(ctx context.Context, lr *liveRun, h *runrec.History, e pipeline.Exit) {
	rev, err := checkReview(lr.review, e.Result.Structured)
	if err == nil {
		d.applyReview(ctx, lr, h, rev, e.Result)
		return
	}
	r := lr.repo
	if lr.repairs < pipeline.MaxRepairs {
		lr.repairs++
		if errors.Is(err, errNoResult) {
			err = nil
		}
		d.logf("%s %s: result rejected, repair turn %d: %v", r.Name, lr.bead.ID, lr.repairs, err)
		spec := agent.Spec{Dir: lr.review.Worktree, Model: lr.start.Model, Prompt: pipeline.RepairPrompt(err),
			SessionID: lr.session, Resume: true, JSONSchema: reviewSchema,
			AddDirs: []string{r.Path, r.Git.WorktreesDir()}, AllowedTools: []string{"Read", "Grep", "Glob", "Bash"}, PluginDir: r.PluginDir,
			LogPath: logPath(r, lr.id), PIDPath: pidPath(r, lr.id)}
		lr.done = make(chan agent.Result, 1)
		if serr := d.startAgent(ctx, lr, spec); serr == nil {
			d.mu.Lock()
			d.runs[lr.id] = lr
			d.mu.Unlock()
			_ = r.Log.Add(events.Event{Bead: lr.bead.ID, Title: lr.bead.Title, Event: events.RunRetried, Run: lr.id, Model: lr.start.Model,
				Detail: fmt.Sprintf("result rejected, repair turn %d", lr.repairs), Link: logPath(r, lr.id)})
			return
		} else {
			err = serr
		}
	}
	why := fmt.Sprintf("the review result was rejected after %d repair turns: %s", lr.repairs, oneLine(err.Error(), 600))
	d.finishFailed(ctx, lr, e, why)
	d.cleanupRun(lr)
}

// retryApply puts a run whose result could not be applied back, to be
// applied on the next tick.
func (d *Dispatcher) retryApply(lr *liveRun, res agent.Result, step string, err error) {
	d.logf("%s %s: could not %s, retrying next tick: %v", lr.repo.Name, lr.bead.ID, step, err)
	if lr.run == nil {
		return // rebuilt after a restart: the bead stays claimed, and recover applies the log again
	}
	lr.done = make(chan agent.Result, 1)
	lr.done <- res
	d.mu.Lock()
	d.runs[lr.id] = lr
	d.mu.Unlock()
}

// cleanupRun removes what a finished run leaves behind: its pid file and a
// review's checkout of the PR head.
func (d *Dispatcher) cleanupRun(lr *liveRun) {
	_ = os.Remove(pidPath(lr.repo, lr.id))
	if lr.review != nil || lr.start.Skill == runrec.SkillReview {
		lr.repo.Git.RemoveWorktree(context.Background(), lr.repo.Git.ReviewPath(lr.bead.ID))
	}
}
