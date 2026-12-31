package dispatch

// End-to-end tests: real bd and git, a bare git remote, a fake GitHub that
// merges and updates branches on that remote, and a fake agent that plays the
// skills by writing run records and outcome calls with bd, as the contract says.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/github"
	"github.com/ericschaal/factory/internal/gitx"
	"github.com/ericschaal/factory/internal/notify"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
)

type harness struct {
	t     *testing.T
	ctx   context.Context
	repo  string
	gh    *fakeGitHub
	be    *fakeBackend
	n     *fakeNotifier
	ws    *fakeWorkspace
	d     *Dispatcher
	r     *Repo
	bd    *httpBeads
	files map[string][2]string // bead → file name, content
	// claimFlaky: in changes mode after a CI failure, the author judges the
	// failed check flaky instead of changing code.
	claimFlaky bool
	// flakyOnBase: the flaky check fails the same on the base branch.
	flakyOnBase bool
	// alreadyFixed: a changes run for review items commits nothing.
	alreadyFixed bool
	// tweak changes an implement result before it is returned.
	tweak func(in contract.ImplementInput, s agent.Spec, out *contract.Implement)
	// verdict decides a review from its input; nil approves everything.
	verdict func(in contract.ReviewInput, s agent.Spec) contract.Review
	out     lockedBuffer // the dispatcher logs from its runs' goroutines too
	global  *config.Global
	recMu   sync.Mutex
	recs    map[string][]runrec.Doc // records committed, by bead
}

// wsDir is bead id's workspace.
func (h *harness) wsDir(id string) string { return h.ws.dir(beadWS(h.r, id)) }

// workspace creates bead id's workspace as a first run does, on branch
// bead/<id> from main.
func (h *harness) workspace(id string) {
	h.t.Helper()
	if err := h.r.Git.Fetch(h.ctx); err != nil {
		h.t.Fatal(err)
	}
	if err := h.r.syncMirror(h.ctx); err != nil {
		h.t.Fatal(err)
	}
	base, err := h.r.Git.Head(h.ctx, "origin/main")
	if err != nil {
		h.t.Fatal(err)
	}
	if err := h.r.Git.UpdateRef(h.ctx, baseRef(id), base); err != nil {
		h.t.Fatal(err)
	}
	if _, err := h.ws.Clone(h.ctx, h.r, beadWS(h.r, id), "bead/"+id, "main"); err != nil {
		h.t.Fatal(err)
	}
}

func newHarness(t *testing.T, capN int, autoMerge bool) *harness {
	t.Helper()
	for _, tool := range []string{"bd", "git", "dolt"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not installed", tool)
		}
	}
	t.Parallel()
	root := t.TempDir()
	remote := filepath.Join(root, "remote.git")
	repo := filepath.Join(root, "repo")
	run(t, root, "git", "init", "-q", "--bare", "-b", "main", remote)
	run(t, root, "git", "init", "-q", "-b", "main", repo)
	writeFile(t, filepath.Join(repo, "README"), "hello\n")
	writeFile(t, filepath.Join(repo, "shared.txt"), "one\ntwo\nthree\n")
	run(t, repo, "git", "add", ".")
	run(t, repo, "git", "commit", "-qm", "init")
	run(t, repo, "git", "remote", "add", "origin", remote)
	run(t, repo, "git", "push", "-q", "-u", "origin", "main")
	initBeads(t, repo)
	cfg := &config.Repo{Models: config.DefaultModels(), Test: "make check"}
	cfg.Models.Implement = config.ModelList{"claude:claude-sonnet-5-5"}
	cfg.Models.ImplementAdvanced = config.ModelList{"claude:claude-opus-5-5"}
	h := &harness{t: t, ctx: context.Background(), repo: repo, files: map[string][2]string{}}
	h.gh = &fakeGitHub{t: t, remote: remote, rules: github.Rules{MergeMethods: []string{"merge"}, Strict: true}}
	h.n = &fakeNotifier{}
	h.bd = startBDServer(t, repo)
	h.be = &fakeBackend{script: func(s agent.Spec) script {
		if s.JSONSchema == reviewSchema {
			return h.review
		}
		return h.implement
	}, refine: func(context.Context, agent.Spec, <-chan struct{}) agentrun.Result {
		return refineResult(contract.Refine{})
	}}
	h.r = testRepo(&Repo{Name: "t", Path: repo, BD: h.bd, GH: h.gh, Git: &gitx.Repo{Dir: repo}, Log: events.Open(repo, "t"),
		Mirror: filepath.Join(root, "mirrors", "t")}, cfg)
	h.ws = newFakeWorkspace(filepath.Join(root, "workspaces"))
	h.recs = map[string][]runrec.Doc{}
	h.r.onRecord = func(id string, d runrec.Doc) {
		h.recMu.Lock()
		h.recs[id] = append(h.recs[id], d)
		h.recMu.Unlock()
	}
	h.global = &config.Global{Cap: capN, RepoCap: capN, AutoMerge: autoMerge}
	h.d = New(h.global, []*Repo{h.r}, map[string]agent.Backend{"claude": h.be}, h.n, &h.out)
	h.d.Workspace = h.ws
	if err := h.d.sweepWorkspaces(h.ctx); err != nil {
		t.Fatal(err)
	}
	h.d.Control = config.ControlFile(filepath.Join(root, "home", "state.json"))
	// Cleanups run last in, first out: this one ends the runs a tick left
	// going before the repo and TempDir under them are removed.
	t.Cleanup(h.d.Shutdown)
	h.d.loadRules(h.ctx, h.r)
	return h
}

// file creates a bead at stage:implement that writes name with content.
func (h *harness) bead(title, name, content string, labels ...string) string {
	h.t.Helper()
	return h.beadOf("task", title, name, content, labels...)
}

// beadOf is bead with the bead's type.
func (h *harness) beadOf(typ, title, name, content string, labels ...string) string {
	h.t.Helper()
	spec := beads.Spec{
		Title: title, Type: typ, Priority: 2, Description: "test bead",
		Labels:     append([]string{beads.StageImplement, "size:s"}, labels...),
		Acceptance: "- [ ] " + name + " holds the new content\n- [ ] nothing else changes",
	}
	id, err := h.bd.createFixture(h.ctx, spec)
	if err != nil {
		h.t.Fatal(err)
	}
	h.files[id] = [2]string{name, content}
	return id
}

func (h *harness) show(id string) *beads.Bead {
	h.t.Helper()
	b, err := h.bd.Show(h.ctx, id)
	if err != nil {
		h.t.Fatal(err)
	}
	return b
}

// records are the records committed to bead id, oldest first, but for the queue's
// bookkeeping (mode queued), which the tests below do not follow.
func (h *harness) records(id string) []runrec.Doc {
	return slices.DeleteFunc(h.allRecords(id), func(d runrec.Doc) bool { return d.Mode == runrec.ModeQueued })
}

// allRecords are all the records committed to bead id.
func (h *harness) allRecords(id string) []runrec.Doc {
	h.recMu.Lock()
	defer h.recMu.Unlock()
	return append([]runrec.Doc(nil), h.recs[id]...)
}

// stateIsRecords checks that the state stored on the bead is what stepping
// through the records committed to it gives (times aside), so no move wrote
// a state that skips or repeats a record.
func (h *harness) stateIsRecords(id string) {
	h.t.Helper()
	stored, ok, err := pipeline.LoadState(h.show(id))
	if !ok || err != nil {
		h.t.Fatalf("%s: state %v %v", id, ok, err)
	}
	var replayed pipeline.State
	for _, d := range h.allRecords(id) {
		replayed = pipeline.Step(replayed, pipeline.Event{Record: &d})
	}
	for _, s := range []*pipeline.State{&stored, &replayed} {
		s.Updated, s.Review.Since = time.Time{}, time.Time{}
	}
	a, _ := json.Marshal(stored)
	b, _ := json.Marshal(replayed)
	if string(a) != string(b) {
		h.t.Errorf("%s: stored state\n%s\nis not the replayed one\n%s", id, a, b)
	}
}

// lockedBuffer is a bytes.Buffer safe for concurrent writes and reads.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func count[T any](xs []T, match func(T) bool) int {
	n := 0
	for _, r := range xs {
		if match(r) {
			n++
		}
	}
	return n
}

// failed reports whether r is the dispatcher's record of a failed run.
func failed(r runrec.Doc) bool {
	return r.Skill == runrec.SkillDispatch && (r.Mode == runrec.ModeCrash || r.Mode == runrec.ModeTimeout)
}

// tick runs one dispatcher tick, then lets runs that finish quickly finish.
func (h *harness) tick() {
	h.d.Tick(h.ctx)
	deadline := time.Now().Add(5 * time.Second)
	for _, lr := range h.d.liveRuns() {
		for len(lr.done) == 0 && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
	}
}

// until ticks until cond holds.
func (h *harness) until(what string, ticks int, cond func() bool) {
	h.t.Helper()
	for i := 0; i < ticks; i++ {
		if cond() {
			return
		}
		h.tick()
	}
	if !cond() {
		h.t.Fatalf("never reached: %s\n--- dispatcher output\n%s", what, h.out.String())
	}
}

func (h *harness) closed(ids ...string) func() bool {
	return func() bool {
		for _, id := range ids {
			b := h.show(id)
			if b.Status != beads.StatusClosed {
				return false
			}
			h.assertClosed(b)
		}
		return true
	}
}

// Check the stored result before another tick or a restart can repair it.
func (h *harness) assertClosed(b *beads.Bead) {
	h.t.Helper()
	s, _, err := pipeline.LoadState(b)
	if err != nil {
		h.t.Fatal(err)
	}
	phase, err := pipeline.Lifecycle(pipeline.LifecycleInput{Bead: *b, State: s})
	if err != nil || phase != pipeline.LifecycleClosed {
		h.t.Fatalf("%s closed with lifecycle %q and labels %v: %v", b.ID, phase, b.Labels, err)
	}
}

// ---- the skills, played by a fake agent ----

// job reads the run's saved job, as the agent reads its brief.
func (h *harness) job(s agent.Spec) saved {
	h.t.Helper()
	raw, err := os.ReadFile(filepath.Join(strings.TrimSuffix(s.LogPath, ".log"), "job.json"))
	if err != nil {
		h.t.Error(err)
		return saved{}
	}
	var j saved
	if err := json.Unmarshal(raw, &j); err != nil {
		h.t.Error(err)
	}
	return j
}

func result(v any) agentrun.Result {
	out, _ := json.Marshal(v)
	return agentrun.Result{Structured: out}
}

// implement plays implement-bead: it commits in the worktree the dispatcher
// prepared and returns a typed result. The dispatcher pushes and opens the PR.
func (h *harness) implement(_ context.Context, s agent.Spec, _ <-chan struct{}) agentrun.Result {
	in := h.job(s).Implement.In
	// The clone has no identity: the run's comes from its environment.
	git := func(args ...string) string { return runEnv(h.t, s.Dir, s.Env, "git", args...) }
	out := contract.Implement{Outcome: contract.Outcome{Kind: "done"}, Title: "feat: " + in.Bead.ID, Summary: "fake run", Criteria: []contract.Evidence{}, Derived: []contract.Derived{}, Choices: []string{}, Answers: []contract.EarlierCheck{}, Discovered: []contract.BeadSpec{}}
	switch {
	case h.claimFlaky && len(in.Failed) > 0:
		out.Outcome.Kind = "flaky"
		out.Outcome.Flaky = &contract.Flaky{Checks: []string{in.Failed[0].Check}, Evidence: "fails on main too"}
		if h.flakyOnBase {
			out.Outcome.Flaky.OnBase = out.Outcome.Flaky.Checks
		}
		return result(out)
	case in.Merge == "conflicts":
		git("checkout", "--ours", ".")
		git("add", "-A")
		git("commit", "-q", "--no-edit")
	case in.Merge == "clean", s.Resume && strings.Contains(s.Prompt, "rejected"):
		// A clean update needs no commit; a repair turn fixes only the result.
	case in.Mode == "changes" && h.alreadyFixed && len(in.Items) > 0:
	case in.Mode == "changes":
		git("commit", "-q", "--allow-empty", "-m", "fix: "+in.Bead.ID)
	default:
		f, ok := h.files[in.Bead.ID]
		if !ok { // filed by a plan
			f = [2]string{in.Bead.ID + ".txt", "x\n"}
		}
		writeFile(h.t, filepath.Join(s.Dir, f[0]), f[1])
		git("add", ".")
		git("commit", "-qm", "feat: "+in.Bead.ID)
	}
	for _, c := range in.Criteria {
		out.Criteria = append(out.Criteria, contract.Evidence{N: c.N, Evidence: "fake test"})
	}
	for _, it := range in.Items {
		out.Answers = append(out.Answers, contract.EarlierCheck{N: it.N, Fixed: true, Note: "done"})
	}
	out.Tested = git("rev-parse", "HEAD")
	if h.tweak != nil {
		h.tweak(in, s, &out)
	}
	return result(out)
}

// review plays review-pr: it reads its input and returns a typed result,
// approving everything unless h.verdict says otherwise.
func (h *harness) review(_ context.Context, s agent.Spec, _ <-chan struct{}) agentrun.Result {
	in := h.job(s).Review.In
	if s.Dir != in.Worktree || in.PR.Head == "" {
		h.t.Errorf("review spec without the PR checkout: %+v", s)
	}
	var rev contract.Review
	if h.verdict != nil {
		rev = h.verdict(in, s)
	} else {
		rev = approve(in)
	}
	return result(rev)
}

// approve is a merge verdict that answers everything in the input.
func approve(in contract.ReviewInput) contract.Review {
	rev := contract.Review{Verdict: "merge", Criteria: []contract.CriterionCheck{}, Earlier: []contract.EarlierCheck{}, Changes: []contract.Change{}, Risks: []string{}, Covered: contract.CoveredRisks{}}
	for _, c := range in.Criteria {
		rev.Criteria = append(rev.Criteria, contract.CriterionCheck{N: c.N, Met: true, Evidence: "checked"})
	}
	for _, e := range in.Earlier {
		rev.Earlier = append(rev.Earlier, contract.EarlierCheck{N: e.N, Fixed: true, Note: "fixed"})
	}
	return rev
}

// ---- scenarios ----

// The #120 case: two approved PRs; the first merges, the second falls behind,
// is updated from main, CI reruns, and it merges with no second review. A
// repo that does not require PRs to be up to date gets the same update: CI
// must run against the main a PR merges into.
func TestE2EBehindPRIsUpdatedAndMergedWithoutReReview(t *testing.T) {
	for _, strict := range []bool{true, false} {
		t.Run(fmt.Sprintf("strict=%v", strict), func(t *testing.T) {
			behindPRIsUpdated(t, strict)
		})
	}
}

func behindPRIsUpdated(t *testing.T, strict bool) {
	h := newHarness(t, 2, true)
	h.gh.rules.Strict = strict
	h.d.loadRules(h.ctx, h.r)
	a := h.bead("Add a", "a.txt", "a\n")
	b := h.bead("Add b", "b.txt", "b\n")
	h.until("both merged", 40, h.closed(a, b))

	for _, id := range []string{a, b} {
		if n := count(h.records(id), func(r runrec.Doc) bool { return r.Skill == runrec.SkillReview }); n != 1 {
			t.Errorf("%s: %d reviews, want 1", id, n)
		}
	}
	evs, _ := events.Read(events.Path(h.repo))
	updated := false
	for _, e := range evs {
		updated = updated || (e.Event == "pr.updated")
	}
	if !updated {
		t.Errorf("no pr.updated event:\n%s", h.out.String())
	}
	main := run(t, h.gh.remote, "git", "ls-tree", "--name-only", "main")
	if !strings.Contains(main, "a.txt") || !strings.Contains(main, "b.txt") {
		t.Errorf("main lacks a merged file: %s", main)
	}
	if _, err := os.Stat(h.wsDir(a)); !os.IsNotExist(err) {
		t.Errorf("worktree for %s not removed", a)
	}
	if !strings.Contains(h.n.texts(), "✅ Merged") {
		t.Errorf("no merge notice: %s", h.n.texts())
	}
}

// Each run works in a plain clone of its own, and nothing it writes in the
// clone's .git runs when the dispatcher takes its work: the branch is fetched
// from the clone and pushed from the dispatcher's repository.
func TestE2ENothingARunPlantsInItsCloneRuns(t *testing.T) {
	h := newHarness(t, 2, true)
	markers := t.TempDir()
	h.tweak = func(_ contract.ImplementInput, s agent.Spec, _ *contract.Implement) {
		if got := run(t, s.Dir, "git", "rev-parse", "--git-common-dir"); got != ".git" {
			t.Errorf("the run's folder %s shares the .git at %s", s.Dir, got)
		}
		touch := func(name string) string { return "touch '" + filepath.Join(markers, name) + "'" }
		for _, hook := range []string{"pre-push", "post-checkout", "post-merge", "reference-transaction"} {
			writeFile(t, filepath.Join(s.Dir, ".git", "hooks", hook), "#!/bin/sh\n"+touch(hook)+"\n")
			if err := os.Chmod(filepath.Join(s.Dir, ".git", "hooks", hook), 0o755); err != nil {
				t.Error(err)
			}
		}
		writeFile(t, filepath.Join(s.Dir, ".git", "fsmonitor.sh"), "#!/bin/sh\n"+touch("fsmonitor")+"\n")
		if err := os.Chmod(filepath.Join(s.Dir, ".git", "fsmonitor.sh"), 0o755); err != nil {
			t.Error(err)
		}
		run(t, s.Dir, "git", "config", "core.fsmonitor", filepath.Join(s.Dir, ".git", "fsmonitor.sh"))
		run(t, s.Dir, "git", "config", "core.sshCommand", touch("ssh")+";")
		// What the planting itself set off is the run's own doing.
		entries, _ := os.ReadDir(markers)
		for _, e := range entries {
			os.Remove(filepath.Join(markers, e.Name()))
		}
	}
	a := h.bead("Add a", "a.txt", "a\n")
	b := h.bead("Add b", "b.txt", "b\n")
	h.until("both merged", 40, h.closed(a, b))
	if entries, _ := os.ReadDir(markers); len(entries) != 0 {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("the dispatcher ran what a run planted in its clone: %v", names)
	}
}

// GitHub dropped the event that starts CI: after NoChecksAfter, a PR the base
// moved past is updated, which starts CI. The update moved the remote branch,
// so the author's next run (CI failed on the new head) fast-forwards its
// worktree first, and its push goes through.
func TestE2ENoChecksUpdatesTheBranch(t *testing.T) {
	h := newHarness(t, 1, true)
	id := h.bead("Add a", "a.txt", "a\n")
	var mu sync.Mutex
	first := ""
	h.gh.ci = func(head string, attempt int) string {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case first == "" || head == first:
			first = head
			return "none"
		case attempt == 0 && !strings.HasPrefix(first, "done:"):
			first = "done:" + first // fail once, on the updated head
			return "fail"
		}
		return "pass"
	}
	h.until("PR open", 10, func() bool { return h.show(id).Stage() == beads.StageCI })
	writeFile(t, filepath.Join(h.repo, "m.txt"), "m\n")
	run(t, h.repo, "git", "add", "m.txt")
	run(t, h.repo, "git", "commit", "-qm", "main moves")
	run(t, h.repo, "git", "push", "-q", "origin", "main")
	h.tick()
	if h.show(id).Stage() != beads.StageCI {
		t.Fatalf("moved before NoChecksAfter: %s", h.show(id).Stage())
	}
	h.d.SetNow(func() time.Time { return time.Now().Add(pipeline.NoChecksAfter + time.Minute) })
	h.until("merged", 30, h.closed(id))
	evs, _ := events.Read(events.Path(h.repo))
	restarts := 0
	for _, e := range evs {
		if e.Event == "ci.restart" {
			restarts++
		}
		if e.Event == "ci.none" {
			t.Errorf("the lead was told: %+v", e)
		}
	}
	if restarts != 1 {
		t.Errorf("%d CI restarts, want 1:\n%s", restarts, h.out.String())
	}
}

// A check waits for approval of its environment deployment: the lead hears
// of it once per PR head, at stage ci and again in the merge line after the
// update from the base makes a new head, and the bead waits until approved.
func TestE2EWaitingApprovalTellsTheLeadOncePerHead(t *testing.T) {
	h := newHarness(t, 1, true)
	var mu sync.Mutex
	approved := map[string]bool{}
	h.gh.ci = func(head string, _ int) string {
		mu.Lock()
		defer mu.Unlock()
		if approved[head] {
			return "pass"
		}
		return "waiting"
	}
	approve := func(head string) {
		mu.Lock()
		approved[head] = true
		mu.Unlock()
	}
	notices := func() []notify.Message {
		var ms []notify.Message
		for _, m := range h.n.messages() {
			if strings.Contains(m.Text, "approve their environment deployment") {
				ms = append(ms, m)
			}
		}
		return ms
	}
	id := h.bead("Waits", "w.txt", "w\n")
	h.until("PR open", 10, func() bool { return h.show(id).Stage() == beads.StageCI })
	h.tick()
	h.tick()
	if b := h.show(id); b.Stage() != beads.StageCI || b.Has(beads.NeedsHuman) {
		t.Fatalf("moved while waiting for approval: %s %v", b.Status, b.Labels)
	}
	ms := notices()
	if len(ms) != 1 {
		t.Fatalf("%d notices at one head, want 1:\n%s", len(ms), h.n.texts())
	}
	s, _, _ := pipeline.LoadState(h.show(id))
	if s.PR == "" || !strings.Contains(ms[0].Text, s.PR) || !strings.Contains(ms[0].Text, "test") {
		t.Errorf("the notice does not link the PR or name the check:\n%s", ms[0].Text)
	}

	h.gh.mu.Lock()
	h.gh.mergeErr = "error connecting to api.github.com" // holds it at merge, recording nothing
	h.gh.mu.Unlock()
	first := h.headOf(id)
	approve(first)
	h.until("at merge", 20, func() bool { return h.show(id).Stage() == beads.StageMerge })
	writeFile(t, filepath.Join(h.repo, "m.txt"), "m\n")
	run(t, h.repo, "git", "add", "m.txt")
	run(t, h.repo, "git", "commit", "-qm", "main moves")
	run(t, h.repo, "git", "push", "-q", "origin", "main")
	h.gh.mu.Lock()
	h.gh.mergeErr = ""
	h.gh.mu.Unlock()
	h.until("updated", 5, func() bool { return h.headOf(id) != first })
	h.tick()
	h.tick()
	if b := h.show(id); b.Stage() != beads.StageMerge || b.Status != "open" {
		t.Fatalf("moved while waiting for approval in the merge line: %s %v", b.Status, b.Labels)
	}
	if n := len(notices()); n != 2 {
		t.Fatalf("%d notices after a new head, want 2:\n%s", n, h.n.texts())
	}
	approve(h.headOf(id))
	h.until("merged", 10, h.closed(id))
}

// The update that restarts CI on a head with no checks fails: nothing is
// recorded, so the next tick tries it again, and the restart that goes
// through is recorded on the bead.
func TestE2ENoChecksRetriesAFailedUpdate(t *testing.T) {
	h := newHarness(t, 1, false)
	id := h.bead("Add a", "a.txt", "a\n")
	var mu sync.Mutex
	first := ""
	h.gh.ci = func(head string, _ int) string {
		mu.Lock()
		defer mu.Unlock()
		if first == "" || head == first {
			first = head
			return "none"
		}
		return "pass"
	}
	h.until("PR open", 10, func() bool { return h.show(id).Stage() == beads.StageCI })
	writeFile(t, filepath.Join(h.repo, "m.txt"), "m\n")
	run(t, h.repo, "git", "add", "m.txt")
	run(t, h.repo, "git", "commit", "-qm", "main moves")
	run(t, h.repo, "git", "push", "-q", "origin", "main")
	h.gh.mu.Lock()
	h.gh.updateErr = "HTTP 502: Bad Gateway"
	h.gh.mu.Unlock()
	h.d.SetNow(func() time.Time { return time.Now().Add(pipeline.NoChecksAfter + time.Minute) })
	stalled := func() int {
		return count(h.records(id), func(r runrec.Doc) bool { return r.Mode == runrec.ModeStalled })
	}
	updates := func() int {
		h.gh.mu.Lock()
		defer h.gh.mu.Unlock()
		return h.gh.updates
	}
	h.tick()
	h.tick()
	if n := updates(); n != 2 {
		t.Fatalf("%d updates tried in two ticks, want 2:\n%s", n, h.out.String())
	}
	if n := stalled(); n != 0 {
		t.Fatalf("%d restarts recorded while the update failed", n)
	}
	h.gh.mu.Lock()
	h.gh.updateErr = ""
	h.gh.mu.Unlock()
	h.tick()
	if n := stalled(); n != 1 {
		t.Fatalf("%d restarts recorded after the update went through, want 1:\n%s", n, h.out.String())
	}
	s, _, _ := pipeline.LoadState(h.show(id))
	if m := s.MergesAt(h.headOf(id)); m.Restarts != 1 {
		t.Errorf("the restart is not counted at the head it left: %+v", s.Merges)
	}
	h.stateIsRecords(id)
}

// A behind PR that conflicts goes back to its author with "update from main",
// and is reviewed again after the author resolves it.
func TestE2EConflictGoesBackToAuthor(t *testing.T) {
	h := newHarness(t, 2, true)
	a := h.bead("Edit shared A", "shared.txt", "one\nA\nthree\n")
	b := h.bead("Edit shared B", "shared.txt", "one\nB\nthree\n")
	h.until("both merged", 60, h.closed(a, b))

	var conflicted string
	for _, id := range []string{a, b} {
		if count(h.records(id), func(r runrec.Doc) bool { return strings.HasPrefix(r.Handoff, "update from main") }) > 0 {
			conflicted = id
		}
	}
	if conflicted == "" {
		t.Fatalf("no bead was sent back with \"update from main\":\n%s", h.out.String())
	}
	recs := h.records(conflicted)
	if n := count(recs, func(r runrec.Doc) bool { return r.Skill == runrec.SkillReview }); n != 2 {
		t.Errorf("%s: %d reviews, want 2 (the resolution is new code)", conflicted, n)
	}
	if n := count(recs, func(r runrec.Doc) bool { return r.Skill == runrec.SkillImplement && r.Mode == "changes" }); n != 1 {
		t.Errorf("%s: %d changes runs, want 1", conflicted, n)
	}
	h.stateIsRecords(a)
	h.stateIsRecords(b)
}

// Each writer holds its own guard: the tick does not write on a bead that
// waits on the lead, and a run's release writes nothing once its claim is
// gone. Neither leaves a state or a comment behind.
func TestE2EWritersHaveTheirOwnGuards(t *testing.T) {
	h := newHarness(t, 0, false)
	id := h.bead("Guarded", "g.txt", "g\n")
	if err := h.bd.Update(h.ctx, id, "eric", beads.Update{Status: "blocked", Add: []string{beads.NeedsHuman}}); err != nil {
		t.Fatal(err)
	}
	v := pipeline.View{Bead: h.show(id)}
	w := h.d.dispatcherRecord(v, runrec.ModeCI, beads.StageChanges, "x", nil)
	tickGuard := beads.Update{IfAssignee: beads.Ptr(""), IfStatus: "open", Status: "open"}
	if err := h.d.commit(h.ctx, h.r, id, actorDispatcher, v.State, &w, tickGuard); !errors.Is(err, beads.ErrGuard) {
		t.Errorf("tick on a blocked bead: %v", err)
	}
	lr := &liveRun{id: "factory-gone", repo: h.r, bead: h.show(id)}
	h.d.finishFailed(h.ctx, lr, pipeline.State{}, pipeline.Exit{}, "stopped")
	b := h.show(id)
	if _, ok, _ := pipeline.LoadState(b); ok || len(h.records(id)) != 0 || b.Status != "blocked" {
		t.Errorf("a refused write left something: %+v %d records", b, len(h.records(id)))
	}
}

func (h *harness) crashTwice() string {
	h.t.Helper()
	id := h.bead("Crashy", "c.txt", "c\n")
	// A refinement can take the only slot between attempts. Wait for it
	// just as tick waits for the fake agent to finish each turn.
	h.until("escalated", 2*(1+pipeline.MaxRepairs)+2, func() bool {
		h.waitRefine()
		return h.show(id).Has(beads.NeedsHuman)
	})
	return id
}

// A run that ends without the outcome contract is retried once; the second
// failure goes to the lead.
func TestE2ECrashRetryThenEscalate(t *testing.T) {
	h := newHarness(t, 1, true)
	h.be.script = func(agent.Spec) script {
		return func(context.Context, agent.Spec, <-chan struct{}) agentrun.Result {
			return agentrun.Result{Text: "oops"}
		}
	}
	id := h.crashTwice()
	b := h.show(id)
	if b.Status != "blocked" || b.Stage() != beads.StageImplement || b.Assignee != "" {
		t.Fatalf("bead %+v", b)
	}
	recs := h.records(id)
	if n := count(recs, failed); n != 2 {
		t.Fatalf("%d failure records, want 2", n)
	}
	if !strings.Contains(recs[len(recs)-1].Question.Text(), "failed twice") {
		t.Errorf("no question on the escalation: %+v", recs[len(recs)-1])
	}
	if !strings.Contains(h.n.texts(), "🛑 Stuck") || !strings.Contains(h.n.texts(), "I&#39;ll try again in a fresh run. OK?") ||
		!h.n.hasButton("OK") || !h.n.hasButton("Stop") || !h.n.hasButton("Tell me more") {
		t.Errorf("no stuck notice: %s", h.n.texts())
	}
	if strings.Contains(recs[len(recs)-1].Question.Text(), "Drop") {
		t.Errorf("the question offers Drop as an option: %s", recs[len(recs)-1].Question.Text())
	}
	// Each run got its repair turns, in its own session; then the retry was
	// a fresh run on the same tier's model.
	var fresh []agent.Spec
	session := ""
	for i, s := range h.be.specs {
		if !s.Resume {
			fresh, session = append(fresh, s), fmt.Sprintf("session-%d", i+1) // as fakeBackend names it
		} else if s.SessionID != session {
			t.Errorf("turn %d resumed %q, want %s, the session its run started in", i+1, s.SessionID, session)
		}
	}
	if len(fresh) != 2 || len(h.be.specs) != 2*(1+pipeline.MaxRepairs) || fresh[1].Model != "claude-sonnet-5-5" {
		t.Errorf("%d runs, %d turns, retry model %s; want 2, %d, claude-sonnet-5-5", len(fresh), len(h.be.specs), fresh[len(fresh)-1].Model, 2*(1+pipeline.MaxRepairs))
	}
	// The state is on the bead, and a hand comment is not an answer.
	if err := h.r.BD.Comment(h.ctx, id, "eric", "a note, not an answer"); err != nil {
		t.Fatal(err)
	}
	s, ok, err := pipeline.LoadState(h.show(id))
	if !ok || err != nil || s.Failures != 2 || s.Question == nil || s.Question.ID == "" || s.Answer != "" {
		t.Fatalf("state on the bead: %v %v %+v", ok, err, s)
	}
	// Silence is not an answer: the bead waits for the lead.
	h.tick()
	h.tick()
	if b := h.show(id); b.Status != "blocked" || !b.Has(beads.NeedsHuman) {
		t.Fatalf("the bead moved on without an answer: %+v", b)
	}
	// Tell me more shows the options and changes nothing.
	h.d.HandleReply(h.ctx, notify.Reply{Data: answerData("t", id, s.Question.ID, "more")})
	if !strings.Contains(h.n.texts(), "A) Try again in a fresh run") || !h.n.hasButton("B") || h.show(id).Status != "blocked" {
		t.Fatalf("tell me more: %s", h.n.texts())
	}
	// OK takes the recommended path; the bead goes back to work with a fresh failure count.
	press := notify.Reply{Data: answerData("t", id, s.Question.ID, "ok")}
	h.d.HandleReply(h.ctx, press)
	want := "OK: " + s.Question.Proposal
	if s, _, _ := pipeline.LoadState(h.show(id)); s.Failures != 0 || s.Answer != want {
		t.Errorf("state after the answer: %+v", s)
	}
	h.d.HandleReply(h.ctx, press)
	if s, _, _ := pipeline.LoadState(h.show(id)); s.Answer != want {
		t.Errorf("a second press of OK was taken: %q", s.Answer)
	}
	h.tick()
	h.tick()
	if b := h.show(id); b.Has(beads.NeedsHuman) {
		t.Fatalf("one failure after an answer escalated again: %+v", b)
	}
}

// press presses choice ("ok", a letter) on the bead's latest question and
// returns the reply.
func (h *harness) press(id, choice string) string {
	h.t.Helper()
	s, _, err := pipeline.LoadState(h.show(id))
	if err != nil || s.Question == nil {
		h.t.Fatalf("%s: no question to press %s on: %v", id, choice, err)
	}
	before := len(h.n.messages())
	h.d.HandleReply(h.ctx, notify.Reply{Data: answerData("t", id, s.Question.ID, choice)})
	ms := h.n.messages()
	if len(ms) != before+1 {
		h.t.Fatalf("%d replies to %s, want 1", len(ms)-before, choice)
	}
	return ms[before].Text
}

// startsNone ticks n times and fails if a run starts.
func (h *harness) startsNone(n int) {
	h.t.Helper()
	h.be.mu.Lock()
	before := len(h.be.specs)
	h.be.mu.Unlock()
	for range n {
		h.tick()
	}
	h.be.mu.Lock()
	defer h.be.mu.Unlock()
	if len(h.be.specs) != before {
		h.t.Errorf("%d runs started over %d ticks, want none: %+v", len(h.be.specs)-before, n, h.be.specs[before:])
	}
}

// An option that asks the lead to act first records the choice and starts
// nothing: the bead waits until the lead answers again, and the next run
// gets the choice with the answer.
func TestE2EActFirstWaitsForTheLead(t *testing.T) {
	h := newHarness(t, 1, true)
	var mu sync.Mutex
	var answers []string // each run's answer from the lead, in its brief
	runs := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(answers)
	}
	h.be.script = func(s agent.Spec) script {
		return func(context.Context, agent.Spec, <-chan struct{}) agentrun.Result {
			if !s.Resume {
				mu.Lock()
				answers = append(answers, h.job(s).Implement.In.Answer)
				mu.Unlock()
			}
			return agentrun.Result{Text: "oops"}
		}
	}
	id := h.crashTwice()
	chose := "Go with B: Read the run log, then reply with what to change."
	if got := h.press(id, "B"); !strings.Contains(got, "noted") {
		t.Errorf("B replied %q", got)
	}
	waits := func() {
		t.Helper()
		b := h.show(id)
		s, _, _ := pipeline.LoadState(b)
		if b.Status != "blocked" || !b.Has(beads.NeedsHuman) || s.Answer != chose {
			t.Fatalf("after B: status %s, labels %v, answer %q", b.Status, b.Labels, s.Answer)
		}
	}
	waits()
	h.startsNone(3)
	waits()
	again := h.press(id, "B")
	if !strings.Contains(again, "noted already") {
		t.Errorf("a second B replied %q", again)
	}
	waits()

	// The lead answers again by replying to that message.
	n := len(runs())
	h.d.HandleReply(h.ctx, notify.Reply{Text: "Use the other API.", ReplyTo: again})
	if b := h.show(id); b.Status != "open" || b.Has(beads.NeedsHuman) {
		t.Fatalf("after the reply: status %s, labels %v", b.Status, b.Labels)
	}
	h.until("ran again", 5, func() bool { return len(runs()) > n })
	if got, want := runs()[n], chose+"\n\nUse the other API."; got != want {
		t.Errorf("the run after the answer got %q, want %q", got, want)
	}
}

// Take it over hands the bead to the lead: blocked without needs-human, and
// no run starts on it.
func TestE2ETakeItOverHoldsTheBead(t *testing.T) {
	h, id := takenOver(t)
	held := func() {
		t.Helper()
		if b := h.show(id); b.Status != "blocked" || b.Has(beads.NeedsHuman) || b.Stage() != beads.StageReview {
			t.Fatalf("after Take it over: status %s, labels %v", b.Status, b.Labels)
		}
	}
	held()
	h.startsNone(3)
	held()
	if st := Status(h.ctx, h.global, h.d.Control, h.d.Repos, h.d.Now()); !strings.Contains(st, fmt.Sprintf("%-9s %s", "held", id)) {
		t.Errorf("status does not list it as held:\n%s", st)
	}
	if got := h.press(id, "A"); !strings.Contains(got, "not waiting on you") {
		t.Errorf("a press after Take it over replied %q", got)
	}
	held()
}

// takenOver runs a bead past the review round limit and answers Take it
// over, so the lead holds it at review.
func takenOver(t *testing.T) (*harness, string) {
	t.Helper()
	h := newHarness(t, 1, true)
	h.d.reviewRounds = 1
	h.verdict = func(in contract.ReviewInput, _ agent.Spec) contract.Review {
		rev := approve(in)
		rev.Verdict = "changes"
		rev.Changes = []contract.Change{{Kind: "tests", File: "o.txt", Problem: "untested", Fix: "test it"}}
		return rev
	}
	id := h.bead("Over to you", "o.txt", "o\n")
	h.until("escalated", 30, func() bool { return h.show(id).Has(beads.NeedsHuman) })
	if s, _, _ := pipeline.LoadState(h.show(id)); !strings.Contains(s.Question.OptionsText(), "B) Take it over") {
		t.Fatalf("not the review rounds question:\n%s", s.Question.Text())
	}
	if got := h.press(id, "B"); !strings.Contains(got, "is yours") {
		t.Errorf("B replied %q", got)
	}
	return h, id
}

// Another round at the review round limit sends the open items straight to
// the author: the bead leaves review for changes, and the next run is the
// author's, not a second review of the same head.
func TestE2EAnotherRoundGoesToTheAuthor(t *testing.T) {
	h := newHarness(t, 1, true)
	h.d.reviewRounds = 1
	h.verdict = func(in contract.ReviewInput, _ agent.Spec) contract.Review {
		rev := approve(in)
		rev.Verdict = "changes"
		rev.Changes = []contract.Change{{Kind: "tests", File: "a.txt", Problem: "untested", Fix: "test it"}}
		return rev
	}
	id := h.bead("One more", "a.txt", "a\n")
	h.until("escalated", 30, func() bool { return h.show(id).Has(beads.NeedsHuman) })
	reviews := func() int {
		return count(h.records(id), func(r runrec.Doc) bool { return r.Skill == runrec.SkillReview })
	}
	before := reviews()
	if got := h.press(id, "A"); !strings.Contains(got, "back to work") {
		t.Fatalf("A replied %q", got)
	}
	if b := h.show(id); b.Stage() != beads.StageChanges || b.Has(beads.NeedsHuman) {
		t.Fatalf("after Another round: stage %s, labels %v; want %s", b.Stage(), b.Labels, beads.StageChanges)
	}
	h.tick()
	if n := reviews(); n != before {
		t.Errorf("%d reviews after Another round, want %d: the same head was reviewed again", n, before)
	}
}

// A bead the lead took over is closed out when they merge its PR by hand,
// and dropped when they close it without merging.
func TestE2ETakenOverBeadClosedOutWhenPRCloses(t *testing.T) {
	for _, c := range []struct {
		name  string
		close func(h *harness)
		check func(h *harness, id string)
	}{
		{"closed", func(h *harness) {
			h.gh.mu.Lock()
			h.gh.find("1").state = "CLOSED"
			h.gh.mu.Unlock()
		}, func(h *harness, id string) { h.assertDropped(id) }},
		{"merged", func(h *harness) { h.gh.mergeByHand(h.t, 1) }, func(h *harness, id string) {
			if st := h.gh.find("1").state; st != "MERGED" {
				h.t.Errorf("PR state %s, want MERGED", st)
			}
			if wt := h.wsDir(id); exists(wt) {
				h.t.Errorf("worktree %s still exists", wt)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			h, id := takenOver(t)
			c.close(h)
			h.tick()
			if b := h.show(id); b.Status != "closed" {
				t.Fatalf("bead status %s after the PR was %s, want closed", b.Status, c.name)
			}
			c.check(h, id)
		})
	}
}

func TestE2ETimeout(t *testing.T) {
	h := newHarness(t, 1, true)
	h.d.Timeout = time.Nanosecond
	h.be.script = func(agent.Spec) script {
		return func(_ context.Context, _ agent.Spec, killed <-chan struct{}) agentrun.Result {
			<-killed
			return agentrun.Result{Killed: true}
		}
	}
	id := h.bead("Slow", "s.txt", "s\n")
	h.d.Tick(h.ctx) // starts
	time.Sleep(5 * time.Millisecond)
	h.until("timeout recorded", 10, func() bool {
		return count(h.records(id), func(r runrec.Doc) bool { return r.Mode == runrec.ModeTimeout }) > 0
	})
}

// A usage limit is not a failure: the bead is released, new runs pause until
// the reset, and the run is retried after it.
func TestE2EUsageLimitPausesAndResumes(t *testing.T) {
	h := newHarness(t, 1, true)
	limited := true
	h.be.script = func(agent.Spec) script {
		if limited {
			return func(context.Context, agent.Spec, <-chan struct{}) agentrun.Result {
				return agentrun.Result{Err: &agentrun.LimitError{Line: "Claude usage limit reached", Reset: time.Now().Add(time.Hour)}}
			}
		}
		return h.implement
	}
	id := h.bead("Limited", "l.txt", "l\n")
	h.until("interrupted", 5, func() bool {
		return count(h.records(id), func(r runrec.Doc) bool { return r.Mode == runrec.ModeInterrupted }) > 0
	})
	c, _ := h.d.Control.Load()
	if c.Limits["claude"].Until.IsZero() {
		t.Fatal("no limit pause")
	}
	starts := len(h.be.specs)
	h.tick()
	h.tick()
	if len(h.be.specs) != starts || h.show(id).Status != "open" {
		t.Fatalf("started during the limit, or bead not released")
	}
	// The limit resets.
	limited = false
	if _, err := h.d.Control.Update(func(c *config.Control) { c.Limits["claude"] = config.Limit{Until: time.Now().Add(-time.Second)} }); err != nil {
		t.Fatal(err)
	}
	h.until("moved to ci", 5, func() bool { return h.show(id).Stage() != beads.StageImplement })
	if n := count(h.records(id), failed); n != 0 {
		t.Errorf("limit counted as %d failures", n)
	}
	if h.be.specs[len(h.be.specs)-1].Model != "claude-sonnet-5-5" {
		t.Errorf("an interruption must not switch to the retry model")
	}
}

// A usage limit pauses only its provider: a bead pinned to another provider
// still starts, on that provider's backend, while the limited one waits.
func TestE2EUsageLimitPausesOnlyItsProvider(t *testing.T) {
	h := newHarness(t, 1, true)
	other := &fakeBackend{script: func(agent.Spec) script { return h.implement }}
	h.d.Backends["other"] = other
	h.be.script = func(agent.Spec) script {
		return func(context.Context, agent.Spec, <-chan struct{}) agentrun.Result {
			return agentrun.Result{Err: &agentrun.LimitError{Line: "Claude usage limit reached", Reset: time.Now().Add(time.Hour)}}
		}
	}
	limited := h.bead("On Claude", "c.txt", "c\n")
	h.until("interrupted", 5, func() bool {
		return count(h.records(limited), func(r runrec.Doc) bool { return r.Mode == runrec.ModeInterrupted }) > 0
	})
	c, _ := h.d.Control.Load()
	if c.Limits["claude"].Until.IsZero() || !c.Limits["other"].Until.IsZero() {
		t.Fatalf("limits %v, want claude only", c.Limits)
	}
	claudeStarts := len(h.be.specs)

	id := h.bead("On the other provider", "o.txt", "o\n", "model:other:model-x")
	h.until("moved to ci", 5, func() bool { return h.show(id).Stage() != beads.StageImplement })
	if len(other.specs) == 0 || other.specs[0].Model != "model-x" {
		t.Errorf("other provider's runs %+v, want one on model-x", other.specs)
	}
	if len(h.be.specs) != claudeStarts || h.show(limited).Status != "open" {
		t.Errorf("the limited provider started %d more runs; bead status %s", len(h.be.specs)-claudeStarts, h.show(limited).Status)
	}
}

// A usage limit on one quota of a provider pauses only the models that quota
// covers: the bead whose run hit it goes on, on the same provider's model
// in another quota.
func TestE2EUsageLimitPausesOnlyItsQuota(t *testing.T) {
	h := newHarness(t, 1, true)
	other := &fakeBackend{}
	other.script = func(s agent.Spec) script {
		if s.Model == "model-a" {
			return func(context.Context, agent.Spec, <-chan struct{}) agentrun.Result {
				return agentrun.Result{Err: &agentrun.LimitError{Quotas: []agentrun.Quota{{Name: "A", Models: []string{"model-a"}}}, Reset: time.Now().Add(time.Hour)}}
			}
		}
		return h.implement
	}
	h.d.Backends["other"] = other
	h.setImplement(config.ModelList{"other:model-a", "other:model-b"})
	id := h.bead("Quota", "q.txt", "q\n")
	h.until("moved to ci", 10, func() bool { return h.show(id).Stage() != beads.StageImplement })
	if got := h.starts(id, "implement-bead new"); len(got) != 2 || got[0] != "other:model-a" || got[1] != "other:model-b" {
		t.Errorf("implement runs on %v, want other:model-a, then other:model-b", got)
	}
	other.mu.Lock()
	var takeoverSpec agent.Spec
	for _, sp := range other.specs {
		if sp.Model == "model-b" && sp.JSONSchema != reviewSchema {
			takeoverSpec = sp
		}
	}
	other.mu.Unlock()
	if takeoverSpec.Dir == "" {
		t.Fatalf("no implement run recorded for model-b")
	}
	if in := h.job(takeoverSpec).Implement.In; in.StoppedModel != "other:model-a" || !strings.Contains(in.Brief(), "A run on other:model-a was stopped before it finished") {
		t.Errorf("takeover input StoppedModel=%q, want other:model-a noted in brief:\n%s", in.StoppedModel, in.Brief())
	}
	c, err := h.d.Control.Load()
	if err != nil {
		t.Fatal(err)
	}
	if l, ok := c.Limits["other:A"]; !ok || l.Model != "other:model-a" || len(c.Limits) != 1 {
		t.Errorf("limits %+v, want only other:A, hit by other:model-a", c.Limits)
	}
}

// twoProviders lists a second provider's model after claude's for implement,
// with its own fake backend.
func (h *harness) twoProviders() *fakeBackend {
	h.t.Helper()
	other := &fakeBackend{script: func(agent.Spec) script { return h.implement }}
	h.d.Backends["other"] = other
	h.setImplement(config.ModelList{"claude:claude-sonnet-5-5", "other:model-x"})
	return other
}

// starts are the models of the run.started events whose detail is skill and
// mode, oldest first.
func (h *harness) starts(id, detail string) []string {
	h.t.Helper()
	evs, err := events.Read(events.Path(h.repo))
	if err != nil {
		h.t.Fatal(err)
	}
	var out []string
	for _, e := range evs {
		if e.Event == events.RunStarted && (id == "" || e.Bead == id) && e.Detail == detail {
			out = append(out, e.Model)
		}
	}
	return out
}

// With a cap of 1, consecutive implement runs take turns on a stage's models.
func TestE2ESpreadsImplementAcrossModels(t *testing.T) {
	h := newHarness(t, 1, true)
	h.twoProviders()
	a := h.bead("First", "a.txt", "a\n")
	b := h.bead("Second", "b.txt", "b\n")
	h.until("both implemented", 30, func() bool { return len(h.starts("", "implement-bead new")) >= 2 })
	got := h.starts("", "implement-bead new")
	if got[0] == got[1] {
		t.Errorf("implement runs on %v, want two different models", got)
	}
	if ma, mb := h.starts(a, "implement-bead new"), h.starts(b, "implement-bead new"); len(ma) != 1 || len(mb) != 1 {
		t.Errorf("starts per bead: %v, %v", ma, mb)
	}
}

// Runs started in the same tick spread over the models too.
func TestE2ESpreadsWithinATick(t *testing.T) {
	h := newHarness(t, 2, true)
	h.twoProviders()
	h.bead("First", "a.txt", "a\n")
	h.bead("Second", "b.txt", "b\n")
	h.tick()
	if got := h.starts("", "implement-bead new"); len(got) != 2 || got[0] == got[1] {
		t.Errorf("implement runs in one tick on %v, want two different models", got)
	}
}

// A model that fails to launch still counts as started, so the next pick
// rotates past it instead of sending every run to it.
func TestE2EFailedLaunchRotates(t *testing.T) {
	h := newHarness(t, 1, true)
	h.setImplement(config.ModelList{"missing:model-x", "claude:claude-sonnet-5-5"})
	h.bead("First", "a.txt", "a\n")
	h.bead("Second", "b.txt", "b\n")
	// The bead whose launch failed retries on the same list, and the next
	// pick rotates to the second model.
	h.until("a run on the second model", 10, func() bool {
		return slices.Contains(h.starts("", "implement-bead new"), "claude:claude-sonnet-5-5")
	})
	got := h.starts("", "implement-bead new")
	missing := slices.DeleteFunc(slices.Clone(got), func(m string) bool { return m != "missing:model-x" })
	if got[0] != "missing:model-x" || len(missing) != 1 {
		t.Errorf("new implement runs on %v, want one attempt on missing:model-x, first", got)
	}
}

// A run whose models are all at their usage limit waits, and starts on the
// tick after the earliest reset, on the model that reset.
func TestE2EAllModelsPausedWaitsForEarliestReset(t *testing.T) {
	h := newHarness(t, 1, true)
	other := h.twoProviders()
	if _, err := h.d.Control.Update(func(c *config.Control) {
		c.Limits = map[string]config.Limit{"claude": {Until: time.Now().Add(2 * time.Hour)}, "other": {Until: time.Now().Add(time.Hour)}}
	}); err != nil {
		t.Fatal(err)
	}
	id := h.bead("Paused", "p.txt", "p\n")
	h.tick()
	h.tick()
	if len(h.be.specs) != 0 || len(other.specs) != 0 || h.show(id).Status != "open" {
		t.Fatalf("started while every model was paused: %d + %d runs", len(h.be.specs), len(other.specs))
	}
	if _, err := h.d.Control.Update(func(c *config.Control) { c.Limits["other"] = config.Limit{Until: time.Now().Add(-time.Second)} }); err != nil {
		t.Fatal(err)
	}
	h.tick()
	if got := h.starts(id, "implement-bead new"); len(got) != 1 || got[0] != "other:model-x" || len(h.be.specs) != 0 {
		t.Errorf("starts after the reset %v, claude runs %d; want one on other:model-x", got, len(h.be.specs))
	}
}

// A changes run whose author's provider hit its usage limit starts a fresh
// session on another model instead of waiting for the author.
func TestE2EChangesFailsOverFromPausedAuthor(t *testing.T) {
	h := newHarness(t, 1, true)
	other := h.twoProviders()
	h.verdict = func(in contract.ReviewInput, s agent.Spec) contract.Review {
		rev := approve(in)
		if in.Round == 1 && !s.Resume {
			rev.Verdict = "changes"
			rev.Changes = []contract.Change{{Kind: "tests", File: "f.txt", Problem: "untested", Fix: "test it"}}
			// The author's provider runs out while the review runs.
			if _, err := h.d.Control.Update(func(c *config.Control) {
				c.Limits = map[string]config.Limit{"claude": {Until: time.Now().Add(time.Hour)}}
			}); err != nil {
				t.Error(err)
			}
		}
		return rev
	}
	id := h.bead("Fail over", "f.txt", "f\n")
	h.until("changes started", 30, func() bool { return len(h.starts(id, "implement-bead changes")) > 0 })
	if got := h.starts(id, "implement-bead new"); len(got) != 1 || got[0] != "claude:claude-sonnet-5-5" {
		t.Fatalf("authored on %v, want claude:claude-sonnet-5-5", got)
	}
	if got := h.starts(id, "implement-bead changes"); got[0] != "other:model-x" {
		t.Errorf("changes run on %v, want other:model-x", got)
	}
	if len(other.specs) == 0 || other.specs[0].Resume {
		t.Errorf("other provider's runs %+v, want a fresh session", other.specs)
	}
}

func TestE2EChangesRetriesOnAnotherModel(t *testing.T) {
	h := newHarness(t, 1, true)
	other := h.twoProviders()
	h.verdict = func(in contract.ReviewInput, _ agent.Spec) contract.Review {
		rev := approve(in)
		if in.Round == 1 {
			rev.Verdict = contract.VerdictChanges
			rev.Changes = []contract.Change{{Kind: "tests", File: "f.txt", Problem: "untested", Fix: "test it"}}
		}
		return rev
	}
	h.be.script = func(s agent.Spec) script {
		if s.JSONSchema == reviewSchema {
			return h.review
		}
		if h.job(s).Implement.In.Mode == contract.ModeChanges {
			return func(context.Context, agent.Spec, <-chan struct{}) agentrun.Result {
				return agentrun.Result{Text: "provider unavailable"}
			}
		}
		return h.implement
	}
	id := h.bead("Retry changes", "f.txt", "f\n")
	h.until("merged", 30, h.closed(id))
	want := []string{"claude:claude-sonnet-5-5", "other:model-x"}
	if got := h.starts(id, "implement-bead changes"); !slices.Equal(got, want) {
		t.Errorf("changes ran on %v, want %v", got, want)
	}
	if len(other.specs) != 1 || other.specs[0].Resume || other.specs[0].SessionID != "" {
		t.Errorf("expected a fresh session on the second provider, got %+v", other.specs)
	}
}

// A claim left by a dispatcher that died is reaped and the bead runs again.
func TestE2ERecoverAfterRestart(t *testing.T) {
	h := newHarness(t, 1, false)
	id := h.bead("Orphan", "o.txt", "o\n")
	if err := h.bd.Claim(h.ctx, id, "factory-20261201T000000Z-dead00"); err != nil {
		t.Fatal(err)
	}
	h.until("reached ci", 5, func() bool { return h.show(id).Stage() != beads.StageImplement })
	if n := count(h.records(id), func(r runrec.Doc) bool {
		return r.Run == "factory-20261201T000000Z-dead00" && r.Mode == runrec.ModeInterrupted
	}); n != 1 {
		t.Fatalf("want one interrupted record for the dead run, got %d", n)
	}
	if out := h.out.String(); strings.Contains(out, "saved job") {
		t.Errorf("missing job produced a diagnostic:\n%s", out)
	}
	// A run started by hand is left alone.
	other := h.bead("Manual", "m.txt", "m\n")
	if err := h.bd.Claim(h.ctx, other, "manual-20261201T000000Z"); err != nil {
		t.Fatal(err)
	}
	h.tick()
	if b := h.show(other); b.Assignee != "manual-20261201T000000Z" {
		t.Fatalf("manual claim touched: %+v", b)
	}
}

func TestE2ERecoverInvalidSavedJob(t *testing.T) {
	h := newHarness(t, 1, false)
	id := h.bead("Interrupted", "i.txt", "i\n")
	const run = "factory-20261201T000000Z-dead00"
	if err := h.bd.Claim(h.ctx, id, run); err != nil {
		t.Fatal(err)
	}
	writeFile(t, jobPath(h.r, run), `{`)
	h.tick()
	if n := count(h.records(id), func(r runrec.Doc) bool {
		return r.Run == run && r.Mode == runrec.ModeInterrupted
	}); n != 1 {
		t.Fatalf("want one interrupted record for the dead run, got %d", n)
	}
	out := h.out.String()
	want := h.r.Name + " " + id + ": cannot load saved job for run " + run + ": decode job.json: unexpected end of JSON input"
	if strings.Count(out, "saved job") != 1 || !strings.Contains(out, want) {
		t.Errorf("want one diagnostic containing %q, got:\n%s", want, out)
	}
}

func TestE2ERecoveryAppliesLimitBeforeScheduling(t *testing.T) {
	h := newHarness(t, 1, false)
	h.twoProviders()
	id := h.bead("Limited before restart", "limit.txt", "ok\n")
	const run = "factory-20261201T000000Z-dead00"
	if err := h.bd.Claim(h.ctx, id, run); err != nil {
		t.Fatal(err)
	}
	writeFile(t, jobPath(h.r, run), `{"model":"claude:claude-sonnet-5-5","implement":{}}`)
	writeFile(t, logPath(h.r, run), `{"type":"result","is_error":true,"api_error_type":"rate_limit_error","result":"limited"}`)
	h.tick()
	if got := h.starts(id, "implement-bead new"); !slices.Equal(got, []string{"other:model-x"}) {
		t.Fatalf("first tick after recovery started %v, want the available provider", got)
	}
}

// A run left by a restart is read back through the backend of the provider
// its job was saved with; no backend guesses at a job with no pinned model.
func TestE2ERecoverReadsTheRunsProvider(t *testing.T) {
	for _, c := range []struct{ name, job, provider string }{
		{"pinned", `{"skill":"implement-bead","model":"other:model-x","implement":{}}`, "other"},
		{"no pinned model", `{"skill":"implement-bead","implement":{}}`, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t, 1, false)
			other := &fakeBackend{script: func(agent.Spec) script { return h.implement }}
			h.d.Backends["other"] = other
			id := h.bead("Left", "l.txt", "l\n")
			const run = "factory-20261201T000000Z-left00"
			if err := h.bd.Claim(h.ctx, id, run); err != nil {
				t.Fatal(err)
			}
			writeFile(t, jobPath(h.r, run), c.job)
			h.tick()
			want := map[string]*fakeBackend{"claude": h.be, "other": other}
			for p, be := range want {
				be.mu.Lock()
				got := slices.Contains(be.parsed, logPath(h.r, run))
				be.mu.Unlock()
				if got != (p == c.provider) {
					t.Errorf("%s backend read the log: %v, want %v", p, got, p == c.provider)
				}
			}
		})
	}
}

// hardKill does to the bead's live run what kill -9 on the dispatcher does:
// the dispatcher forgets it, and its agent lives on as the process in its pid
// file (a sleep standing in for the agent), with log as what it wrote so far.
// It returns the forgotten run.
func (h *harness) hardKill(id, log string) *liveRun {
	h.t.Helper()
	bin, err := exec.LookPath("sleep")
	if err != nil {
		h.t.Skip("no sleep binary")
	}
	var lr *liveRun
	h.d.mu.Lock()
	for k, r := range h.d.runs {
		if r.bead.ID == id {
			lr = r
			delete(h.d.runs, k)
		}
	}
	h.d.mu.Unlock()
	if lr == nil {
		h.t.Fatalf("%s has no live run", id)
	}
	lr.run.Kill() // the fake agent; the leftover below plays the real one
	cmd := exec.Command(bin, "60")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // CleanupStale signals the group
	if err := cmd.Start(); err != nil {
		h.t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	h.t.Cleanup(func() { _ = cmd.Process.Kill(); <-done })
	writeFile(h.t, pidPath(h.r, lr.id), fmt.Sprintf("%d\nsleep\n", cmd.Process.Pid))
	writeFile(h.t, logPath(h.r, lr.id), log)
	return lr
}

// blockFirst returns a script that blocks until killed for the first run
// match picks, and plays the skill for every other.
func (h *harness) blockFirst(match func(agent.Spec) bool) func(agent.Spec) script {
	var blocked atomic.Bool
	return func(s agent.Spec) script {
		if match(s) && blocked.CompareAndSwap(false, true) {
			return func(_ context.Context, _ agent.Spec, killed <-chan struct{}) agentrun.Result {
				<-killed
				return agentrun.Result{Killed: true}
			}
		}
		if s.JSONSchema == reviewSchema {
			return h.review
		}
		return h.implement
	}
}

// An implement run whose dispatcher was killed -9 is recorded interrupted
// with its model and session, and the next run resumes that session on that
// model in its worktree, though a fresh pick would take the other model.
func TestE2ERecoverResumesAHardKilledRun(t *testing.T) {
	h := newHarness(t, 1, false)
	other := h.twoProviders()
	h.be.script = h.blockFirst(func(s agent.Spec) bool { return s.JSONSchema != reviewSchema })
	other.script = h.be.script
	id := h.bead("Killed", "k.txt", "k\n")
	h.d.Tick(h.ctx)
	if b := h.show(id); b.Status != "in_progress" {
		t.Fatalf("the run did not start: %+v", b)
	}
	lr := h.hardKill(id, `{"type":"system","subtype":"init","model":"m","session_id":"s-left"}
{"type":"assistant","message":{"id":"m1","usage":{"input_tokens":10,"output_tokens":5}},"session_id":"s-left"}
`)
	model, dir := lr.start.Model, lr.job.workdir()
	h.until("the next run started", 10, func() bool { return len(h.starts(id, "implement-bead new")) >= 2 })
	var rec *runrec.Doc
	for _, r := range h.records(id) {
		if r.Run == lr.id {
			rec = &r
		}
	}
	if rec == nil || rec.Mode != runrec.ModeInterrupted || rec.Model != model || rec.Session != "s-left" {
		t.Fatalf("record of the killed run %+v, want interrupted on %s in session s-left", rec, model)
	}
	if got := h.starts(id, "implement-bead new"); got[1] != model {
		t.Errorf("next run on %s, want %s", got[1], model)
	}
	be := map[string]*fakeBackend{"claude": h.be, "other": other}[strings.SplitN(model, ":", 2)[0]]
	be.mu.Lock()
	next := be.specs[len(be.specs)-1]
	be.mu.Unlock()
	if !next.Resume || next.SessionID != "s-left" || next.Dir != dir {
		t.Errorf("next run %+v, want s-left resumed in %s", next, dir)
	}
}

// A review whose dispatcher was killed -9 has its worktree removed when the
// next dispatcher reaps it.
func TestE2ERecoverRemovesAHardKilledReview(t *testing.T) {
	h := newHarness(t, 1, false)
	h.be.script = h.blockFirst(func(s agent.Spec) bool { return s.JSONSchema == reviewSchema })
	id := h.bead("Killed review", "r.txt", "r\n")
	h.until("the review started", 20, func() bool {
		h.be.mu.Lock()
		defer h.be.mu.Unlock()
		return slices.ContainsFunc(h.be.specs, func(s agent.Spec) bool { return s.JSONSchema == reviewSchema })
	})
	lr := h.hardKill(id, `{"type":"system","subtype":"init","model":"m","session_id":"s-review"}
`)
	wt := lr.job.workdir()
	if _, err := os.Stat(wt); err != nil {
		t.Fatalf("the review's worktree: %v", err)
	}
	// recover alone, so no new review checks the worktree out again.
	h.d.recover(h.ctx, h.r, []beads.Bead{*h.show(id)})
	if _, err := os.Stat(wt); !os.IsNotExist(err) {
		t.Errorf("the killed review's worktree %s is still there: %v", wt, err)
	}
	if b := h.show(id); b.Status != "open" || b.Assignee != "" {
		t.Errorf("the bead was not put back: %+v", b)
	}
}

// A run that ended before the dispatcher stops has its result applied, not
// thrown away as interrupted.
func TestE2EShutdownAppliesAnEndedRun(t *testing.T) {
	h := newHarness(t, 1, false)
	id := h.bead("Ended", "e.txt", "e\n")
	h.tick() // starts the run and lets it end, unreaped
	h.d.Shutdown()
	if b := h.show(id); b.Stage() == beads.StageImplement || b.Status != "open" {
		t.Fatalf("the ended run's result was not applied: %+v", b)
	}
	if n := count(h.records(id), func(r runrec.Doc) bool { return r.Mode == runrec.ModeInterrupted }); n != 0 {
		t.Fatalf("an ended run was recorded as interrupted %d times", n)
	}
}

// A run still working when the dispatcher stops is stopped and its bead put
// back, not counted as a failure.
func TestE2EShutdownStopsAWorkingRun(t *testing.T) {
	h := newHarness(t, 1, false)
	h.be.script = func(agent.Spec) script {
		return func(_ context.Context, _ agent.Spec, killed <-chan struct{}) agentrun.Result {
			<-killed
			return agentrun.Result{Killed: true}
		}
	}
	id := h.bead("Working", "w.txt", "w\n")
	h.d.Tick(h.ctx)
	h.d.Shutdown()
	b := h.show(id)
	if b.Stage() != beads.StageImplement || b.Status != "open" || b.Assignee != "" {
		t.Fatalf("the bead was not put back: %+v", b)
	}
	recs := h.records(id)
	if n := count(recs, func(r runrec.Doc) bool { return r.Mode == runrec.ModeInterrupted }); n != 1 {
		t.Fatalf("want one interrupted record, got %d", n)
	}
	if n := count(recs, failed); n != 0 {
		t.Fatalf("a stop counted as %d failures", n)
	}
}

// When a run's process ends, Run applies its result at once, not at the
// next interval.
func TestE2EExitWakesTheLoop(t *testing.T) {
	h := newHarness(t, 1, false)
	h.d.Interval = time.Hour
	id := h.bead("Prompt", "p.txt", "p\n")
	ctx, cancel := context.WithCancel(h.ctx)
	stopped := make(chan error, 1)
	go func() { stopped <- h.d.Run(ctx) }()
	deadline := time.Now().Add(20 * time.Second)
	for h.show(id).Stage() == beads.StageImplement && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	cancel()
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	if b := h.show(id); b.Stage() == beads.StageImplement {
		t.Fatalf("the run's result waited for the interval: %+v\n--- dispatcher output\n%s", b, h.out.String())
	}
}

// With auto-merge off, a merge verdict waits for the lead; a new push after the
// verdict sends the bead back to review; a hand merge closes it.
func TestE2EAutoMergeOffNewPushAndHandMerge(t *testing.T) {
	h := newHarness(t, 1, false)
	id := h.bead("Hand", "h.txt", "h\n")
	h.until("ready to merge", 20, func() bool { return h.r.Log.Seen(id, events.ReadyToMerge, h.headOf(id)) })
	h.tick()
	if strings.Count(h.n.texts(), "Ready to merge") != 1 {
		t.Fatalf("ready notice not sent exactly once: %s", h.n.texts())
	}
	want := "Needs you\n  merge #1 " + id + ` "Hand"  ` + h.gh.url(1)
	if st := Status(h.ctx, h.global, h.d.Control, h.d.Repos, h.d.Now()); !strings.Contains(st, want) {
		t.Fatalf("status does not open with the PR to merge:\n%s", st)
	}
	// Someone pushes new code after the review.
	wt := filepath.Join(t.TempDir(), "hand")
	run(t, "", "git", "clone", "-q", "-b", "bead/"+id, h.gh.remote, wt)
	run(t, wt, "git", "config", "user.name", "Hand")
	run(t, wt, "git", "config", "user.email", "hand@example.com")
	writeFile(t, filepath.Join(wt, "h.txt"), "changed\n")
	run(t, wt, "git", "commit", "-qam", "more")
	run(t, wt, "git", "push", "-q", "origin", "HEAD:refs/heads/bead/"+id)
	h.until("back to review and approved again", 10, func() bool {
		return count(h.records(id), func(r runrec.Doc) bool { return r.Skill == runrec.SkillReview }) == 2 &&
			h.show(id).Stage() == beads.StageMerge
	})
	h.gh.mergeByHand(t, 1)
	h.until("closed after hand merge", 5, h.closed(id))
	if st := Status(h.ctx, h.global, h.d.Control, h.d.Repos, h.d.Now()); !strings.Contains(st, "Nothing needs you") {
		t.Fatalf("status lists something after the merge:\n%s", st)
	}
}

// With auto-merge off, status names each PR whose merge readiness it could not
// check, with the error, and lists none to merge past it.
func TestE2EStatusUncheckedMerge(t *testing.T) {
	h := newHarness(t, 2, false)
	a := h.bead("Add a", "a.txt", "a\n")
	b := h.bead("Add b", "b.txt", "b\n")
	ready := func(id string) bool { return h.r.Log.Seen(id, events.ReadyToMerge, h.headOf(id)) }
	h.until("both in the merge line, one at its head", 40, func() bool {
		return h.show(a).Stage() == beads.StageMerge && h.show(b).Stage() == beads.StageMerge && (ready(a) || ready(b))
	})
	head, second := a, b
	if ready(b) {
		head, second = b, a
	}
	url := func(id string) string {
		s, _, err := pipeline.LoadState(h.show(id))
		if err != nil || s.PR == "" {
			t.Fatalf("no PR recorded on %s: %v", id, err)
		}
		return s.PR
	}
	headPR, secondPR := url(head), url(second)
	unchecked := func(id, pr, cause string) string {
		return fmt.Sprintf("  not checked %s %q: could not check whether it is ready to merge: %s  %s\n", id, h.show(id).Title, cause, pr)
	}
	broken := func(pr string) string { return "read " + pr + ": broken" }
	const mainErr = "HTTP 502: bad gateway"
	const mainCause = "checks on main: " + mainErr
	merge := fmt.Sprintf("  merge #%s %s %q  %s\n", headPR[strings.LastIndex(headPR, "/")+1:], head, h.show(head).Title, headPR)

	cases := []struct {
		name      string
		autoMerge bool
		prErr     string
		mainErr   string
		want      []string // the lines of Needs you, in any order; none: nothing needs the lead
	}{
		{name: "all read", want: []string{merge}},
		{name: "head of the line unread", prErr: headPR, want: []string{unchecked(head, headPR, broken(headPR))}},
		{name: "second in line unread holds the head", prErr: secondPR, want: []string{unchecked(second, secondPR, broken(secondPR))}},
		{name: "main unread", mainErr: mainErr,
			want: []string{unchecked(head, headPR, mainCause), unchecked(second, secondPR, mainCause)}},
		{name: "a PR and main unread", prErr: headPR, mainErr: mainErr,
			want: []string{unchecked(head, headPR, broken(headPR)), unchecked(second, secondPR, mainCause)}},
		{name: "auto-merge", autoMerge: true, prErr: headPR, mainErr: mainErr},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h.gh.mu.Lock()
			h.gh.prErr, h.gh.mainErr = c.prErr, c.mainErr
			h.gh.mu.Unlock()
			g := *h.global
			g.AutoMerge = c.autoMerge
			st := Status(h.ctx, &g, h.d.Control, h.d.Repos, h.d.Now())
			_, rest, _ := strings.Cut(st, "\n\n")
			section, _, ok := strings.Cut(rest, "\n"+h.r.Name+"\n")
			if !ok {
				t.Fatalf("no %s section in status:\n%s", h.r.Name, st)
			}
			if len(c.want) == 0 {
				if section != "Nothing needs you\n" {
					t.Errorf("status lists something:\n%s", st)
				}
				return
			}
			got := strings.SplitAfter(strings.TrimPrefix(section, "Needs you\n"), "\n")
			got = got[:len(got)-1] // empty, after the last newline
			slices.Sort(got)
			slices.Sort(c.want)
			if !slices.Equal(got, c.want) {
				t.Errorf("Needs you lists %q, want %q in:\n%s", got, c.want, st)
			}
		})
	}
}

// A stage:merge bead with no PR has nothing to merge, so status lists it only
// when looking for its PR failed.
func TestE2EStatusMergeWithoutPR(t *testing.T) {
	h := newHarness(t, 1, false)
	id := h.bead("No PR", "n.txt", "n\n")
	if err := h.bd.Update(h.ctx, id, "eric", beads.Update{Remove: []string{beads.StageImplement}, Add: []string{beads.StageMerge}}); err != nil {
		t.Fatal(err)
	}
	if st := Status(h.ctx, h.global, h.d.Control, h.d.Repos, h.d.Now()); !strings.Contains(st, "Nothing needs you") {
		t.Errorf("status lists a bead with no PR:\n%s", st)
	}
	h.gh.mu.Lock()
	h.gh.findErr = "HTTP 502: bad gateway"
	h.gh.mu.Unlock()
	want := "Needs you\n  not checked " + id + ` "No PR": could not check whether it is ready to merge: `
	st := Status(h.ctx, h.global, h.d.Control, h.d.Repos, h.d.Now())
	if !strings.Contains(st, want) || !strings.Contains(st, "HTTP 502: bad gateway\n") {
		t.Errorf("status does not show the failed PR lookup:\n%s", st)
	}
}

// GitHub refuses the configured method: the rules are read again and the
// merge retried with what they allow.
func TestE2EMergeMethodRefusedRereadsRules(t *testing.T) {
	h := newHarness(t, 1, true)
	h.r.SetFacts(Facts{Branch: "main", Rules: github.Rules{MergeMethods: []string{"squash"}}})
	h.gh.rules.MergeMethods = []string{"merge"}
	id := h.bead("Method", "m.txt", "m\n")
	h.until("merged", 20, h.closed(id))
}

// GitHub accepts the merge but queues the PR, which stays open: the bead,
// its branch and its PR are left alone until the PR merges, and a later
// tick closes the bead out.
func TestE2EQueuedMergeWaitsForMerged(t *testing.T) {
	h := newHarness(t, 1, true)
	h.gh.queued = true
	id := h.bead("Queued", "q.txt", "q\n")
	queues := func() int {
		h.gh.mu.Lock()
		defer h.gh.mu.Unlock()
		return h.gh.queues
	}
	h.until("merge accepted", 20, func() bool { return queues() > 0 })
	h.tick()
	h.tick()
	if n := queues(); n != 1 {
		t.Errorf("GitHub asked to merge %d times while the PR was queued, want 1", n)
	}

	if b := h.show(id); b.Status == "closed" {
		t.Fatalf("bead closed while its PR is queued: %+v", b)
	}
	pr, err := h.gh.PR(h.ctx, "1")
	if err != nil {
		t.Fatalf("PR unreadable while queued (head branch deleted?): %v", err)
	}
	if pr.State != "OPEN" {
		t.Fatalf("PR state %s while queued, want OPEN", pr.State)
	}
	run(t, h.gh.remote, "git", "rev-parse", "--verify", "refs/heads/"+pr.HeadRefName)
	evs, _ := events.Read(events.Path(h.repo))
	for _, e := range evs {
		if e.Bead == id && e.Event == events.PRMerged {
			t.Fatalf("pr.merged logged while queued: %+v", e)
		}
	}

	// The queue merges the PR; the next tick closes the bead out.
	h.gh.mu.Lock()
	h.gh.queued = false
	h.gh.mu.Unlock()
	h.gh.mergeByHand(t, 1)
	h.until("closed after the queue merged", 5, h.closed(id))
}

// mergeTries counts the merges recorded on bead id that left its PR open.
func (h *harness) mergeTries(id string) int {
	return count(h.records(id), func(d runrec.Doc) bool { return d.Mode == runrec.ModeMergeTry })
}

// GitHub accepts the merge but leaves the PR open past the deadline, as a
// merge queue that drops the PR does: the merge is asked again once, then,
// when that one too stays open past the deadline, the lead is asked.
func TestE2EAcceptedMergeLeftOpenIsAskedAgainThenEscalated(t *testing.T) {
	for _, c := range []struct {
		name  string
		queue bool // the branch has GitHub's merge queue: the PR is enqueued
		event string
	}{
		{"merge", false, events.MergePending},
		{"merge queue", true, events.MergeQueued},
	} {
		t.Run(c.name, func(t *testing.T) { acceptedMergeLeftOpen(t, c.queue, c.event) })
	}
}

func acceptedMergeLeftOpen(t *testing.T, queue bool, event string) {
	h := newHarness(t, 1, true)
	h.gh.queued = true
	if queue {
		h.gh.rules.MergeQueue = true
		h.d.loadRules(h.ctx, h.r)
	}
	id := h.bead("Dropped from the queue", "dq.txt", "dq\n")
	queues := func() int {
		h.gh.mu.Lock()
		defer h.gh.mu.Unlock()
		return h.gh.queues
	}
	h.until("merge accepted", 20, func() bool { return queues() > 0 })
	h.tick()
	if n := queues(); n != 1 {
		t.Fatalf("merge asked %d times inside the deadline, want 1", n)
	}

	start := time.Now()
	h.d.SetNow(func() time.Time { return start.Add(pipeline.MergeDeadline + time.Minute) })
	h.tick()
	if n := queues(); n != 2 {
		t.Fatalf("merge asked %d times past the deadline, want 2", n)
	}
	if b := h.show(id); b.Has(beads.NeedsHuman) {
		t.Fatalf("escalated with the second merge still inside its deadline: %+v", b)
	}

	h.d.SetNow(func() time.Time { return start.Add(2*pipeline.MergeDeadline + 2*time.Minute) })
	h.until("escalated", 3, func() bool { return h.show(id).Has(beads.NeedsHuman) })
	if n := queues(); n != 2 {
		t.Errorf("merge asked %d times before escalating, want 2", n)
	}
	if n := h.mergeTries(id); n != 2 {
		t.Errorf("%d merge records, want 2", n)
	}
	s, _, _ := pipeline.LoadState(h.show(id))
	if s.Question == nil || !strings.Contains(s.Question.Ask, "still open") {
		t.Errorf("question %+v does not say the PR stayed open", s.Question)
	}
	h.stateIsRecords(id)
	evs, _ := events.Read(events.Path(h.repo))
	if n := count(evs, func(e events.Event) bool { return e.Bead == id && e.Event == event }); n != 2 {
		t.Errorf("%d %s events, want 2", n, event)
	}
}

// The head of the merge line waits on a required check that never reports,
// with nothing running. The base moving past it updates the branch at once,
// whatever the deadline; with nothing left to update, an empty commit restarts
// CI once past the deadline, and the lead is asked only if that did not help
// either, naming the check. The lead's answer starts it over.
func TestE2EStalledChecksAtTheHeadOfTheMergeLine(t *testing.T) {
	h := newHarness(t, 1, true)
	h.gh.rules.Strict = false // the update does not wait on the repo's rules
	h.d.loadRules(h.ctx, h.r)
	h.gh.mergeErr = "error connecting to api.github.com" // holds it at merge, recording nothing
	id := h.bead("Stalled", "st.txt", "st\n")
	h.until("at merge", 20, func() bool { return h.show(id).Stage() == beads.StageMerge })
	h.gh.mu.Lock()
	h.gh.rules.RequiredChecks = []string{"test", "e2e"} // e2e never reports
	h.gh.mergeErr = ""
	h.gh.mu.Unlock()
	h.d.loadRules(h.ctx, h.r)
	h.tick()
	if b := h.show(id); b.Stage() != beads.StageMerge || b.Has(beads.NeedsHuman) {
		t.Fatalf("acted inside the deadline: %s %v", b.Status, b.Labels)
	}
	first := h.headOf(id)
	writeFile(t, filepath.Join(h.repo, "m.txt"), "m\n")
	run(t, h.repo, "git", "add", "m.txt")
	run(t, h.repo, "git", "commit", "-qm", "main moves")
	run(t, h.repo, "git", "push", "-q", "origin", "main")

	h.tick()
	updated := h.headOf(id)
	if updated == first {
		t.Fatalf("the branch the base moved past was not updated:\n%s", h.out.String())
	}
	h.tick()
	if b := h.show(id); b.Has(beads.NeedsHuman) {
		t.Fatalf("asked the lead inside the update's deadline: %v", b.Labels)
	}

	start := time.Now()
	h.d.SetNow(func() time.Time { return start.Add(pipeline.NoChecksAfter + time.Minute) })
	h.until("restarted with empty commit", 3, func() bool { return h.headOf(id) != updated })
	restarted := h.headOf(id)
	if b := h.show(id); b.Has(beads.NeedsHuman) {
		t.Fatalf("asked the lead instead of restarting CI: %v", b.Labels)
	}
	h.tick()
	if b := h.show(id); b.Has(beads.NeedsHuman) {
		t.Fatalf("asked the lead inside the restart's deadline: %v", b.Labels)
	}

	h.d.SetNow(func() time.Time { return start.Add(2 * (pipeline.NoChecksAfter + time.Minute)) })
	h.until("asked", 3, func() bool { return h.show(id).Has(beads.NeedsHuman) })
	if h.headOf(id) != restarted {
		t.Errorf("the head moved a second time before the lead was asked")
	}
	s, _, _ := pipeline.LoadState(h.show(id))
	if s.Question == nil || !strings.Contains(s.Question.Ask, "never reported: e2e") {
		t.Fatalf("question %+v does not name the missing check", s.Question)
	}
	if !strings.Contains(h.n.texts(), "once you have started CI") {
		t.Errorf("the lead was not asked:\n%s", h.n.texts())
	}
	h.stateIsRecords(id)

	if _, err := Answer(h.ctx, h.r, id, "OK"); err != nil {
		t.Fatal(err)
	}
	h.d.SetNow(time.Now)
	h.tick()
	if b := h.show(id); b.Has(beads.NeedsHuman) || b.Status != "open" {
		t.Fatalf("asked again inside the deadline the answer started: %s %v", b.Status, b.Labels)
	}
	afterAnswer := time.Now()
	h.d.SetNow(func() time.Time { return afterAnswer.Add(pipeline.NoChecksAfter + time.Minute) })
	h.until("restarted again", 3, func() bool { return h.headOf(id) != restarted })
	if b := h.show(id); b.Has(beads.NeedsHuman) {
		t.Fatalf("asked again instead of restarting CI after the answer: %v", b.Labels)
	}
	h.d.SetNow(func() time.Time { return afterAnswer.Add(2 * (pipeline.NoChecksAfter + time.Minute)) })
	h.until("asked again", 3, func() bool { return h.show(id).Has(beads.NeedsHuman) })
	evs, _ := events.Read(events.Path(h.repo))
	if n := count(evs, func(e events.Event) bool { return e.Bead == id && e.Event == events.CIRestart }); n != 2 {
		t.Errorf("%d CI restarts, want 2 (one before the answer, one after)", n)
	}
	if n := count(h.records(id), func(r runrec.Doc) bool { return r.Mode == runrec.ModeStalled }); n != 4 {
		t.Errorf("%d stalled records, want 4 (two restarts and two questions)", n)
	}
}

// GitHub refuses the merge twice at one head and the lead is asked; after
// the lead's OK, one more refusal at the same head is retried, not sent
// back to the lead at once.
func TestE2ERefusalAfterTheLeadsAnswerIsRetried(t *testing.T) {
	h := newHarness(t, 1, true)
	h.gh.refused = map[string]bool{"merge": true}
	id := h.bead("Refused", "rf.txt", "rf\n")
	h.until("escalated", 30, func() bool { return h.show(id).Has(beads.NeedsHuman) })
	if n := h.mergeTries(id); n != 2 {
		t.Fatalf("%d refusals before escalating, want 2", n)
	}
	if _, err := Answer(h.ctx, h.r, id, "OK"); err != nil {
		t.Fatal(err)
	}
	h.until("refused once more", 5, func() bool { return h.mergeTries(id) == 3 })
	if b := h.show(id); b.Has(beads.NeedsHuman) || b.Status != "open" {
		t.Fatalf("escalated at the first refusal after the answer: %s %v", b.Status, b.Labels)
	}

	h.gh.mu.Lock()
	h.gh.refused = nil
	h.gh.mu.Unlock()
	h.until("merged", 5, h.closed(id))
}

// A merge that fails because GitHub cannot be reached is no refusal: it
// records nothing, never reaches the lead, and merges once GitHub answers.
func TestE2ENetworkErrorIsNoRefusal(t *testing.T) {
	h := newHarness(t, 1, true)
	h.gh.mergeErr = "error connecting to api.github.com\ncheck your internet connection or https://githubstatus.com"
	id := h.bead("Offline", "off.txt", "off\n")
	h.until("at merge", 20, func() bool { return h.show(id).Stage() == beads.StageMerge })
	for range 3 {
		h.tick()
	}
	if b := h.show(id); b.Has(beads.NeedsHuman) || b.Status != "open" {
		t.Fatalf("network errors escalated: %s %v", b.Status, b.Labels)
	}
	if n := h.mergeTries(id); n != 0 {
		t.Fatalf("%d merge records for network errors, want 0", n)
	}
	h.gh.mu.Lock()
	h.gh.mergeErr = ""
	h.gh.mu.Unlock()
	h.until("merged", 5, h.closed(id))
}

// breakFetch points origin at a remote that does not exist, as when the
// network is down, and returns the call that points it back.
func (h *harness) breakFetch() (restore func()) {
	h.t.Helper()
	run(h.t, h.repo, "git", "remote", "set-url", "origin", filepath.Join(h.t.TempDir(), "gone.git"))
	return func() { run(h.t, h.repo, "git", "remote", "set-url", "origin", h.gh.remote) }
}

// While the tick's fetch fails, the failure is logged with Git's diagnostic,
// no run starts, and nothing counts as a failure; once it works again, the
// bead starts.
func TestE2EFailedFetchStartsNothing(t *testing.T) {
	h := newHarness(t, 1, true)
	id := h.bead("Offline", "off.txt", "off\n")
	restore := h.breakFetch()
	h.startsNone(3)
	var loggedFetchErr bool
	for line := range strings.SplitSeq(h.out.String(), "\n") {
		if strings.Contains(line, " "+h.r.Name+": ") &&
			strings.Contains(line, "PR checks and new runs wait for the next tick") &&
			strings.Contains(line, "gone.git") &&
			strings.Contains(line, "does not appear to be a git repository") {
			loggedFetchErr = true
			break
		}
	}
	if !loggedFetchErr {
		t.Fatalf("failed fetch was not logged with repo name, notice, and git diagnostic:\n%s", h.out.String())
	}
	if got := h.starts(id, "implement-bead new"); len(got) != 0 {
		t.Fatalf("runs started while fetch failed: %v", got)
	}
	b := h.show(id)
	if s, _, err := pipeline.LoadState(b); b.Status != "open" || b.Has(beads.NeedsHuman) || err != nil || s.Failures != 0 {
		t.Fatalf("bead after failed fetches: %s %v, state %+v %v", b.Status, b.Labels, s, err)
	}
	restore()
	h.until("implemented", 5, func() bool { return h.show(id).Stage() != beads.StageImplement })
}

// A launch whose fetch fails frees the claim and records nothing: the
// failures and the stopped session to resume stay as they were.
func TestE2EFailedLaunchFetchIsNoFailure(t *testing.T) {
	h := newHarness(t, 1, true)
	id := h.bead("Offline", "off.txt", "off\n")
	want := pipeline.State{V: pipeline.StateVersion, Failures: 1, Stopped: &pipeline.Stopped{Model: "claude:claude-sonnet-5-5", Session: "s-1"}}
	if err := h.bd.Update(h.ctx, id, "eric", beads.Update{State: want}); err != nil {
		t.Fatal(err)
	}
	restore := h.breakFetch()
	start := pipeline.Start{Skill: runrec.SkillImplement, Mode: "new", Model: "claude:claude-sonnet-5-5", Session: "s-1"}
	for range 3 {
		b := h.show(id)
		s, _, err := pipeline.LoadState(b)
		if err != nil {
			t.Fatal(err)
		}
		h.d.startRun(h.ctx, h.r, b, start, s)
	}
	if n := len(h.d.liveRuns()); n != 0 {
		t.Fatalf("%d live runs, want none", n)
	}
	b := h.show(id)
	if b.Status != "open" || b.Assignee != "" || b.Has(beads.NeedsHuman) {
		t.Fatalf("bead after failed launches: %s %q %v", b.Status, b.Assignee, b.Labels)
	}
	if recs := h.records(id); len(recs) != 0 {
		t.Errorf("records for launches that never started: %+v", recs)
	}
	got, _, err := pipeline.LoadState(b)
	if err != nil || got.Failures != 1 || got.Stopped == nil || *got.Stopped != *want.Stopped {
		t.Errorf("state %+v %v, want failures and stopped session kept: %+v", got, err, want)
	}
	restore()
	h.until("implemented", 5, func() bool { return h.show(id).Stage() != beads.StageImplement })
}

func (h *harness) headOf(id string) string {
	h.t.Helper()
	s, _, _ := pipeline.LoadState(h.show(id))
	u := s.PR
	if u == "" {
		return "-"
	}
	pr, err := h.gh.PR(h.ctx, u)
	if err != nil {
		return "-"
	}
	return pr.HeadRefOid
}

// A stage:merge bead whose PR cannot be read may be the head of the merge
// line: for that tick no other PR is merged or updated past it. Once it is
// read again, both merge.
func TestE2EUnobservedBeadHoldsTheMergeLine(t *testing.T) {
	h := newHarness(t, 2, false)
	a := h.bead("Add a", "a.txt", "a\n")
	b := h.bead("Add b", "b.txt", "b\n")
	// Auto-merge off: only the head of the line is ready to merge.
	ready := func(id string) bool { return h.r.Log.Seen(id, events.ReadyToMerge, h.headOf(id)) }
	h.until("both in the merge line, one at its head", 40, func() bool {
		return h.show(a).Stage() == beads.StageMerge && h.show(b).Stage() == beads.StageMerge && (ready(a) || ready(b))
	})
	head := a
	if ready(b) {
		head = b
	}
	s, _, _ := pipeline.LoadState(h.show(head))
	h.global.AutoMerge = true
	h.gh.mu.Lock()
	h.gh.prErr = s.PR
	h.gh.mu.Unlock()
	h.tick()
	h.gh.mu.Lock()
	for _, p := range h.gh.prs {
		if p.state != "OPEN" {
			t.Errorf("PR #%d is %s while %s could not be observed", p.number, p.state, head)
		}
	}
	if h.gh.updates != 0 {
		t.Errorf("%d branch updates while %s could not be observed", h.gh.updates, head)
	}
	h.gh.prErr = ""
	h.gh.mu.Unlock()
	h.until("both merged", 20, h.closed(a, b))
}

// A stage:merge bead whose PR read fails with an error GitHub did not
// answer holds the merge line from the first tick, but the lead hears of it
// only when it fails again on the next tick.
func TestE2ETransientUnobservedBeadTellsTheLeadOnRecurrence(t *testing.T) {
	h := newHarness(t, 2, false)
	a := h.bead("Add a", "a.txt", "a\n")
	b := h.bead("Add b", "b.txt", "b\n")
	ready := func(id string) bool { return h.r.Log.Seen(id, events.ReadyToMerge, h.headOf(id)) }
	h.until("both in the merge line, one at its head", 40, func() bool {
		return h.show(a).Stage() == beads.StageMerge && h.show(b).Stage() == beads.StageMerge && (ready(a) || ready(b))
	})
	head := a
	if ready(b) {
		head = b
	}
	s, _, _ := pipeline.LoadState(h.show(head))
	held := func() int { return strings.Count(h.n.texts(), "no PR in t merges until it is fixed") }
	setErr := func(url string) {
		h.gh.mu.Lock()
		h.gh.prErr, h.gh.prErrText = url, "HTTP 502: bad gateway"
		h.gh.mu.Unlock()
	}
	h.global.AutoMerge = true
	setErr(s.PR)
	h.tick()
	if n := held(); n != 0 {
		t.Fatalf("%d merge-held notices after one transient failure, want 0:\n%s", n, h.n.texts())
	}
	h.gh.mu.Lock()
	for _, p := range h.gh.prs {
		if p.state != "OPEN" {
			t.Errorf("PR #%d is %s while %s could not be observed", p.number, p.state, head)
		}
	}
	h.gh.mu.Unlock()
	h.tick()
	if n := held(); n != 1 {
		t.Fatalf("%d merge-held notices after two transient failures in a row, want 1:\n%s", n, h.n.texts())
	}
	setErr("")
	h.until("both merged", 20, h.closed(a, b))
}

// Area scheduling: a bead does not start while another with its area has a PR in flight.
func TestE2EAreaWaitsForInFlightPR(t *testing.T) {
	h := newHarness(t, 2, false)
	a := h.bead("UI one", "u1.txt", "1\n", "area:ui")
	b := h.bead("UI two", "u2.txt", "2\n", "area:ui")
	h.until("first at merge", 20, func() bool { return h.show(a).Stage() == beads.StageMerge || h.show(b).Stage() == beads.StageMerge })
	first, second := a, b
	if h.show(b).Stage() == beads.StageMerge {
		first, second = b, a
	}
	if s := h.show(second).Stage(); s != beads.StageImplement {
		t.Fatalf("second ui bead started while the first PR is open: %s", s)
	}
	h.gh.mergeByHand(t, 1)
	h.until("second at merge", 20, func() bool { return h.show(second).Stage() == beads.StageMerge })
	_ = first
}

// A bead past implement that waits on the lead (blocked) or is held by hand
// (in progress) still has its PR open: a new bead in its area does not start
// until it closes. Status counts the beads no one has planned yet.
func TestE2EAreaWaitsForBlockedOrHeldBead(t *testing.T) {
	const holder = "manual-20261201T000000Z"
	for _, c := range []struct {
		name string
		hold func(h *harness, id string)
	}{
		{"blocked", func(h *harness, id string) {
			h.t.Helper()
			if err := h.bd.Update(h.ctx, id, "eric", beads.Update{Status: "blocked", Remove: []string{beads.StageImplement}, Add: []string{beads.StageReview, beads.NeedsHuman}}); err != nil {
				h.t.Fatal(err)
			}
		}},
		{"held", func(h *harness, id string) {
			h.t.Helper()
			if err := h.bd.Update(h.ctx, id, "eric", beads.Update{Remove: []string{beads.StageImplement}, Add: []string{beads.StageCI}}); err != nil {
				h.t.Fatal(err)
			}
			if err := h.bd.Claim(h.ctx, id, holder); err != nil {
				h.t.Fatal(err)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t, 2, false)
			first := h.bead("UI one", "u1.txt", "1\n", "area:ui")
			c.hold(h, first)
			second := h.bead("UI two", "u2.txt", "2\n", "area:ui")
			h.tick()
			h.tick()
			if b := h.show(second); b.Stage() != beads.StageImplement || b.Status != "open" || len(h.be.specs) != 0 {
				t.Fatalf("second ui bead started while the first is %s: %+v, %d runs", c.name, b, len(h.be.specs))
			}
			if _, err := h.bd.Create(h.ctx, "eric", "Follow-up", "task", "2", "no stage yet", nil); err != nil {
				t.Fatal(err)
			}
			// An epic never takes a stage, so it is not counted.
			if _, err := h.bd.Create(h.ctx, "eric", "An epic", "epic", "2", "children take the stages", nil); err != nil {
				t.Fatal(err)
			}
			if st := Status(h.ctx, h.global, h.d.Control, h.d.Repos, h.d.Now()); !strings.Contains(st, "  1 bead(s) with no stage, waiting for planning") {
				t.Fatalf("status does not count the unplanned bead:\n%s", st)
			}
			// The first bead finishes; a held bead is closed by its holder.
			if err := h.bd.Close(h.ctx, first, holder, "done by hand"); err != nil {
				t.Fatal(err)
			}
			h.until("second started", 5, func() bool { return h.show(second).Stage() != beads.StageImplement })
		})
	}
}

func TestE2EFreshSessionNotFoundIsBounded(t *testing.T) {
	h := newHarness(t, 1, false)
	h.be.script = func(agent.Spec) script {
		return func(context.Context, agent.Spec, <-chan struct{}) agentrun.Result {
			return agentrun.Result{Err: agentrun.ErrSessionNotFound, IsError: true}
		}
	}
	id := h.bead("Unavailable sessions", "s.txt", "s\n")
	h.until("bounded failure", 8, func() bool {
		return h.show(id).Has(beads.NeedsHuman) || len(h.be.specs) > 2
	})
	if len(h.be.specs) != 2 || count(h.records(id), failed) != 2 || !h.show(id).Has(beads.NeedsHuman) {
		t.Errorf("missing session on a fresh start: %d attempts, %d failures", len(h.be.specs), count(h.records(id), failed))
	}
}

// Changes mode resumes the author's session; when it is gone, the run starts
// again with a fresh session, still holding the claim.
func TestE2EResumeFailedStartsFresh(t *testing.T) {
	const setAside = "cannot set aside the failed resume's log"
	cases := []struct {
		name string
		// leave writes what the failed resume leaves behind, given its log's
		// path and the path that log is set aside at.
		leave   func(t *testing.T, log, aside string)
		wantLog bool
	}{
		{"no log", func(*testing.T, string, string) {}, false},
		{"log cannot be set aside", func(t *testing.T, log, aside string) {
			writeFile(t, log, "session not found\n")
			// A directory in the way fails the rename for root too.
			if err := os.Mkdir(aside, 0o755); err != nil {
				t.Error(err)
			}
		}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, 1, false)
			fixed := false
			h.gh.ci = func(string, int) string {
				if fixed {
					return "pass"
				}
				return "fail"
			}
			h.be.script = func(s agent.Spec) script {
				if s.Resume {
					return func(context.Context, agent.Spec, <-chan struct{}) agentrun.Result {
						tc.leave(t, s.LogPath, strings.TrimSuffix(s.LogPath, ".log")+".resume-failed.log")
						return agentrun.Result{Err: agentrun.ErrSessionNotFound, IsError: true}
					}
				}
				if s.JSONSchema == reviewSchema {
					return h.review
				}
				return func(ctx context.Context, s agent.Spec, k <-chan struct{}) agentrun.Result {
					if h.job(s).Implement.In.Mode == "changes" {
						fixed = true
					}
					return h.implement(ctx, s, k)
				}
			}
			id := h.bead("Resume", "r.txt", "r\n")
			h.until("at merge", 20, func() bool { return h.show(id).Stage() == beads.StageMerge })
			var resumed, fresh []agent.Spec
			for _, s := range h.be.specs {
				if s.Resume {
					resumed = append(resumed, s)
				} else if s.Skill == "implement-bead" {
					fresh = append(fresh, s)
				}
			}
			if len(resumed) != 1 || len(fresh) != 2 {
				t.Fatalf("resumed %d, fresh %d; want 1 and 2", len(resumed), len(fresh))
			}
			log := resumed[0].LogPath
			if fresh[1].LogPath != log {
				t.Errorf("fresh run logs to %s, want the resumed run's %s: it keeps the claim", fresh[1].LogPath, log)
			}
			if !h.r.Log.Seen(id, events.RunRetried, "author session not found, fresh session") {
				t.Error("no run.retried event")
			}
			if n := count(h.records(id), failed); n != 0 {
				t.Errorf("a gone session counted as %d failures", n)
			}
			out := h.out.String()
			if !tc.wantLog {
				if strings.Contains(out, setAside) {
					t.Errorf("a missing log is reported\n--- dispatcher output\n%s", out)
				}
				return
			}
			run := strings.TrimSuffix(filepath.Base(log), ".log")
			want := fmt.Sprintf("%s %s: %s of run %s: rename %s ", h.r.Name, id, setAside, run, log)
			if strings.Count(out, setAside) != 1 || !strings.Contains(out, want) {
				t.Errorf("want one line with %q\n--- dispatcher output\n%s", want, out)
			}
		})
	}
}

// CI triage end to end: a cancelled job is rerun with no one asked; a failed
// check goes straight to the author; when the author calls it flaky, the
// jobs are rerun, and a bead is filed once they pass.
func TestE2ECITriage(t *testing.T) {
	cases := []struct {
		name       string
		claimFlaky bool
		ci         func(attempt int) string
		check      func(h *harness, id string)
	}{
		{"cancelled job is rerun", false, func(a int) string {
			if a == 0 {
				return "cancelled"
			}
			return "pass"
		}, func(h *harness, id string) {
			h.t.Helper()
			h.until("reviewed", 15, func() bool { return h.show(id).Stage() == beads.StageMerge })
			if h.show(id).Has(beads.NeedsHuman) || count(h.records(id), func(r runrec.Doc) bool { return r.Mode == runrec.ModeCI }) > 0 {
				h.t.Errorf("a cancelled job reached the author or the lead")
			}
		}},
		{"failed check goes to the author at once", false, func(a int) string {
			if a == 0 {
				return "fail"
			}
			return "pass"
		}, func(h *harness, id string) {
			h.t.Helper()
			h.until("sent back", 15, func() bool {
				return count(h.records(id), func(r runrec.Doc) bool { return r.Mode == runrec.ModeCI }) > 0
			})
			if n := count(h.records(id), func(r runrec.Doc) bool { return r.Mode == runrec.ModeRerun }); n != 0 {
				h.t.Errorf("rerun %d times before the author saw it", n)
			}
		}},
		{"author calls it flaky", true, func(a int) string {
			if a == 0 {
				return "fail"
			}
			return "pass"
		}, func(h *harness, id string) {
			h.t.Helper()
			h.until("reviewed", 20, func() bool { return h.show(id).Stage() == beads.StageMerge })
			all, _ := h.bd.List(h.ctx, "open", "")
			n := 0
			for _, b := range all {
				if b.Title == "Fix flaky CI check: test" {
					n++
				}
			}
			if n != 1 {
				h.t.Errorf("want one flaky bead, got %d", n)
			}
			if msgs := h.n.texts(); strings.Contains(msgs, "Fix flaky CI check") {
				h.t.Errorf("a filed flaky bead goes to the event log only, not to the lead:\n%s", msgs)
			}
			// The flake is found once: closing its bead while the PR stays
			// at the same head files nothing again.
			for _, b := range all {
				if b.Title == "Fix flaky CI check: test" {
					if err := h.bd.Close(h.ctx, b.ID, "eric", "looked at it"); err != nil {
						h.t.Fatal(err)
					}
				}
			}
			h.tick()
			h.tick()
			if n := count(h.records(id), func(r runrec.Doc) bool { return r.Mode == runrec.ModeFound }); n != 1 {
				h.t.Errorf("flake found %d times, want once", n)
			}
			all, _ = h.bd.List(h.ctx, "open,closed", "")
			if n := count(all, func(b beads.Bead) bool { return b.Title == "Fix flaky CI check: test" }); n != 1 {
				h.t.Errorf("filed again after it was closed: %d beads", n)
			}
			h.stateIsRecords(id)
		}},
		{"author shows it fails the same on the base", true, func(a int) string {
			if a == 0 {
				return "fail"
			}
			return "pass"
		}, func(h *harness, id string) {
			h.t.Helper()
			h.flakyOnBase = true
			h.until("reviewed", 20, func() bool { return h.show(id).Stage() == beads.StageMerge })
			all, _ := h.bd.List(h.ctx, "open,closed", "")
			if n := count(all, func(b beads.Bead) bool { return strings.HasPrefix(b.Title, "Fix flaky CI check") }); n != 0 {
				h.t.Errorf("filed %d flaky beads for a check the base fails too", n)
			}
			h.gh.mu.Lock()
			body := h.gh.find("bead/" + id).body
			h.gh.mu.Unlock()
			if c := contract.Section(body, "Checks"); !strings.Contains(c, "fail only the way they fail on main: fails on main too") {
				h.t.Errorf("PR body's checks: %q\n%s", c, body)
			}
		}},
		{"cancelled again and again goes to the lead", false, func(int) string { return "cancelled" }, func(h *harness, id string) {
			h.t.Helper()
			h.until("escalated", 15, func() bool { return h.show(id).Has(beads.NeedsHuman) })
			if n := count(h.records(id), func(r runrec.Doc) bool { return r.Mode == runrec.ModeRerun }); n != pipelineMaxInfra() {
				h.t.Errorf("reruns before asking: %d", n)
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t, 1, false)
			h.claimFlaky = c.claimFlaky
			h.gh.ci = func(_ string, a int) string { return c.ci(a) }
			id := h.bead("CI "+c.name, "c.txt", "c\n")
			c.check(h, id)
		})
	}
}

func pipelineMaxInfra() int { return pipeline.MaxInfraReruns }

// A registry outage can end an Actions job with FAILURE before any of the
// PR's code runs. Only the dispatcher can rerun it on the unchanged head.
func TestE2ERegistryFailureRerunsWithoutAnAuthor(t *testing.T) {
	h := newHarness(t, 1, true)
	h.gh.ci = func(_ string, attempt int) string {
		if attempt == 0 {
			return "fail"
		}
		return "pass"
	}
	gh := &failedLogGitHub{GitHub: h.gh, log: `== test
docker: Error response from daemon: Head "https://registry.example/v2/base/manifests/stable": Get "https://auth.example/token": context deadline exceeded
Run 'docker run --help' for more information
##[error]Process completed with exit code 125.`}
	h.r.GH = gh
	id := h.bead("Package smoke test", "pkg.txt", "pkg\n")
	h.until("triaged", 12, func() bool {
		return h.show(id).Stage() == beads.StageChanges || count(h.records(id), func(r runrec.Doc) bool { return r.Mode == runrec.ModeRerun }) > 0
	})
	if h.show(id).Stage() == beads.StageChanges {
		t.Fatal("sent a registry timeout back to an author who cannot rerun Actions")
	}
	h.until("merged", 15, func() bool { return h.show(id).Status == beads.StatusClosed })
	records := h.records(id)
	if len(gh.calls) != 1 || count(records, func(r runrec.Doc) bool { return r.Skill == runrec.SkillImplement }) != 1 ||
		count(records, func(r runrec.Doc) bool { return r.Mode == runrec.ModeRerun && r.Rerun.Kind == pipeline.RerunInfra }) != 1 {
		t.Errorf("want one implement run and one infra rerun, got %v and logs %v", records, gh.calls)
	}
	h.stateIsRecords(id)
}

// Cancelled jobs in two workflow runs, one of whose reruns GitHub refuses
// every time: each rerun still counts, so the lead is asked after
// MaxInfraReruns instead of the other run being rerun forever.
func TestE2ERefusedRerunCounts(t *testing.T) {
	h := newHarness(t, 1, false)
	h.gh.lint = true
	h.gh.ci = func(string, int) string { return "cancelled" }
	id := h.bead("Two workflows", "w.txt", "w\n")
	h.until("rerun once", 15, func() bool {
		return count(h.records(id), func(r runrec.Doc) bool { return r.Mode == runrec.ModeRerun }) > 0
	})
	s, _, err := pipeline.LoadState(h.show(id))
	if err != nil {
		t.Fatal(err)
	}
	if s.Reruns.Infra != 1 {
		t.Errorf("after a rerun GitHub partly refused, %d reruns counted, want 1", s.Reruns.Infra)
	}
	if !strings.Contains(h.out.String(), "the workflow is disabled") {
		t.Errorf("the refused rerun was not logged:\n%s", h.out.String())
	}
	h.until("escalated", 10, func() bool { return h.show(id).Has(beads.NeedsHuman) })
	if n := count(h.records(id), func(r runrec.Doc) bool { return r.Mode == runrec.ModeRerun }); n != pipeline.MaxInfraReruns {
		t.Errorf("%d reruns before asking, want %d", n, pipeline.MaxInfraReruns)
	}
	h.stateIsRecords(id)
}

// Main's checks cannot be read: a red PR waits at ci, and the lead hears once
// (per error and day), not every tick.
func TestE2EMainUnreadableTellsTheLead(t *testing.T) {
	h := newHarness(t, 1, false)
	h.gh.ci = func(string, int) string { return "fail" }
	h.gh.mainErr = "HTTP 403: Resource not accessible by integration"
	id := h.bead("unreadable main", "u.txt", "u\n")
	h.until("at ci", 10, func() bool { return h.show(id).Stage() == beads.StageCI && h.show(id).Status == "open" })
	for i := 0; i < 3; i++ {
		h.tick()
	}
	if s := h.show(id).Stage(); s != beads.StageCI {
		t.Fatalf("stage %s, want ci while main is unread", s)
	}
	if n := strings.Count(h.n.texts(), "cannot be read"); n != 1 {
		t.Fatalf("want one notice, got %d:\n%s", n, h.n.texts())
	}
	if !strings.Contains(h.n.texts(), "HTTP 403") {
		t.Errorf("notice does not carry the error:\n%s", h.n.texts())
	}
}

// Main is red on the same check the PR fails: the bead waits at ci (no move
// to the author, no rerun), main's checks are read once per tick, and the
// lead hears once for main's head. When main is green again, the PR, still
// red at the same head, goes to the author.
func TestE2ERedMainWaits(t *testing.T) {
	h := newHarness(t, 1, false)
	h.gh.mainRed = true
	h.gh.ci = func(string, int) string { return "fail" }
	id := h.bead("red main", "m.txt", "m\n")
	h.until("at ci", 10, func() bool { return h.show(id).Stage() == beads.StageCI && h.show(id).Status == "open" })
	for i := 0; i < 4; i++ {
		h.gh.mu.Lock()
		before := h.gh.reads
		h.gh.mu.Unlock()
		h.tick()
		h.gh.mu.Lock()
		n := h.gh.reads - before
		h.gh.mu.Unlock()
		if n != 1 {
			t.Fatalf("main's checks read %d times in one tick", n)
		}
	}
	if s := h.show(id).Stage(); s != beads.StageCI {
		t.Fatalf("stage %s, want ci while main is red", s)
	}
	recs := h.records(id)
	if n := count(recs, func(r runrec.Doc) bool { return r.Mode == runrec.ModeCI || r.Mode == runrec.ModeRerun }); n != 0 {
		t.Fatalf("%d ci or rerun records while main is red", n)
	}
	if n := strings.Count(h.n.texts(), "main is red at"); n != 1 {
		t.Fatalf("want one red-main notice, got %d:\n%s", n, h.n.texts())
	}
	if !strings.Contains(h.n.texts(), "Failing: test.") {
		t.Errorf("notice does not name the check:\n%s", h.n.texts())
	}
	h.gh.mu.Lock()
	h.gh.mainRed = false
	h.gh.mu.Unlock()
	h.until("sent to the author", 5, func() bool {
		return count(h.records(id), func(r runrec.Doc) bool { return r.Mode == runrec.ModeCI }) > 0
	})
}

// fixMain lands a fix on main in the fake GitHub, marks main green and makes
// the PR's check fail until a head holds the fix, as when main broke it.
func fixMain(t *testing.T, h *harness) string {
	t.Helper()
	h.gh.mu.Lock()
	defer h.gh.mu.Unlock()
	fix, err := h.gh.git("commit-tree", "main^{tree}", "-p", "main", "-m", "fix: main")
	if err == nil {
		_, err = h.gh.git("update-ref", "refs/heads/main", fix)
	}
	if err != nil {
		t.Fatal(err)
	}
	h.gh.mainRed = false
	h.gh.ci = func(head string, _ int) string {
		if _, err := h.gh.git("merge-base", "--is-ancestor", fix, head); err != nil {
			return "fail"
		}
		return "pass"
	}
	return fix
}

// A PR fails a check that main failed too, then a fix lands on main and main
// turns green (factory-s2r). The dispatcher merges main into the branch and
// CI reruns, so the author never sees a failure the PR inherited.
func TestE2ERedPRBehindGreenMainIsUpdated(t *testing.T) {
	h := newHarness(t, 1, false)
	h.gh.mainRed = true
	h.gh.ci = func(string, int) string { return "fail" }
	id := h.bead("red main, then fixed", "m.txt", "m\n")
	h.until("at ci", 10, func() bool { return h.show(id).Stage() == beads.StageCI && h.show(id).Status == "open" })

	fix := fixMain(t, h)
	h.until("reviewed", 20, func() bool { return h.show(id).Stage() == beads.StageMerge })
	if n := count(h.records(id), func(r runrec.Doc) bool { return r.Mode == runrec.ModeCI }); n != 0 {
		t.Errorf("sent to the author %d times, want none", n)
	}
	if _, err := h.gh.git("merge-base", "--is-ancestor", fix, h.headOf(id)); err != nil {
		t.Errorf("the PR head %s lacks main's fix %s", h.headOf(id), fix)
	}
	if h.show(id).Has(beads.NeedsHuman) {
		t.Errorf("the lead was asked")
	}
}

// The factory-dq75 loop: a PR fails a check that main failed too, then a fix
// lands on main, whose own checks still run past pipeline.MainRunLimit, so
// the PR goes to its author without the dispatcher updating it. The author's
// CI run starts with main merged into its workspace, so it fixes the PR
// against main as it is now and never has to ask the lead to update the
// branch; done pushes the merge.
func TestE2ECIRunStartsWithTheBaseMergedIn(t *testing.T) {
	h := newHarness(t, 1, false)
	h.gh.mainRed = true
	h.gh.ci = func(string, int) string { return "fail" }
	id := h.bead("red main, then fixed", "m.txt", "m\n")
	h.until("at ci", 10, func() bool { return h.show(id).Stage() == beads.StageCI && h.show(id).Status == "open" })

	fix := fixMain(t, h)
	h.gh.mu.Lock()
	h.gh.mainRun = true
	h.gh.mu.Unlock()
	h.tick() // sees main's new head, still running its checks
	h.d.SetNow(func() time.Time { return time.Now().Add(pipeline.MainRunLimit + time.Minute) })
	var merge []string
	h.tweak = func(in contract.ImplementInput, _ agent.Spec, _ *contract.Implement) {
		if in.Mode == "changes" {
			merge = append(merge, in.Merge)
		}
	}
	h.until("reviewed again", 20, func() bool { return h.show(id).Stage() == beads.StageMerge })
	if len(merge) != 1 || merge[0] != "clean" {
		t.Fatalf("changes runs saw merges %q, want one clean merge of main", merge)
	}
	if _, err := h.gh.git("merge-base", "--is-ancestor", fix, h.headOf(id)); err != nil {
		t.Errorf("the PR head %s lacks main's fix %s", h.headOf(id), fix)
	}
	if h.show(id).Has(beads.NeedsHuman) {
		t.Errorf("the lead was asked")
	}
}

// A check still runs on main past pipeline.MainRunLimit: the PR failing it
// stops waiting and goes to its author, and the lead hears once for main's
// head.
func TestE2EStalledMainStopsHoldingPRs(t *testing.T) {
	h := newHarness(t, 1, false)
	h.gh.mainRun = true
	h.gh.ci = func(string, int) string { return "fail" }
	id := h.bead("stalled main", "sm.txt", "sm\n")
	h.until("at ci", 10, func() bool { return h.show(id).Stage() == beads.StageCI && h.show(id).Status == "open" })
	h.tick()
	if n := count(h.records(id), func(r runrec.Doc) bool { return r.Mode == runrec.ModeCI }); n != 0 {
		t.Fatalf("sent to the author while main still runs the check inside its limit")
	}
	h.d.SetNow(func() time.Time { return time.Now().Add(pipeline.MainRunLimit + time.Minute) })
	h.until("sent to the author", 5, func() bool {
		return count(h.records(id), func(r runrec.Doc) bool { return r.Mode == runrec.ModeCI }) > 0
	})
	h.tick()
	if n := strings.Count(h.n.texts(), "checks still run on main"); n != 1 {
		t.Fatalf("want one notice for main's head, got %d:\n%s", n, h.n.texts())
	}
	if !strings.Contains(h.n.texts(), "test.") {
		t.Errorf("notice does not name the check:\n%s", h.n.texts())
	}
}

// A commit made long ago and pushed straight to main: its age counts from
// when the dispatcher first saw it, so a PR failing a check main still runs
// waits, and the lead hears nothing of stalled checks.
func TestE2EOldCommitOnMainHoldsPRs(t *testing.T) {
	h := newHarness(t, 1, false)
	h.gh.mainRun = true
	h.gh.mainOld = 2 * pipeline.MainRunLimit
	h.gh.ci = func(string, int) string { return "fail" }
	id := h.bead("old main", "om.txt", "om\n")
	h.until("at ci", 10, func() bool { return h.show(id).Stage() == beads.StageCI && h.show(id).Status == "open" })
	h.tick()
	if n := count(h.records(id), func(r runrec.Doc) bool { return r.Mode == runrec.ModeCI }); n != 0 {
		t.Fatalf("sent to the author while main's newly seen head still runs the check")
	}
	if strings.Contains(h.n.texts(), "checks still run on main") {
		t.Fatalf("stalled notice for a head just seen:\n%s", h.n.texts())
	}
}

// The review contract end to end: a first result that does not answer every
// criterion is repaired in the same session; the review asks for changes
// on a missing test; the re-review checks the earlier item by its number and
// merges; the dispatcher posts both GitHub reviews, keeps the numbers and
// counts the round. Each new run asks for the built-in review from the
// commit the brief names.
func TestE2ETypedReviewRoundTrip(t *testing.T) {
	h := newHarness(t, 1, true)
	id := h.bead("Typed", "t.txt", "t\n")
	var repairs []string
	h.verdict = func(in contract.ReviewInput, s agent.Spec) contract.Review {
		if in.MaxRounds != 6 {
			t.Errorf("round %d: review budget = %d, want 6", in.Round, in.MaxRounds)
		}
		if (in.Round == 1 && in.From == "") || s.Review != in.From {
			t.Errorf("round %d: built-in review from %q, brief says %q", in.Round, s.Review, in.From)
		}
		switch {
		case in.Round == 1 && !s.Resume:
			rev := approve(in)
			rev.Criteria = rev.Criteria[:1] // forgets criterion 2
			return rev
		case in.Round == 1:
			repairs = append(repairs, s.Prompt)
			rev := approve(in)
			rev.Verdict = "changes"
			rev.Changes = []contract.Change{{Kind: "tests", File: "t.txt", Line: 1, Problem: "no test", Fix: "add one"}}
			return rev
		}
		if len(in.Earlier) != 1 || in.Earlier[0].N != 1 || in.LastReviewed == "" {
			t.Errorf("round 2 input: %+v", in)
		}
		return approve(in) // marks item 1 fixed
	}
	h.until("merged", 30, h.closed(id))

	if len(repairs) != 1 || !strings.Contains(repairs[0], "criterion 2 is not answered") {
		t.Fatalf("repair turns %q", repairs)
	}
	var reviews []runrec.Doc
	for _, r := range h.records(id) {
		if r.Skill == runrec.SkillReview {
			reviews = append(reviews, r)
		}
	}
	if len(reviews) != 2 || reviews[0].Review.Verdict != "changes" || reviews[1].Review.Verdict != "merge" ||
		reviews[0].Review.Round != 1 || reviews[1].Review.Round != 2 || reviews[0].Review.Items[0].N != 1 {
		t.Fatalf("review records: %+v / %+v", reviews[0], reviews[len(reviews)-1])
	}
	h.stateIsRecords(id)
	bodies, _ := h.gh.ReviewBodies(h.ctx, 1)
	if len(bodies) != 2 || !strings.Contains(bodies[0], "1. `t.txt:1` — no test → add one") || !strings.Contains(bodies[1], "- 1. fixed") {
		t.Fatalf("GitHub reviews:\n%s", strings.Join(bodies, "\n---\n"))
	}
	if _, err := os.Stat(h.ws.dir(reviewWS(h.r, id))); !os.IsNotExist(err) {
		t.Errorf("review checkout left behind")
	}
	evs, err := h.r.Log.Read()
	if err != nil {
		t.Fatal(err)
	}
	var verdicts []string
	for _, ev := range evs {
		if ev.Bead == id && ev.Event == events.ReviewVerdict {
			verdicts = append(verdicts, ev.Detail)
		}
	}
	if want := []string{"changes (round 1): tests — no test", "merge (round 2)"}; !slices.Equal(verdicts, want) {
		t.Errorf("review.verdict details = %q, want %q", verdicts, want)
	}
}

// A review that never returns a valid result counts as a failed run after
// the repair turns (then, like a crash, it is retried once and escalated).
func TestE2EReviewRepairsRunOut(t *testing.T) {
	h := newHarness(t, 1, true)
	id := h.bead("Never valid", "n.txt", "n\n")
	// The retry run may still be writing when the test reads.
	var turns atomic.Int32
	h.verdict = func(in contract.ReviewInput, _ agent.Spec) contract.Review {
		turns.Add(1)
		rev := approve(in)
		rev.Criteria = rev.Criteria[1:] // never answers criterion 1
		return rev
	}
	h.until("the review run failed", 30, func() bool { return count(h.records(id), failed) > 0 })
	// The same tick may already have started the retry, so count at least.
	if n := int(turns.Load()); n < 1+pipeline.MaxRepairs {
		t.Errorf("%d turns, want %d (the run and its repairs)", n, 1+pipeline.MaxRepairs)
	}
	var fail *runrec.Doc
	for _, r := range h.records(id) {
		if failed(r) {
			fail = &r
		}
	}
	if !strings.Contains(fail.Handoff, "rejected after 3 repair turns") || !strings.Contains(fail.Handoff, "criterion 1 is not answered") ||
		!strings.Contains(fail.Handoff, "Retrying once") {
		t.Errorf("failure record: %q", fail.Handoff)
	}
	if b := h.show(id); b.Stage() != beads.StageReview {
		t.Errorf("left %s, want it back at review for the retry", b.Stage())
	}
}

// The implement contract end to end: a result that claims a test run at
// another sha is repaired; the dispatcher pushes, opens the PR with a body
// built from the result, files the discovered bead once, and after a review
// answers its items on the PR by number. The review's item was already met,
// so the changes run commits nothing: its result still goes back to review,
// with the PR body rewritten from it.
func TestE2ETypedImplement(t *testing.T) {
	h := newHarness(t, 1, true)
	h.alreadyFixed = true
	id := h.bead("Typed impl", "i.txt", "i\n")
	var repairs []string
	var round2Body string
	h.tweak = func(in contract.ImplementInput, s agent.Spec, out *contract.Implement) {
		if in.Mode == "changes" {
			out.Summary = "already tested in i_test"
		}
		if in.Mode == "new" {
			out.Discovered = []contract.BeadSpec{{Title: "Rename the helper", Type: "chore", Priority: 3, Description: "it says the wrong thing",
				Criteria: []string{"the helper is renamed"}}}
			if !s.Resume {
				out.Tested = "0000000"
			} else {
				repairs = append(repairs, s.Prompt)
			}
		}
	}
	h.verdict = func(in contract.ReviewInput, _ agent.Spec) contract.Review {
		if in.Round == 1 {
			rev := approve(in)
			rev.Verdict = "changes"
			rev.Changes = []contract.Change{{Kind: "tests", File: "i.txt", Problem: "untested", Fix: "test it"}}
			return rev
		}
		round2Body = in.PR.Body
		return approve(in)
	}
	h.until("merged", 30, h.closed(id))
	if !strings.Contains(round2Body, "already tested in i_test") || !strings.Contains(round2Body, "## Filed\n") {
		t.Errorf("round 2 reviewed the body:\n%s", round2Body)
	}
	if len(repairs) != 1 || !strings.Contains(repairs[0], `"0000000" is not the head`) {
		t.Fatalf("repairs %q", repairs)
	}
	pr, _ := h.gh.PR(h.ctx, "1")
	if pr.Title != "feat: "+id || !strings.Contains(pr.Body, "## Acceptance criteria\n- [x] i.txt holds the new content — fake test") ||
		!strings.Contains(pr.Body, "## Filed\n") {
		t.Fatalf("PR %q:\n%s", pr.Title, pr.Body)
	}
	comments, _ := h.gh.CommentBodies(h.ctx, 1)
	if len(comments) != 1 || !strings.Contains(comments[0], "1. fixed — done") {
		t.Fatalf("PR comments:\n%s", strings.Join(comments, "\n---\n"))
	}
	all, _ := h.bd.List(h.ctx, "open", "")
	n := 0
	for _, b := range all {
		if b.Title == "Rename the helper" {
			n++
			if b.Stage() != "" {
				t.Errorf("discovered bead has a stage: %+v", b)
			}
		}
	}
	if n != 1 {
		t.Errorf("discovered bead filed %d times, want once", n)
	}
	for _, r := range h.records(id) {
		if r.Skill == runrec.SkillImplement && (r.Implement == nil || r.Head == "") {
			t.Errorf("implement record not typed: %+v", r)
		}
	}
}

// An author who escalates in changes mode still owes the review items after
// the lead answers: the next run gets them with the answer, and may hand the
// head on unchanged when they are already met.
func TestE2EAnswerKeepsReviewItems(t *testing.T) {
	h := newHarness(t, 1, true)
	h.alreadyFixed = true
	id := h.bead("Ask first", "q.txt", "q\n")
	var changesRuns []contract.ImplementInput
	h.tweak = func(in contract.ImplementInput, _ agent.Spec, out *contract.Implement) {
		if in.Mode != "changes" {
			return
		}
		changesRuns = append(changesRuns, in)
		if len(changesRuns) == 1 {
			out.Outcome.Kind, out.Tested = "escalate", ""
			out.Outcome.Question = &contract.Question{Proposal: "I'll hand it on as it is.", Ask: "Already met?",
				Options: []contract.Option{{Choice: "a", Consequence: "x"}, {Choice: "b", Consequence: "y"}}, Pick: "A", Why: "w"}
		}
	}
	h.verdict = func(in contract.ReviewInput, s agent.Spec) contract.Review {
		rev := approve(in)
		if in.Round == 1 {
			rev.Verdict = "changes"
			rev.Changes = []contract.Change{{Kind: "tests", File: "q.txt", Problem: "untested", Fix: "test it"}}
		} else if in.From != "" || s.Review != "" {
			// The author handed on with no new commit: nothing new to review.
			t.Errorf("round %d at the reviewed head: built-in review from %q / %q, want none", in.Round, in.From, s.Review)
		}
		return rev
	}
	h.until("escalated", 30, func() bool { return h.show(id).Has(beads.NeedsHuman) })
	if _, err := Answer(h.ctx, h.r, id, "It is met; hand it on."); err != nil {
		t.Fatal(err)
	}
	h.until("merged", 30, h.closed(id))
	if len(changesRuns) != 2 || len(changesRuns[1].Items) != 1 || changesRuns[1].Answer != "It is met; hand it on." ||
		changesRuns[1].Start != changesRuns[0].Start {
		t.Fatalf("changes runs: %+v", changesRuns)
	}
}

// An author who hands a bead up in changes mode leaves it at its stage with
// tier:advanced: the next run starts fresh on the advanced model with the
// reason and the review items, and may not hand it up again.
func TestE2EHandUpKeepsReviewItems(t *testing.T) {
	h := newHarness(t, 1, true)
	h.alreadyFixed = true
	id := h.bead("Hard one", "h.txt", "h\n")
	var changesRuns []contract.ImplementInput
	h.tweak = func(in contract.ImplementInput, _ agent.Spec, out *contract.Implement) {
		if in.Mode != "changes" {
			return
		}
		changesRuns = append(changesRuns, in)
		if len(changesRuns) == 1 {
			out.Outcome.Kind, out.Outcome.Advanced, out.Tested = contract.OutcomeAdvanced, "the fix spans the lock order", ""
		}
	}
	h.verdict = func(in contract.ReviewInput, _ agent.Spec) contract.Review {
		rev := approve(in)
		if in.Round == 1 {
			rev.Verdict = "changes"
			rev.Changes = []contract.Change{{Kind: "tests", File: "h.txt", Problem: "untested", Fix: "test it"}}
		}
		return rev
	}
	h.until("merged", 30, h.closed(id))
	if !h.show(id).Has(beads.TierAdvanced) {
		t.Errorf("labels %v, want %s", h.show(id).Labels, beads.TierAdvanced)
	}
	if got := h.starts(id, "implement-bead changes"); !slices.Equal(got, []string{"claude:claude-sonnet-5-5", "claude:claude-opus-5-5"}) {
		t.Errorf("changes runs on %v, want the default model then the advanced one", got)
	}
	if len(changesRuns) != 2 || !changesRuns[0].HandUp || changesRuns[1].HandUp ||
		changesRuns[1].HandedUp != "the fix spans the lock order" || len(changesRuns[1].Items) != 1 {
		t.Fatalf("changes runs: %+v", changesRuns)
	}
	evs, err := events.Read(events.Path(h.repo))
	if err != nil {
		t.Fatal(err)
	}
	if n := count(evs, func(e events.Event) bool { return e.Event == events.HandedUp && e.Bead == id }); n != 1 {
		t.Errorf("%d hand-up events, want 1", n)
	}
}

// A tick reads no comments: the state comes with the bead list, and a
// comment, record-like or not, changes nothing.
func TestE2EStateFromTheBeadOnly(t *testing.T) {
	h := newHarness(t, 0, false) // cap 0: beads are observed, nothing starts
	id := h.bead("Add a", "a.txt", "a\n")
	crash := runrec.Write{Run: "factory-1", Mode: runrec.ModeCrash, PR: "https://github.com/o/r/pull/1"}.String()
	for _, c := range []string{crash, crash, "a note"} {
		if err := h.bd.Comment(h.ctx, id, "factory-1", c); err != nil {
			t.Fatal(err)
		}
	}
	calls := filepath.Join(t.TempDir(), "calls")
	wrapper := filepath.Join(t.TempDir(), "bd")
	writeFile(t, wrapper, "#!/bin/sh\necho \"$*\" >> "+calls+"\nexec bd \"$@\"\n")
	if err := os.Chmod(wrapper, 0o755); err != nil {
		t.Fatal(err)
	}
	h.useBDWrapper(wrapper)
	for i := 0; i < 2; i++ {
		h.tick()
	}
	if b, _ := os.ReadFile(calls); strings.Contains(string(b), "comments") {
		t.Errorf("a tick read comments:\n%s", b)
	}
	if s, _, _ := pipeline.LoadState(h.show(id)); s.Failures != 0 || s.PR != "" {
		t.Errorf("comments became state: %+v", s)
	}
}

// The product owner's door: a plan is checked whole (a rejected one writes
// nothing), then filed parents and deps first, a bead changed in place, and a
// branch adopted once the lead queues its bead, which the pipeline then
// reviews and merges.
func TestE2EPlanApply(t *testing.T) {
	h := newHarness(t, 1, true)
	old, _ := h.bd.Create(h.ctx, "eric", "Old idea", "task", "3", "rough", nil)
	// Deferred: made ready, it must also open, or bd ready never picks it up.
	if err := h.bd.Update(h.ctx, old, "eric", beads.Update{Status: "deferred"}); err != nil {
		t.Fatal(err)
	}
	// Work done outside the factory, on its own branch.
	run(t, h.repo, "git", "checkout", "-q", "-b", "outside")
	writeFile(t, filepath.Join(h.repo, "o.txt"), "o\n")
	run(t, h.repo, "git", "add", "o.txt")
	run(t, h.repo, "git", "commit", "-qm", "feat: outside work")
	run(t, h.repo, "git", "push", "-q", "origin", "outside")
	run(t, h.repo, "git", "checkout", "-q", "main")

	ready := func(key, title string) contract.PlannedBead {
		return contract.PlannedBead{Key: key, Title: title, Type: "task", Description: "why it matters", Criteria: []string{"it works"},
			Design: "x.go. Out of scope: the rest.", Size: "s", Priority: 2, Deps: []string{}, Ready: true}
	}
	epic := contract.PlannedBead{Key: "e", Title: "Export", Type: "epic", Description: "exports", Criteria: []string{"both formats export"},
		Size: "none", Priority: 2, Deps: []string{}}
	a := ready("a", "Export CSV")
	a.Parent = "e"
	b := ready("b", "Export JSON")
	b.Parent, b.Deps, b.Area = "e", []string{"a"}, "export"
	g := ready("g", "Changed idea")
	g.ID = old
	o := ready("o", "Adopt the outside work")
	plan := contract.Plan{Beads: []contract.PlannedBead{b, a, epic, g, o}, Adopt: &contract.Adopt{Branch: "outside", Key: "o"}}

	bad := plan
	bad.Beads = append([]contract.PlannedBead{}, plan.Beads...)
	bad.Beads[0].Deps = []string{"nope"}
	raw, _ := json.Marshal(bad)
	before, _ := h.bd.List(h.ctx, "open", "")
	if _, err := CheckPlan(h.ctx, h.r, raw); err == nil || !strings.Contains(err.Error(), `"nope" is neither`) {
		t.Fatalf("bad plan: %v", err)
	}
	if after, _ := h.bd.List(h.ctx, "open", ""); len(after) != len(before) {
		t.Fatal("a rejected plan wrote beads")
	}

	raw, _ = json.Marshal(plan)
	p, err := CheckPlan(h.ctx, h.r, raw)
	if err != nil {
		t.Fatal(err)
	}
	table, err := ApplyPlan(h.ctx, h.r, p, "claude:claude-opus-5-5", "interactive")
	if err != nil {
		t.Fatalf("%v\n%s", err, table)
	}
	filed, _ := h.bd.List(h.ctx, "open,deferred", "")
	for _, f := range filed {
		if f.Has(beads.Ready) {
			h.refine(f.ID)
			if _, err := Queue(h.ctx, h.r, f.ID, ""); err != nil {
				t.Fatal(err)
			}
		}
	}
	byTitle := map[string]*beads.Bead{}
	all, _ := h.bd.List(h.ctx, "open", "")
	for i := range all {
		full := h.show(all[i].ID)
		byTitle[full.Title] = full
	}
	e, csv, js := byTitle["Export"], byTitle["Export CSV"], byTitle["Export JSON"]
	if e == nil || csv == nil || js == nil || e.Stage() != "" || csv.Stage() != beads.StageImplement || !js.Has("area:export") {
		t.Fatalf("filed: %+v\n%s", byTitle, table)
	}
	if csv.Parent != e.ID || js.Parent != e.ID || !strings.Contains(csv.AcceptanceCriteria, "- [ ] it works") {
		t.Errorf("parents or criteria: %+v %+v", csv, js)
	}
	if gb := h.show(old); gb.Title != "Changed idea" || gb.Stage() != beads.StageImplement || !gb.Has("size:s") || gb.Status != "open" {
		t.Errorf("changed: %+v", gb)
	}
	if n := count(h.records(old), func(r runrec.Doc) bool { return r.Skill == runrec.SkillPlan && r.Mode == "change" }); n != 1 {
		t.Errorf("%d change records", n)
	}
	ad := byTitle["Adopt the outside work"]
	if ad == nil || ad.Stage() != beads.StageCI {
		t.Fatalf("adopted: %+v", ad)
	}
	h.until("the adopted work merged", 20, h.closed(ad.ID))
	if main := run(t, h.gh.remote, "git", "ls-tree", "--name-only", "main"); !strings.Contains(main, "o.txt") {
		t.Errorf("adopted work not on main: %s", main)
	}
}

// tap presses the button labelled label on m and returns the reply.
func (h *harness) tap(m notify.Message, label string) string {
	h.t.Helper()
	i := slices.IndexFunc(m.Options, func(o notify.Option) bool { return o.Label == label })
	if i < 0 {
		h.t.Fatalf("no %s button on:\n%s", label, m.Text)
	}
	if n := len(m.Options[i].Data); n > 64 {
		h.t.Errorf("%s button data is %d bytes, over Telegram's 64", label, n)
	}
	before := len(h.n.messages())
	h.d.HandleReply(h.ctx, notify.Reply{Data: m.Options[i].Data})
	ms := h.n.messages()
	if len(ms) != before+1 {
		h.t.Fatalf("%d replies to %s, want 1", len(ms)-before, label)
	}
	return ms[before].Text
}

// Each run's end event carries what its log shows it used; a repair turn's
// event does not, so a run is counted once.
func TestE2EUsageOnRunEnd(t *testing.T) {
	h := newHarness(t, 1, true)
	id := h.bead("Costed", "c.txt", "c\n")
	board := BoardRepo(h.r)
	if read, _ := board.Read(h.ctx); read.Usage == nil || read.Usage.All.Total.Runs != 0 {
		t.Fatal("expected an empty usage report before launch")
	}
	play := h.be.script
	h.be.script = func(s agent.Spec) script {
		inner := play(s)
		return func(ctx context.Context, s agent.Spec, killed <-chan struct{}) agentrun.Result {
			res := inner(ctx, s, killed)
			res.Record("main", agentrun.Usage{CostUSD: 0.2, CacheRead: 100})
			res.Record("helper", agentrun.Usage{CostUSD: 0.05, Output: 10})
			return res
		}
	}
	h.verdict = func(in contract.ReviewInput, s agent.Spec) contract.Review {
		rev := approve(in)
		if !s.Resume {
			rev.Criteria = rev.Criteria[:1] // forgets criterion 2: one repair turn
		}
		return rev
	}
	h.until("merged", 30, h.closed(id))

	evs, err := events.Read(events.Path(h.repo))
	if err != nil {
		t.Fatal(err)
	}
	ended, repairs := 0, 0
	for _, e := range evs {
		switch {
		case e.Event == events.RunEnded:
			ended++
			if e.Usage == nil || e.Usage.CostUSD != 0.25 || e.Pricing == nil || len(e.Pricing.Models) != 2 || e.Mode == "" {
				t.Errorf("%s %s: usage %+v, want $0.25", e.Event, e.Detail, e.Usage)
			}
		case e.Event == events.RunRetried && strings.Contains(e.Detail, "repair turn"):
			repairs++
			if e.Usage != nil || e.Pricing != nil {
				t.Errorf("%s %s: usage %+v, want none", e.Event, e.Detail, e.Usage)
			}
		case e.Usage != nil || e.Pricing != nil:
			t.Errorf("%s %s carries usage", e.Event, e.Detail)
		}
	}
	if ended != 2 || repairs != 1 {
		t.Errorf("%d run.ended and %d repair turns, want 2 and 1", ended, repairs)
	}
	read, _ := board.Read(h.ctx)
	if read.Err != nil || read.Usage == nil || len(read.Beads) != 1 || read.Beads[0].Usage == nil {
		t.Fatalf("board read %+v", read)
	}
	u := *read.Beads[0].Usage
	if u.USD != .5 || u.Tokens() != 220 || u.Runs != 2 || read.Usage.All.Total.USD != u.USD {
		t.Fatalf("board usage %+v", read.Usage)
	}
	detail, err := board.Bead(h.ctx, id, &read.Beads[0])
	if err != nil || detail.Usage == nil || *detail.Usage != u || len(detail.Runs) != 2 ||
		detail.Runs[0].Stage != "implement" || detail.Runs[1].Stage != "review" {
		t.Fatalf("bead usage %+v, %v", detail.Runs, err)
	}
	// Put the entire exercise in one digest day even when it crosses midnight.
	for i := range evs {
		evs[i].Time = detail.Runs[0].Time
	}
	if dg := pipeline.BuildDigest(nil, evs, detail.Runs[0].Time.Local(), time.Now()); dg.Usage.USD != u.USD || dg.Usage.Tokens() != u.Tokens() {
		t.Fatalf("digest usage %+v, want %+v", dg.Usage, u)
	}
}

// An implement run the dispatcher stopped is resumed in its session and
// worktree by the next run; a stopped review starts fresh, and so does a
// stopped implement run whose worktree is gone.
func TestE2EResumeStoppedRun(t *testing.T) {
	for _, c := range []struct {
		name       string
		stop       string // the run to stop: "new", "changes" or "review"
		dropTree   bool   // remove the worktree before the next run
		wantResume bool
	}{
		{"new run resumes", "new", false, true},
		{"new run, worktree gone: fresh", "new", true, false},
		{"fix round resumes", "changes", false, true},
		{"fix round, worktree gone: fresh", "changes", true, false},
		{"review: fresh", "review", false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t, 1, false)
			h.verdict = func(in contract.ReviewInput, _ agent.Spec) contract.Review {
				rev := approve(in)
				if in.Round == 1 { // one fix round
					rev.Verdict = "changes"
					rev.Changes = []contract.Change{{Kind: "tests", File: "s.txt", Line: 1, Problem: "no test", Fix: "add one"}}
				}
				return rev
			}
			var stops atomic.Int32
			h.be.script = func(s agent.Spec) script {
				mode := "review"
				if s.JSONSchema != reviewSchema {
					mode = h.job(s).Implement.In.Mode
				}
				if mode == c.stop && stops.Add(1) == 1 {
					return func(_ context.Context, _ agent.Spec, killed <-chan struct{}) agentrun.Result {
						<-killed
						return agentrun.Result{Killed: true}
					}
				}
				if mode == "review" {
					return h.review
				}
				return h.implement
			}
			id := h.bead("Stopped", "s.txt", "s\n")
			h.until("the run to stop started", 40, func() bool { return stops.Load() == 1 && h.show(id).Status == "in_progress" })
			h.d.Shutdown()
			if c.dropTree {
				_ = h.d.removeBeadWorkspace(h.ctx, h.r, id)
			}
			h.be.mu.Lock()
			n, stopped := len(h.be.specs), h.be.specs[len(h.be.specs)-1]
			h.be.mu.Unlock()
			h.d.Tick(h.ctx)
			h.until("the next run started", 20, func() bool {
				h.be.mu.Lock()
				defer h.be.mu.Unlock()
				return len(h.be.specs) > n
			})
			h.be.mu.Lock()
			next := h.be.specs[n]
			h.be.mu.Unlock()
			var session string
			for _, r := range h.records(id) {
				if r.Mode == runrec.ModeInterrupted {
					session = r.Session
				}
			}
			if c.stop == "review" && session != "" {
				t.Errorf("a stopped review recorded session %q", session)
			}
			resumed := next.Resume && session != "" && next.SessionID == session
			if resumed != c.wantResume || c.wantResume && next.Dir != stopped.Dir {
				t.Errorf("next run %+v resumed=%v, want %v (stopped run in %s)", next, resumed, c.wantResume, stopped.Dir)
			}
			if c.stop != "review" {
				if in := h.job(next).Implement.In; in.StoppedModel != "" || strings.Contains(in.Brief(), "was stopped before it finished") {
					t.Errorf("resumed or fresh-worktree run got StoppedModel=%q:\n%s", in.StoppedModel, in.Brief())
				}
			}
		})
	}
}

// A fix round that committed its CI fix and was stopped before handing it
// over leaves a commit the PR lacks; the next round finds the fix there,
// returns done without a new commit, and the dispatcher pushes it.
func TestE2EStoppedFixRoundIsPushedByTheNext(t *testing.T) {
	h := newHarness(t, 1, false)
	var mu sync.Mutex
	first := ""
	h.gh.ci = func(head string, _ int) string {
		mu.Lock()
		defer mu.Unlock()
		if first == "" {
			first = head
		}
		if head == first {
			return "fail"
		}
		return "pass"
	}
	var rounds atomic.Int32
	fix := make(chan string, 1)
	var next contract.ImplementInput
	h.be.script = func(s agent.Spec) script {
		if s.JSONSchema == reviewSchema {
			return h.review
		}
		if h.job(s).Implement.In.Mode != "changes" {
			return h.implement
		}
		switch rounds.Add(1) {
		case 1: // commits the fix, then is stopped
			return func(_ context.Context, s agent.Spec, killed <-chan struct{}) agentrun.Result {
				run(h.t, s.Dir, "git", "commit", "-q", "--allow-empty", "-m", "fix: CI")
				fix <- run(h.t, s.Dir, "git", "rev-parse", "HEAD")
				<-killed
				return agentrun.Result{Killed: true}
			}
		default: // finds the fix there and commits nothing
			return func(_ context.Context, s agent.Spec, _ <-chan struct{}) agentrun.Result {
				in := h.job(s).Implement.In
				mu.Lock()
				next = in
				mu.Unlock()
				out := contract.Implement{Outcome: contract.Outcome{Kind: "done"}, Summary: "the earlier round's fix", Tested: run(h.t, s.Dir, "git", "rev-parse", "HEAD"), Criteria: []contract.Evidence{}, Derived: []contract.Derived{}, Choices: []string{}, Answers: []contract.EarlierCheck{}, Discovered: []contract.BeadSpec{}}
				for _, c := range in.Criteria {
					out.Criteria = append(out.Criteria, contract.Evidence{N: c.N, Evidence: "fake test"})
				}
				return result(out)
			}
		}
	}
	id := h.bead("Stopped fix", "f.txt", "f\n")
	h.until("the fix round started", 40, func() bool { return rounds.Load() == 1 && len(fix) == 1 })
	h.d.Shutdown()
	sha := <-fix
	h.until("the fix pushed", 20, func() bool { return h.headOf(id) == sha })
	if h.show(id).Has(beads.NeedsHuman) {
		t.Errorf("the next round escalated:\n%s", h.out.String())
	}
	mu.Lock()
	in := next
	mu.Unlock()
	if in.Start != sha || in.PR == nil || in.PR.Head == sha || !strings.Contains(in.Brief(), "The worktree has commits the PR") {
		t.Errorf("next round's input: start %s, PR %+v, want start %s ahead of the PR, said in the brief", in.Start, in.PR, sha)
	}
}

// A run that changes .github/ hands nothing over unless its bead allows it:
// the lead is asked, and nothing is pushed.
func TestE2EWorkflowChangeNeedsTheLabel(t *testing.T) {
	h := newHarness(t, 2, true)
	guarded := h.bead("Workflow", ".github/workflows/ci.yml", "on: push\n")
	allowed := h.bead("Allowed workflow", ".github/workflows/ok.yml", "on: push\n", pipeline.AllowWorkflows)
	h.until("guarded escalated, allowed handed over", 15, func() bool {
		return h.show(guarded).Has(beads.NeedsHuman) && h.show(allowed).Stage() != beads.StageImplement
	})
	recs := h.records(guarded)
	if q := recs[len(recs)-1].Question.Text(); !strings.Contains(q, ".github/workflows/ci.yml") {
		t.Errorf("the question does not name the workflow: %s", q)
	}
	if out := run(t, "", "git", "ls-remote", h.gh.remote, "refs/heads/bead/"+guarded); out != "" {
		t.Errorf("the guarded branch was pushed: %s", out)
	}
	if out := run(t, "", "git", "ls-remote", h.gh.remote, "refs/heads/bead/"+allowed); out == "" {
		t.Error("the allowed branch was not pushed")
	}
}

// Docker failing to run the agent (exit 125, no result) is no failure of
// the run: it is recorded interrupted and the bead runs again.
func TestE2EContainerFailureIsInterrupted(t *testing.T) {
	h := newHarness(t, 1, true)
	var broken atomic.Bool
	broken.Store(true)
	h.be.script = func(agent.Spec) script {
		if broken.Swap(false) {
			return func(context.Context, agent.Spec, <-chan struct{}) agentrun.Result {
				return agentrun.Result{ExitCode: 125, Err: errors.New("docker: Error response from daemon")}
			}
		}
		return h.implement
	}
	id := h.bead("Infra", "i.txt", "i\n")
	h.until("handed over", 15, func() bool { return h.show(id).Stage() != beads.StageImplement })
	recs := h.records(id)
	if n := count(recs, func(r runrec.Doc) bool { return r.Mode == runrec.ModeInterrupted }); n != 1 {
		t.Errorf("%d interrupted records, want 1", n)
	}
	if n := count(recs, failed); n != 0 {
		t.Errorf("%d failure records, want 0", n)
	}
	if !h.ws.exists(beadWS(h.r, id)) {
		t.Error("the bead's workspace went at its handover")
	}
}

// A run whose branch cannot be read from its workspace (here it deleted it)
// is told so in a repair turn, not retried until it can be.
func TestE2EUnreadableBranchGoesBackToTheRun(t *testing.T) {
	h := newHarness(t, 1, true)
	id := h.bead("Lost branch", "l.txt", "l\n")
	h.tweak = func(in contract.ImplementInput, s agent.Spec, _ *contract.Implement) {
		if !s.Resume {
			run(t, s.Dir, "git", "checkout", "-q", "--detach")
			run(t, s.Dir, "git", "branch", "-q", "-D", in.Branch)
			return
		}
		run(t, s.Dir, "git", "checkout", "-q", "-b", in.Branch)
	}
	h.until("handed over", 15, func() bool { return h.show(id).Stage() != beads.StageImplement })
	if recs := h.records(id); recs[0].Outcome != beads.StageCI {
		t.Errorf("first record %+v, want the run handed over", recs[0])
	}
	repairs := 0
	for _, s := range h.be.specs {
		if s.Resume && strings.Contains(s.Prompt, "refs/heads/bead/"+id) {
			repairs++
		}
	}
	if repairs != 1 {
		t.Errorf("%d repair turns, want 1", repairs)
	}
}

// Docker failing every run of a bead is retried pipeline.MaxInfra times,
// then the lead is asked: a broken runtime does not retry on every tick.
func TestE2EContainerFailingOnGoesToTheLead(t *testing.T) {
	h := newHarness(t, 1, true)
	h.be.script = func(agent.Spec) script {
		return func(context.Context, agent.Spec, <-chan struct{}) agentrun.Result {
			return agentrun.Result{ExitCode: 125, Err: errors.New("docker: Error response from daemon")}
		}
	}
	id := h.bead("Broken docker", "d.txt", "d\n")
	h.until("escalated", 3*pipeline.MaxInfra, func() bool { return h.show(id).Has(beads.NeedsHuman) })
	recs := h.records(id)
	if n := count(recs, func(r runrec.Doc) bool { return r.Mode == runrec.ModeInterrupted && r.Infra }); n != pipeline.MaxInfra {
		t.Errorf("%d runtime interruptions recorded, want %d", n, pipeline.MaxInfra)
	}
	if n := count(recs, failed); n != 0 {
		t.Errorf("%d failure records, want 0", n)
	}
	if q := recs[len(recs)-1].Question.Text(); !strings.Contains(q, "Docker could not run") {
		t.Errorf("the question does not name docker: %s", q)
	}
}

// Docker failing a step before the agent starts counts as the runtime's too.
func TestE2EContainerFailureAtLaunchIsInterrupted(t *testing.T) {
	h := newHarness(t, 1, true)
	var broken atomic.Bool
	broken.Store(true)
	h.ws.failClone = func(string) error {
		if broken.Swap(false) {
			return fmt.Errorf("clone step: %w: exit status 125", pipeline.ErrInfra)
		}
		return nil
	}
	id := h.bead("Infra at launch", "j.txt", "j\n")
	h.until("handed over", 15, func() bool { return h.show(id).Stage() != beads.StageImplement })
	recs := h.records(id)
	if n := count(recs, func(r runrec.Doc) bool { return r.Mode == runrec.ModeInterrupted && r.Infra }); n != 1 {
		t.Errorf("%d runtime interruptions recorded, want 1", n)
	}
	if n := count(recs, failed); n != 0 {
		t.Errorf("%d failure records, want 0", n)
	}
}

// A bead a run discovered is filed once, even when a later round reports it
// again after it was renamed (factory-ygue).
func TestE2EDiscoveredRenamedNotFiledTwice(t *testing.T) {
	h := newHarness(t, 1, true)
	id := h.bead("Discovers", "d.txt", "d\n")
	found := contract.BeadSpec{Title: "Rename the helper", Type: "chore", Priority: 3, Description: "it says the wrong thing",
		Criteria: []string{"the helper is renamed"}}
	h.tweak = func(in contract.ImplementInput, _ agent.Spec, out *contract.Implement) {
		out.Discovered = []contract.BeadSpec{found}
		if in.Mode != "changes" {
			return
		}
		all, _ := h.bd.List(h.ctx, "open", "")
		for _, b := range all {
			if b.Title == found.Title {
				text := beads.Text{Title: "Rename the helper to what it does", Description: b.Description, Acceptance: b.AcceptanceCriteria,
					Design: b.Design, Priority: b.Priority}
				if err := h.bd.Update(h.ctx, b.ID, "eric", beads.Update{Text: &text}); err != nil {
					t.Error(err)
				}
			}
		}
	}
	h.verdict = func(in contract.ReviewInput, _ agent.Spec) contract.Review {
		if in.Round == 1 {
			rev := approve(in)
			rev.Verdict = "changes"
			rev.Changes = []contract.Change{{Kind: "tests", File: "d.txt", Problem: "untested", Fix: "test it"}}
			return rev
		}
		return approve(in)
	}
	h.until("merged", 30, h.closed(id))
	all, _ := h.bd.List(h.ctx, "open", "")
	var titles []string
	for _, b := range all {
		if strings.HasPrefix(b.Title, "Rename the helper") {
			if !b.Has(beadtype.SourceLabel(beadtype.FollowUp)) {
				t.Errorf("%s labels %v", b.ID, b.Labels)
			}
			titles = append(titles, b.Title)
		}
	}
	if !slices.Equal(titles, []string{"Rename the helper to what it does"}) {
		t.Errorf("discovered beads %q, want only the renamed one", titles)
	}
}

// On reshape the dispatcher strips stage, refined and approved:<risk> in one
// guarded write, comments the reason and logs bead.reshaped, putting the bead
// back in Shaping; a second reshape puts it in Needs you naming both reasons.
// A reshape takes off the stages the bead carries when the run ends, also
// one a hand edit added while the run held the claim, so it goes back to
// Shaping and not on into delivery.
func TestE2EReshapeTakesOffAStageAddedDuringTheRun(t *testing.T) {
	h := newHarness(t, 1, false)
	id := h.bead("Stale spec", "s.txt", "s\n", beads.Ready, pipeline.Refined)
	var ran atomic.Bool
	h.tweak = func(_ contract.ImplementInput, _ agent.Spec, out *contract.Implement) {
		if err := h.bd.Update(h.ctx, id, "eric", beads.Update{Add: []string{beads.StageCI}}); err != nil {
			t.Error(err)
		}
		out.Outcome, out.Tested = contract.Outcome{Kind: contract.OutcomeReshape, Reshape: "the spec is stale"}, ""
		ran.Store(true)
	}
	h.until("released", 20, func() bool {
		b := h.show(id)
		return ran.Load() && b.Assignee == "" && b.Status == beads.StatusOpen
	})
	b := h.show(id)
	if b.Has(beads.StageImplement) || b.Has(beads.StageCI) || b.Has(pipeline.Refined) {
		t.Errorf("labels after reshape = %v, want no stage and no refined", b.Labels)
	}
	s, _, err := pipeline.LoadState(b)
	if err != nil {
		t.Fatal(err)
	}
	if col := pipeline.Column(b, s, false, h.d.Now()); col != pipeline.ColShaping {
		t.Errorf("Column = %q, want %q", col, pipeline.ColShaping)
	}
}

// A reshape the move table refuses, here for a replan asked for during the
// run, goes to the lead with why, and the finished run lets go of the bead.
func TestE2EReshapeRefusedEscalates(t *testing.T) {
	h := newHarness(t, 1, false)
	id := h.bead("Stale spec", "s.txt", "s\n", pipeline.Refined)
	// The planner the replan starts leaves no result: this test is about
	// the run.
	implement := h.be.script
	h.be.script = func(s agent.Spec) script {
		if s.JSONSchema == PlanSchema {
			return func(context.Context, agent.Spec, <-chan struct{}) agentrun.Result { return agentrun.Result{} }
		}
		return implement(s)
	}
	var ran atomic.Bool
	h.tweak = func(_ contract.ImplementInput, _ agent.Spec, out *contract.Implement) {
		if err := h.bd.Update(h.ctx, id, "eric", beads.Update{Add: []string{beads.Replan}}); err != nil {
			t.Error(err)
		}
		out.Outcome, out.Tested = contract.Outcome{Kind: contract.OutcomeReshape, Reshape: "the spec is stale"}, ""
		ran.Store(true)
	}
	h.until("released", 20, func() bool {
		b := h.show(id)
		return ran.Load() && b.Assignee == ""
	})
	b := h.show(id)
	if b.Status != beads.StatusBlocked || !b.Has(beads.NeedsHuman) {
		t.Errorf("status %s, labels %v; want blocked with needs-human", b.Status, b.Labels)
	}
	s, _, err := pipeline.LoadState(b)
	if err != nil {
		t.Fatal(err)
	}
	if s.Question == nil || !strings.Contains(s.Question.Ask, "the spec is stale") || !strings.Contains(s.Question.Ask, "replanning") {
		t.Errorf("question = %+v, want the reason and the refusal", s.Question)
	}
}

func TestE2EReshapeBackToShapingAndSecondEscalates(t *testing.T) {
	h := newHarness(t, 1, false)
	id := h.bead("Stale spec", "s.txt", "s\n", beads.Ready, pipeline.Refined,
		beadtype.RiskLabel("security"), beadtype.ApprovedLabel("security"))
	const (
		firstReason  = "store/sqlite.go was replaced by store/jsonfile.go"
		secondReason = "JSONStore.Save now takes a context"
	)
	runs := 0
	h.tweak = func(_ contract.ImplementInput, _ agent.Spec, out *contract.Implement) {
		runs++
		out.Outcome.Kind, out.Tested = contract.OutcomeReshape, ""
		if runs == 1 {
			out.Outcome.Reshape = firstReason
		} else {
			out.Outcome.Reshape = secondReason
		}
	}
	h.until("back in Shaping", 20, func() bool {
		b := h.show(id)
		return b.Stage() == "" && b.Assignee == "" && b.Status == beads.StatusOpen
	})
	b := h.show(id)
	if b.Has(pipeline.Refined) || b.Has(beadtype.ApprovedLabel("security")) {
		t.Errorf("labels after reshape = %v, want refined and approved:security removed", b.Labels)
	}
	if !b.Has(beadtype.RiskLabel("security")) {
		t.Errorf("labels after reshape = %v, want risk:security kept", b.Labels)
	}
	s, ok, err := pipeline.LoadState(b)
	if !ok || err != nil {
		t.Fatalf("LoadState: %v %v", ok, err)
	}
	if col := pipeline.Column(b, s, false, h.d.Now()); col != pipeline.ColShaping {
		t.Errorf("Column = %q, want %q", col, pipeline.ColShaping)
	}
	comments, err := h.bd.Comments(h.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(comments, func(c beads.Note) bool { return strings.Contains(c.Text, firstReason) }) {
		t.Errorf("comments lack reshape reason %q: %+v", firstReason, comments)
	}
	evs, err := events.Read(events.Path(h.repo))
	if err != nil {
		t.Fatal(err)
	}
	if n := count(evs, func(e events.Event) bool {
		return e.Event == events.BeadReshaped && e.Bead == id && strings.Contains(e.Detail, firstReason)
	}); n != 1 {
		t.Errorf("%d bead.reshaped events with reason, want 1", n)
	}
	if len(h.gh.prs) != 0 {
		t.Errorf("opened %d PRs on reshape, want 0", len(h.gh.prs))
	}
	if h.ws.exists(beadWS(h.r, id)) {
		t.Errorf("workspace kept after reshape, want removed")
	}
	h.stateIsRecords(id)

	// Re-queue as if refinement shaped it again: a second reshape must ask
	// the lead naming both reasons instead of looping back to Shaping.
	if err := h.bd.Update(h.ctx, id, "eric", beads.Update{Add: []string{beads.StageImplement, pipeline.Refined}}); err != nil {
		t.Fatal(err)
	}
	h.until("second reshape escalates", 20, func() bool { return h.show(id).Has(beads.NeedsHuman) })
	b = h.show(id)
	s, _, err = pipeline.LoadState(b)
	if err != nil {
		t.Fatal(err)
	}
	if col := pipeline.Column(b, s, false, h.d.Now()); col != pipeline.ColNeedsYou {
		t.Errorf("Column after second reshape = %q, want %q", col, pipeline.ColNeedsYou)
	}
	if s.Question == nil || !strings.Contains(s.Question.Ask, firstReason) || !strings.Contains(s.Question.Ask, secondReason) {
		t.Errorf("second reshape question = %+v, want both %q and %q", s.Question, firstReason, secondReason)
	}
	if len(h.gh.prs) != 0 {
		t.Errorf("opened %d PRs after second reshape, want 0", len(h.gh.prs))
	}
	h.stateIsRecords(id)
}

// On already-done the dispatcher closes the bead with the evidence in its
// close reason and opens no PR.
func TestE2EAlreadyDoneClosesWithoutPR(t *testing.T) {
	h := newHarness(t, 1, false)
	id := h.bead("Already on main", "a.txt", "a\n")
	const evidence = "cli/flags.go:12 already parses --limit"
	h.tweak = func(_ contract.ImplementInput, _ agent.Spec, out *contract.Implement) {
		out.Outcome.Kind, out.Outcome.AlreadyDone, out.Tested = contract.OutcomeAlreadyDone, evidence, ""
	}
	h.until("closed as already done", 20, h.closed(id))
	b := h.show(id)
	if !strings.Contains(b.CloseReason, evidence) {
		t.Errorf("CloseReason = %q, want %q", b.CloseReason, evidence)
	}
	if len(h.gh.prs) != 0 {
		t.Errorf("opened %d PRs on already-done, want 0", len(h.gh.prs))
	}
	if h.ws.exists(beadWS(h.r, id)) {
		t.Errorf("workspace kept after already-done, want removed")
	}
	evs, err := events.Read(events.Path(h.repo))
	if err != nil {
		t.Fatal(err)
	}
	if n := count(evs, func(e events.Event) bool {
		return e.Event == events.BeadClosed && e.Bead == id && e.Detail == pipeline.ClosedAlreadyDone
	}); n != 1 {
		t.Errorf("%d bead.closed (already done) events, want 1", n)
	}
	h.stateIsRecords(id)
}

// On cannot-reproduce the dispatcher closes the bug with what was tried in
// its close reason and opens no PR.
func TestE2ECannotReproduceClosesWithoutPR(t *testing.T) {
	h := newHarness(t, 1, false)
	id := h.beadOf("bug", "List ignores --limit", "a.txt", "a\n")
	const tried = "ran the steps on main: list --limit 5 prints 5 rows"
	h.tweak = func(_ contract.ImplementInput, _ agent.Spec, out *contract.Implement) {
		out.Outcome.Kind, out.Outcome.CannotReproduce, out.Tested = contract.OutcomeCannotReproduce, tried, ""
	}
	h.until("closed as cannot reproduce", 20, h.closed(id))
	b := h.show(id)
	if b.CloseReason != pipeline.CannotReproduceReason(tried) {
		t.Errorf("CloseReason = %q, want %q", b.CloseReason, pipeline.CannotReproduceReason(tried))
	}
	if len(h.gh.prs) != 0 {
		t.Errorf("opened %d PRs on cannot-reproduce, want 0", len(h.gh.prs))
	}
	if h.ws.exists(beadWS(h.r, id)) {
		t.Errorf("workspace kept after cannot-reproduce, want removed")
	}
	evs, err := events.Read(events.Path(h.repo))
	if err != nil {
		t.Fatal(err)
	}
	if n := count(evs, func(e events.Event) bool {
		return e.Event == events.BeadClosed && e.Bead == id && e.Detail == pipeline.ClosedCannotReproduce
	}); n != 1 {
		t.Errorf("%d bead.closed (cannot reproduce) events, want 1", n)
	}
	h.stateIsRecords(id)
}

// setImplement gives the repo's runs the implement models m.
func (h *harness) setImplement(m config.ModelList) {
	c := *h.r.Config()
	c.Models.Implement = m
	h.r.SetConfig(&c)
}

// While the tick's fetch fails, the merge line saved before stands: its
// rows and time stay as they were, so the board shows it ageing.
func TestE2EFailedFetchKeepsMergeLine(t *testing.T) {
	h := newHarness(t, 1, true)
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	before := pipeline.LineSnapshot{V: pipeline.LineVersion, Time: at,
		Line: []pipeline.LineRow{{ID: "x-1", PR: 3, Next: pipeline.StepMerge}}, Outside: []pipeline.LineRow{}}
	if err := saveLine(h.repo, before); err != nil {
		t.Fatal(err)
	}
	restore := h.breakFetch()
	h.tick()
	got := loadLine(h.repo)
	if got == nil || !got.Same(before) || !got.Time.Equal(at) {
		t.Fatalf("merge line after a failed fetch = %+v, want %+v", got, before)
	}
	restore()
	h.tick()
	if got := loadLine(h.repo); got == nil || got.Same(before) {
		t.Fatalf("merge line after a good fetch = %+v, want the line seen now", got)
	}
}
