package dispatch

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/github"
	"github.com/ericschaal/factory/internal/notify"
	"github.com/ericschaal/factory/internal/pipeline"
)

// observeMain reads the checks at the default branch's head, one GitHub call
// per repo per tick, and tells the lead once per head that is red, or whose
// checks still run past pipeline.MainRunLimit. A failed read
// leaves State empty, so red PRs wait; the lead hears of it once a day per
// error. It returns main's checks and the age of its head.
func (d *Dispatcher) observeMain(ctx context.Context, r *Repo) (github.CI, time.Duration) {
	branch := r.Cfg.Repo.DefaultBranch
	ci, head, age, err := r.mainChecks(ctx, d.Now())
	if err != nil {
		d.logf("%s: checks on %s: %v", r.Name, branch, err)
		day := d.Now().Format("2006-01-02")
		detail := oneLine(err.Error(), 160)
		d.noticeOnce(ctx, r,
			events.Event{Event: events.MainUnreadable, Detail: detail + " (" + day + ")"},
			notify.Notice{Kind: notify.Failed,
				Title: fmt.Sprintf("[%s] the checks on %s cannot be read", r.Name, branch),
				Line:  detail,
				Body:  []string{"Red PRs wait at ci, review and merge until they can be read."}})
		return ci, 0
	}
	d.mu.Lock()
	d.mainRed[r.Name] = len(pipeline.MainRedNotice(ci)) > 0
	d.mu.Unlock()
	sha := head.Oid
	at := sha[:min(12, len(sha))]
	if names := pipeline.MainRedNotice(ci); len(names) > 0 {
		d.noticeOnce(ctx, r,
			events.Event{Event: events.MainRed, Detail: sha},
			notify.Notice{Kind: notify.Failed,
				Title: fmt.Sprintf("[%s] %s is red at %s", r.Name, branch, at),
				Line:  "Failing: " + strings.Join(names, ", ") + ".",
				Body:  []string{"PRs failing the same checks wait instead of going to their authors. The merge line keeps running, so a fix can merge."}})
	}
	if names := pipeline.MainStalledNotice(ci, age); len(names) > 0 {
		d.noticeOnce(ctx, r,
			events.Event{Event: events.MainStalled, Detail: sha},
			notify.Notice{Kind: notify.Failed,
				Title: fmt.Sprintf("[%s] checks still run on %s at %s", r.Name, branch, at),
				Line:  fmt.Sprintf("Still running %s after the commit: %s.", age.Round(time.Minute), strings.Join(names, ", ")),
				Body:  []string{"PRs failing the same checks no longer wait for them and go to their authors. Look at why the runs hang, or cancel them."}})
	}
	return ci, age
}

// mainChecks reads the default branch's head, judges its checks and gives
// the head's age at now (pipeline.MainHeadAge).
func (r *Repo) mainChecks(ctx context.Context, now time.Time) (github.CI, *github.Commit, time.Duration, error) {
	c, err := r.GH.Checks(ctx, r.Cfg.Repo.DefaultBranch)
	if err != nil {
		return github.CI{}, nil, 0, err
	}
	r.mainMu.Lock()
	age, seen := pipeline.MainHeadAge(r.mainHead, c.Oid, c.CommittedAt, now)
	r.mainHead = seen
	r.mainMu.Unlock()
	return github.Evaluate(c.Checks, r.Cfg.Repo.RequiredChecks), c, age, nil
}

// observe gathers one bead's View: its state, and for beads past
// implement, its PR, CI on the PR head, whether the base is ahead of it, and
// whether the latest approval still holds for the current head.
func (d *Dispatcher) observe(ctx context.Context, r *Repo, b *beads.Bead, withPR bool) (pipeline.View, error) {
	v, err := r.observe(ctx, b, withPR)
	if v.PR != nil {
		d.noticePR(r, b, v.PR)
	}
	if err == nil {
		v.CILogs = d.ciLogs(ctx, r, v)
	}
	return v, err
}

// ciLogs reads the end of the failed jobs' logs of each workflow run behind
// a failed check that CI triage judges (pipeline.TriageCI): at stages ci,
// review and merge, on an open PR whose CI failed. It reads them once per
// failed head: a rerun gives the failed jobs new links, and a new push a new
// head. A run whose log cannot be read is left out and read again next tick.
func (d *Dispatcher) ciLogs(ctx context.Context, r *Repo, v pipeline.View) map[int64]string {
	switch v.Bead.Stage() {
	case beads.StageCI, beads.StageReview, beads.StageMerge:
	default:
		return nil
	}
	if v.PR == nil || v.PR.State != github.PROpen || v.CI.State != github.CIFail {
		return nil
	}
	key := []string{v.PR.HeadRefOid}
	for _, c := range v.CI.Failed {
		key = append(key, c.Link())
	}
	k := strings.Join(key, "\n")
	r.logMu.Lock()
	seen, ok := r.ciLogs[v.Bead.ID]
	r.logMu.Unlock()
	if ok && seen.key == k {
		return seen.logs
	}
	logs := map[int64]string{}
	complete := true
	for _, c := range v.CI.Failed {
		id := c.RunID()
		if _, done := logs[id]; done || id == 0 || c.Infra() {
			continue
		}
		log, err := r.GH.FailedLog(ctx, id, ciLogLines)
		if err != nil {
			d.logf("%s %s: log of workflow run %d: %v", r.Name, v.Bead.ID, id, err)
			complete = false
			continue
		}
		logs[id] = log
	}
	if complete {
		r.logMu.Lock()
		if r.ciLogs == nil {
			r.ciLogs = map[string]failedLogs{}
		}
		r.ciLogs[v.Bead.ID] = failedLogs{key: k, logs: logs}
		r.logMu.Unlock()
	}
	return logs
}

// ciLogLines is how many lines of each failed job's log CI triage reads.
const ciLogLines = 150

// failedLogs are the logs ciLogs read for one bead, and the failed head and
// job links they were read at.
type failedLogs struct {
	key  string
	logs map[int64]string
}

func (r *Repo) observe(ctx context.Context, b *beads.Bead, withPR bool) (pipeline.View, error) {
	s, err := r.state(ctx, b)
	if err != nil {
		return pipeline.View{}, err
	}
	v := pipeline.View{Bead: b, State: s}
	if !withPR {
		return v, nil
	}
	v.PR, err = r.findPR(ctx, b, v.State.PR)
	if err != nil || v.PR == nil {
		return v, err
	}
	v.CI = github.Evaluate(v.PR.Checks, r.Cfg.Repo.RequiredChecks)
	if v.PR.State != github.PROpen {
		return v, nil
	}
	base := "origin/" + r.Cfg.Repo.DefaultBranch
	head := v.PR.HeadRefOid
	if !r.Git.Exists(ctx, head) {
		return v, fmt.Errorf("PR head %s: %w", head, pipeline.ErrHeadNotFetched)
	}
	stage := b.Stage()
	needBase := stage == beads.StageMerge ||
		(stage == beads.StageCI && pipeline.ChecksStalled(v.CI)) ||
		((stage == beads.StageCI || stage == beads.StageReview) && v.CI.State == github.CIFail)
	if needBase {
		upToDate, err := r.Git.IsAncestor(ctx, base, head)
		if err != nil {
			return v, err
		}
		v.BaseAhead = !upToDate
		if v.HeadAt, err = r.Git.CommitTime(ctx, head); err != nil {
			return v, err
		}
	}
	v.Approval = pipeline.ReviewApproval(v.State, v.PR.URL)
	if v.Approval.Reviewed != "" {
		// A reviewed sha that does not exist (typed by hand, wrong) never approves.
		if r.Git.Exists(ctx, v.Approval.Reviewed) {
			ok, err := r.Git.CleanUpdate(ctx, v.Approval.Reviewed, head, base)
			if err != nil {
				return v, err
			}
			v.Approval.Valid = ok
		}
	}
	return v, nil
}

// findPR is the bead's PR: url (the state's), else the open PR of its
// bead/<id> branch. nil when it has none. An error GitHub did not answer
// (github.Transient) is marked pipeline.ErrNetwork.
func (r *Repo) findPR(ctx context.Context, b *beads.Bead, url string) (*github.PR, error) {
	var (
		pr  *github.PR
		err error
	)
	if url != "" {
		pr, err = r.GH.PR(ctx, url)
	} else {
		pr, err = r.GH.FindPR(ctx, "bead/"+b.ID)
	}
	if github.Transient(err) {
		err = fmt.Errorf("read the PR: %w: %w", pipeline.ErrNetwork, err)
	}
	return pr, err
}

// fetch fetches origin; a failure is marked pipeline.ErrNetwork.
func (r *Repo) fetch(ctx context.Context) error {
	if err := r.Git.Fetch(ctx); err != nil {
		return fmt.Errorf("git fetch: %w: %w", pipeline.ErrNetwork, err)
	}
	return nil
}
