package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/events"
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
	tools() []string
	// check decodes raw against the schema, holds it against the input and
	// the state the run left, and keeps the result for apply.
	check(ctx context.Context, r *Repo, raw []byte) error
	// apply carries the checked result out. Every step can run twice. An
	// error is retried on the next tick, except a failRun, which ends the run
	// as failed.
	apply(ctx context.Context, d *Dispatcher, lr *liveRun, h *runrec.History) error
	// cleanup removes what the run leaves behind once it is over.
	cleanup(r *Repo)
}

// failRun is an apply error that a retry cannot fix.
type failRun struct{ why string }

func (f failRun) Error() string { return f.why }

var errNoResult = errors.New("the run ended without returning a result")

// Agents may not do what the dispatcher does for them. Pattern rules are a
// second line: the brief and the skills say it too.
var forbidden = []string{"Bash(git push:*)", "Bash(gh pr create:*)", "Bash(gh pr comment:*)", "Bash(gh pr review:*)",
	"Bash(gh pr merge:*)", "Bash(gh pr close:*)", "Bash(gh pr edit:*)", "Bash(bd:*)"}

func runDir(r *Repo, id string) string    { return filepath.Join(runsDir(r), id) }
func briefPath(r *Repo, id string) string { return filepath.Join(runDir(r, id), "brief.md") }
func jobPath(r *Repo, id string) string   { return filepath.Join(runDir(r, id), "job.json") }

// saved is a job as written next to its log.
type saved struct {
	Skill     string        `json:"skill"`
	Review    *reviewJob    `json:"review,omitempty"`
	Implement *implementJob `json:"implement,omitempty"`
}

// prepare builds the run's job and writes its files: the brief, any extra
// files it names, and the job itself, so a restart can still check and apply
// the result.
func (d *Dispatcher) prepare(ctx context.Context, lr *liveRun, h *runrec.History) (job, error) {
	var (
		j     job
		files map[string]string
		err   error
		s     = saved{Skill: lr.start.Skill}
	)
	switch lr.start.Skill {
	case runrec.SkillReview:
		s.Review, files, err = d.prepareReview(ctx, lr, h)
		j = s.Review
	case runrec.SkillImplement:
		s.Implement, files, err = d.prepareImplement(ctx, lr, h)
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
	if err := os.MkdirAll(runDir(lr.repo, lr.id), 0o755); err != nil {
		return nil, err
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(runDir(lr.repo, lr.id), name), []byte(body), 0o644); err != nil {
			return nil, err
		}
	}
	return j, nil
}

// loadJob reads a run's saved job, nil if it has none.
func loadJob(r *Repo, id string) job {
	b, err := os.ReadFile(jobPath(r, id))
	if err != nil {
		return nil
	}
	var s saved
	if json.Unmarshal(b, &s) != nil {
		return nil
	}
	switch {
	case s.Review != nil:
		return s.Review
	case s.Implement != nil:
		return s.Implement
	}
	return nil
}

// spec is the agent run for a job: a new session, or a resumed one.
func (d *Dispatcher) spec(lr *liveRun, prompt string, resume bool) agent.Spec {
	r, j := lr.repo, lr.job
	return agent.Spec{Dir: j.workdir(), Model: lr.start.Model, Prompt: prompt,
		SessionID: lr.session, Resume: resume, JSONSchema: j.schema(),
		AddDirs: []string{r.Path, r.Git.WorktreesDir()}, AllowedTools: j.tools(), DisallowedTools: forbidden,
		PluginDir: r.PluginDir, LogPath: logPath(r, lr.id), PIDPath: pidPath(r, lr.id)}
}

// finishJob checks a run's result. A valid one is applied; an invalid or
// missing one goes back to the same session with the errors, up to
// pipeline.MaxRepairs times, and then the run counts as failed.
func (d *Dispatcher) finishJob(ctx context.Context, lr *liveRun, h *runrec.History, e pipeline.Exit) {
	r := lr.repo
	err := errNoResult
	if e.Result.Structured != nil {
		err = lr.job.check(ctx, r, e.Result.Structured)
	}
	if err == nil {
		err = lr.job.apply(ctx, d, lr, h)
		var fail failRun
		switch {
		case err == nil:
			d.cleanupRun(lr)
		case errors.As(err, &fail):
			d.finishFailed(ctx, lr, e, fail.why)
			d.cleanupRun(lr)
		default:
			d.retryApply(lr, e.Result, err)
		}
		return
	}
	if lr.repairs < pipeline.MaxRepairs {
		lr.repairs++
		rerr := err
		if errors.Is(err, errNoResult) {
			rerr = nil
		}
		d.logf("%s %s: result rejected, repair turn %d: %v", r.Name, lr.bead.ID, lr.repairs, err)
		lr.done = make(chan agent.Result, 1)
		if serr := d.startAgent(ctx, lr, d.spec(lr, pipeline.RepairPrompt(rerr), true)); serr == nil {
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
	why := fmt.Sprintf("the %s result was rejected after %d repair turns: %s", lr.job.skill(), lr.repairs, oneLine(err.Error(), 600))
	d.finishFailed(ctx, lr, e, why)
	d.cleanupRun(lr)
}

// retryApply puts a run whose result could not be applied back, to be
// applied on the next tick.
func (d *Dispatcher) retryApply(lr *liveRun, res agent.Result, err error) {
	d.logf("%s %s: could not apply the result, retrying next tick: %v", lr.repo.Name, lr.bead.ID, err)
	if lr.run == nil {
		return // rebuilt after a restart: the bead stays claimed, and recover applies the log again
	}
	lr.done = make(chan agent.Result, 1)
	lr.done <- res
	d.mu.Lock()
	d.runs[lr.id] = lr
	d.mu.Unlock()
}

// cleanupRun removes what a finished run leaves behind: its pid file and
// what its job set up.
func (d *Dispatcher) cleanupRun(lr *liveRun) {
	_ = os.Remove(pidPath(lr.repo, lr.id))
	if lr.job != nil {
		lr.job.cleanup(lr.repo)
	}
}

// release frees the run's claim with its outcome: to the next stage, or to
// the lead. It is guarded by the run id, so it writes nothing once released.
func (d *Dispatcher) releaseTo(ctx context.Context, lr *liveRun, act pipeline.Action) error {
	u := beads.Update{IfAssignee: beads.Ptr(lr.id), Status: "open", Assignee: beads.Ptr("")}
	switch a := act.(type) {
	case pipeline.Move:
		u.Remove, u.Add = []string{a.From}, []string{a.To}
	case pipeline.Escalate:
		u.Status, u.Add = "blocked", []string{beads.NeedsHuman}
	}
	err := lr.repo.BD.Update(ctx, lr.bead.ID, lr.id, u)
	if err == nil || errors.Is(err, beads.ErrGuard) {
		return nil
	}
	return err
}

// outcome is the label a run's record names for where the bead went.
func outcome(act pipeline.Action) string {
	if m, ok := act.(pipeline.Move); ok {
		return m.To
	}
	return beads.NeedsHuman
}

// ended logs how an applied run ended and, for an escalation, asks the lead.
func (d *Dispatcher) ended(ctx context.Context, lr *liveRun, w runrec.Write, detail string) {
	r := lr.repo
	ev := events.Event{Bead: lr.bead.ID, Title: lr.bead.Title, Run: lr.id, Model: lr.start.Model, Link: w.PR}
	ev.Event, ev.Detail = events.RunEnded, fmt.Sprintf("%s after %s", w.Outcome, d.Now().Sub(lr.started).Round(1e9))
	_ = r.Log.Add(ev)
	if detail != "" {
		ev.Event, ev.Detail = events.ReviewVerdict, detail
		_ = r.Log.Add(ev)
	}
	if w.Outcome == beads.NeedsHuman {
		rec, _ := runrec.Parse(w.String())
		d.escalated(ctx, r, lr.bead, rec)
	}
}

// writeOnce posts the run's own record unless it is already there.
func (d *Dispatcher) writeOnce(ctx context.Context, lr *liveRun, h *runrec.History, w runrec.Write) error {
	if h.Latest(func(x *runrec.Record) bool { return x.Run() == lr.id && x.Skill() == w.Skill }) != nil {
		return nil
	}
	return lr.repo.BD.Comment(ctx, lr.bead.ID, lr.id, w.String())
}

func eventFiled(id, title, from string) events.Event {
	return events.Event{Bead: id, Title: title, Event: events.BeadFiled, Detail: "discovered in " + from}
}
