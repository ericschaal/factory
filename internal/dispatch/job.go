package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/notify"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
)

// Every run the dispatcher starts is a job: the dispatcher prepares its input
// and working directory and writes a brief; the agent returns a result of the
// job's schema; the dispatcher checks it against the input and, when it
// holds, applies it. The agent writes nothing to bd, pushes nothing and posts
// nothing on GitHub.
type job interface {
	skill() string
	mode() string
	workdir() string
	schema() string
	// workspace is the run's workspace, and inputs the files of its run
	// folder delivered to it, the brief first.
	workspace(r *Repo) string
	inputs() []string
	// check decodes raw against the schema, holds it against the input and
	// the state the run left, and keeps the result for apply. A harvestErr
	// means the state could not be read, and the check is tried again later.
	check(ctx context.Context, d *Dispatcher, r *Repo, raw []byte) error
	// apply carries the checked result out on bead b, with state s, as
	// finish read them after the run. Every step can run twice. An
	// error is retried on the next tick, except a failRun, which ends the run
	// as failed.
	apply(ctx context.Context, d *Dispatcher, lr *liveRun, b *beads.Bead, s pipeline.State) error
	// cleanup removes what the run leaves behind once it is over.
	cleanup(d *Dispatcher, r *Repo)
}

// failRun is an apply error that a retry cannot fix.
type failRun struct{ why string }

func (f failRun) Error() string { return f.why }

var errNoResult = errors.New("the run ended without returning a result")

func runDir(r *Repo, id string) string    { return filepath.Join(runsDir(r), id) }
func briefPath(r *Repo, id string) string { return filepath.Join(runDir(r, id), "brief.md") }
func jobPath(r *Repo, id string) string   { return filepath.Join(runDir(r, id), "job.json") }

// writeRunFiles creates the run folder for id and writes each named file.
func writeRunFiles(r *Repo, id string, files map[string]string) error {
	dir := runDir(r, id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// saved is a job as written next to its log.
type saved struct {
	Skill     string        `json:"skill"`
	Model     string        `json:"model,omitempty"` // the pinned id the run started with
	Review    *reviewJob    `json:"review,omitempty"`
	Implement *implementJob `json:"implement,omitempty"`
}

// prepare builds the run's job and writes its files: the brief, any extra
// files it names, and the job itself, so a restart can still check and apply
// the result.
func (d *Dispatcher) prepare(ctx context.Context, lr *liveRun, st pipeline.State) (job, error) {
	var (
		j     job
		files map[string]string
		err   error
		s     = saved{Skill: lr.start.Skill, Model: lr.start.Model}
	)
	switch lr.start.Skill {
	case runrec.SkillReview:
		s.Review, files, err = d.prepareReview(ctx, lr, st)
		j = s.Review
	case runrec.SkillImplement:
		s.Implement, files, err = d.prepareImplement(ctx, lr, st)
		j = s.Implement
	default:
		return nil, fmt.Errorf("the dispatcher does not run %s", lr.start.Skill)
	}
	if err != nil {
		return nil, err
	}
	js, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return nil, err
	}
	files["job.json"] = string(js)
	if err := writeRunFiles(lr.repo, lr.id, files); err != nil {
		return nil, err
	}
	return j, nil
}

// loadJob reads a run's saved job and the pinned model it ran on; nil if it
// has none.
func loadJob(r *Repo, id string) (job, string) {
	b, err := os.ReadFile(jobPath(r, id))
	if err != nil {
		return nil, ""
	}
	var s saved
	if json.Unmarshal(b, &s) != nil {
		return nil, ""
	}
	switch {
	case s.Review != nil:
		return s.Review, s.Model
	case s.Implement != nil:
		return s.Implement, s.Model
	}
	return nil, ""
}

// spec is the agent run for a job in its workspace, sent prompt, or the
// brief when brief is set: a new session, or a resumed one. startAgent fills
// in the model.
func (d *Dispatcher) spec(ctx context.Context, lr *liveRun, prompt string, brief, resume bool) (agent.Spec, error) {
	r, j := lr.repo, lr.job
	ws := j.workspace(r)
	if brief {
		prompt = d.Workspace.InputPath(ws, briefPath(r, lr.id))
	}
	s := agent.Spec{Dir: j.workdir(), Prompt: prompt,
		SessionID: lr.session, Resume: resume, JSONSchema: j.schema(), PluginDir: r.PluginDir, LogPath: logPath(r, lr.id), PIDPath: pidPath(r, lr.id)}
	if rj, ok := j.(interface{ reviewFrom() string }); ok {
		s.Review = rj.reviewFrom()
	}
	err := d.prepareSpec(ctx, r, lr.id, ws, lr.start.Model, &s, j.inputs())
	return s, err
}

// finishJob checks a run's result. A valid one is applied; an invalid or
// missing one goes back to the same session with the errors, up to
// pipeline.MaxRepairs times, and then the run counts as failed.
func (d *Dispatcher) finishJob(ctx context.Context, lr *liveRun, b *beads.Bead, s pipeline.State, e pipeline.Exit) {
	r := lr.repo
	err := errNoResult
	if e.Result.Structured != nil {
		reportProblem(r, lr.event(), e.Result.Structured, &lr.problem)
		err = lr.job.check(ctx, d, r, e.Result.Structured)
	}
	_, readFailed := errors.AsType[reviewTreeErr](err)
	_, harvestFailed := errors.AsType[harvestErr](err)
	if readFailed || (harvestFailed && pipeline.RetryHarvest(err)) {
		d.retryApply(lr, e, err)
		return
	}
	if err == nil {
		err = lr.job.apply(ctx, d, lr, b, s)
		var fail failRun
		switch {
		case err == nil:
			d.cleanupRun(lr)
		case errors.As(err, &fail):
			d.finishFailed(ctx, lr, s, e, fail.why)
			d.cleanupRun(lr)
		default:
			d.retryApply(lr, e, err)
		}
		return
	}
	if d.stopping {
		e.Lost = true
		d.finish(ctx, lr, e)
		return
	}
	if lr.repairs < pipeline.MaxRepairs {
		lr.repairs++
		rerr := err
		if errors.Is(err, errNoResult) {
			rerr = nil
		}
		d.logf("%s %s: result rejected, repair turn %d: %v", r.Name, lr.bead.ID, lr.repairs, err)
		lr.done = make(chan agentrun.Result, 1)
		spec, serr := d.spec(ctx, lr, pipeline.RepairPrompt(rerr), false, true)
		if serr == nil {
			serr = d.startAgent(ctx, lr, spec)
		}
		if serr == nil {
			d.mu.Lock()
			d.runs[lr.id] = lr
			d.mu.Unlock()
			ev := lr.event()
			ev.Event, ev.Detail, ev.Usage = events.RunRetried, fmt.Sprintf("result rejected, repair turn %d", lr.repairs), nil
			_ = r.Log.Add(ev)
			return
		}
		err = serr
	}
	why := fmt.Sprintf("the %s result was rejected after %d repair turns: %s", lr.job.skill(), lr.repairs, oneLine(err.Error(), 600))
	d.finishFailed(ctx, lr, s, e, why)
	d.cleanupRun(lr)
}

// reportProblem logs what a run's result says looked broken about the run
// itself (contract.Problem), so the retro sees it whatever became of the
// result. last is the problem already logged for this run: a repair turn
// that repeats it logs nothing.
func reportProblem(r *Repo, ev events.Event, raw []byte, last *string) {
	var p contract.Problem
	if json.Unmarshal(raw, &p) != nil {
		return
	}
	text := oneLine(p.Problem, 300)
	if text == "" || text == *last {
		return
	}
	*last = text
	ev.Event, ev.Detail, ev.Usage = events.RunProblem, text, nil
	_ = r.Log.Add(ev)
}

// retryApply puts a run whose result could not be applied back, to be
// applied on the next tick.
func (d *Dispatcher) retryApply(lr *liveRun, e pipeline.Exit, err error) {
	d.logf("%s %s: could not apply the result, retrying next tick: %v", lr.repo.Name, lr.bead.ID, err)
	d.retryCompletion(lr, e)
}

func (d *Dispatcher) retryCompletion(lr *liveRun, e pipeline.Exit) {
	if lr.run == nil {
		return // rebuilt after a restart: recovery retries while the bead stays claimed
	}
	lr.pending = &e
	d.mu.Lock()
	d.runs[lr.id] = lr
	d.mu.Unlock()
}

// cleanupRun removes the job's resources. The runner owns its PID record.
func (d *Dispatcher) cleanupRun(lr *liveRun) {
	if lr.job != nil {
		lr.job.cleanup(d, lr.repo)
	}
}

func (lr *liveRun) claimLost() {
	ev := lr.event()
	ev.Event, ev.Detail = events.RunEnded, "the run no longer holds the claim"
	_ = lr.repo.Log.Add(ev)
}

// releaseTo commits the delivery update and record while the run owns the bead.
// It reports whether the write happened.
func (d *Dispatcher) releaseTo(ctx context.Context, lr *liveRun, s pipeline.State, u beads.Update, w *runrec.Write) (bool, error) {
	u.IfStatus, u.IfAssignee, u.Assignee = beads.StatusInProgress, beads.Ptr(lr.id), beads.Ptr("")
	err := d.commit(ctx, lr.repo, lr.bead.ID, lr.id, s, w, u)
	if errors.Is(err, beads.ErrGuard) {
		lr.claimLost()
		return false, nil
	}
	return err == nil, err
}

// actionUpdate adapts a delivery transition to a bead update and record outcome.
func actionUpdate(b *beads.Bead, s pipeline.State, act pipeline.Action) (beads.Update, string, error) {
	m, err := pipeline.ApplyDelivery(pipeline.LifecycleInput{Bead: *b, State: s}, act)
	if err != nil {
		return beads.Update{}, "", err
	}
	return beads.Update{Status: m.Status, Add: m.Add, Remove: m.Remove}, m.Outcome, nil
}

// ended logs how an applied run ended and, for an escalation, asks the lead.
func (d *Dispatcher) ended(ctx context.Context, lr *liveRun, w runrec.Write, detail string) {
	r := lr.repo
	ev := lr.event()
	ev.Link = w.PR
	ev.Event, ev.Detail = events.RunEnded, fmt.Sprintf("%s after %s", w.Outcome, d.Now().Sub(lr.started).Round(time.Second))
	_ = r.Log.Add(ev)
	if detail != "" {
		ev.Event, ev.Detail, ev.Usage = events.ReviewVerdict, detail, nil
		_ = r.Log.Add(ev)
	}
	if w.Outcome == beads.NeedsHuman {
		d.escalated(ctx, r, lr.bead, notify.Decision, w.Question, w.PR)
	}
}

func eventFiled(id, title, from string) events.Event {
	return events.Event{Bead: id, Title: title, Event: events.BeadFiled, Detail: "discovered in " + from}
}
