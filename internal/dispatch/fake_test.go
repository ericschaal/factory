package dispatch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/github"
	"github.com/ericschaal/factory/internal/notify"
)

// ---- fake GitHub, backed by a real bare remote ----

type fakePR struct {
	number      int
	branch      string
	state       string
	merged      string
	reviews     []string
	comments    []string
	title, body string
}

type fakeGitHub struct {
	t        *testing.T
	remote   string // bare repo
	mu       sync.Mutex
	prs      []*fakePR
	rules    github.Rules
	ci       func(head string, attempt int) string // "pass", "fail", "cancelled", "pending", "waiting", "none"
	attempt  map[string]int                        // reruns per head
	refused  map[string]bool                       // merge methods GitHub refuses despite the rules
	mainRed  bool                                  // check "test" fails at main's head
	mainRun  bool                                  // check "test" still runs at main's head
	mainErr  string                                // Checks fails with this, when set
	mainOld  time.Duration                         // main's head was committed this long ago
	reads    int                                   // Checks calls
	queued   bool                                  // Merge accepts without merging, as a merge queue does
	queues   int                                   // merges accepted while queued
	mergeErr string                                // Merge fails with this, when set
	rulesErr string                                // DefaultBranch fails with this, when set
	// lint adds check "lint", in a second workflow run that ends as "test"
	// does and whose rerun GitHub refuses.
	lint bool
	// updateErr, when set, makes UpdateBranch fail with it; updates counts
	// the calls. emptyErr / emptyCommits do the same for EmptyCommit.
	updateErr    string
	updates      int
	emptyErr     string
	emptyCommits int
	// closeErr, when set, makes ClosePR fail with it; closeMerges makes the
	// PR merge just before ClosePR reaches it.
	closeErr    string
	closeMerges bool
	// prErr, when set, makes reading the PR with this url fail, with
	// prErrText when set; findErr makes FindPR fail.
	prErr     string
	prErrText string
	findErr   string
}

func (g *fakeGitHub) git(args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = g.remote
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func (g *fakeGitHub) url(n int) string { return fmt.Sprintf("https://github.com/o/r/pull/%d", n) }

func (g *fakeGitHub) find(ref string) *fakePR {
	ref = strings.TrimPrefix(ref, "https://github.com/o/r/pull/")
	for _, p := range g.prs {
		if strconv.Itoa(p.number) == ref || p.branch == ref {
			return p
		}
	}
	return nil
}

// open is called by the fake implement-bead run.
func (g *fakeGitHub) open(branch string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if p := g.find(branch); p != nil && p.state == "OPEN" {
		return
	}
	g.prs = append(g.prs, &fakePR{number: len(g.prs) + 1, branch: branch, state: "OPEN"})
}

func (g *fakeGitHub) view(p *fakePR) (*github.PR, error) {
	pr := &github.PR{Number: p.number, URL: g.url(p.number), Title: p.title, Body: p.body, State: p.state, HeadRefName: p.branch, BaseRefName: "main"}
	if p.state == "MERGED" {
		pr.MergeCommit = &struct {
			Oid string `json:"oid"`
		}{p.merged}
		return pr, nil
	}
	head, err := g.git("rev-parse", "refs/heads/"+p.branch)
	if err != nil && p.state == "CLOSED" {
		// GitHub still shows a closed PR whose branch was deleted.
		return pr, nil
	}
	if err != nil {
		return nil, err
	}
	pr.HeadRefOid = head
	pr.Mergeable = "MERGEABLE"
	if _, err := g.git("merge-tree", "--write-tree", "main", head); err != nil {
		pr.Mergeable = "CONFLICTING"
	}
	state := "pass"
	if g.ci != nil {
		state = g.ci(head, g.attempt[head])
	}
	c := github.Check{Typename: "CheckRun", Name: "test", Status: "COMPLETED", Conclusion: "SUCCESS",
		DetailsURL: fmt.Sprintf("https://github.com/o/r/actions/runs/%d/job/%d", 1000+p.number, g.attempt[head]+1)}
	switch state {
	case "fail":
		c.Conclusion = "FAILURE"
	case "cancelled":
		c.Conclusion = "CANCELLED"
	case "pending":
		c.Status, c.Conclusion = "IN_PROGRESS", ""
	case "waiting": // its job waits for approval of an environment deployment
		c.Status, c.Conclusion = "WAITING", ""
	case "none": // GitHub dropped the event that starts CI
		return pr, nil
	}
	pr.Checks = []github.Check{c}
	if g.lint {
		l := c
		l.Name, l.DetailsURL = "lint", fmt.Sprintf("https://github.com/o/r/actions/runs/%d/job/1", 2000+p.number)
		pr.Checks = append(pr.Checks, l)
	}
	return pr, nil
}

func (g *fakeGitHub) PR(_ context.Context, ref string) (*github.PR, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	p := g.find(ref)
	if p == nil {
		return nil, fmt.Errorf("no PR %s", ref)
	}
	if g.url(p.number) == g.prErr {
		if g.prErrText != "" {
			return nil, fmt.Errorf("read %s: %s", ref, g.prErrText)
		}
		return nil, fmt.Errorf("read %s: broken", ref)
	}
	return g.view(p)
}

func (g *fakeGitHub) FindPR(_ context.Context, branch string) (*github.PR, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.findErr != "" {
		return nil, fmt.Errorf("%s", g.findErr)
	}
	if p := g.find(branch); p != nil {
		return g.view(p)
	}
	return nil, nil
}

func (g *fakeGitHub) Merge(_ context.Context, n int, method, head string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.mergeErr != "" {
		return fmt.Errorf("%s", g.mergeErr)
	}
	p := g.find(strconv.Itoa(n))
	if p == nil || p.state != "OPEN" {
		return fmt.Errorf("PR %d is not open", n)
	}
	ok := false
	for _, m := range g.rules.MergeMethods {
		ok = ok || m == method
	}
	if !ok || g.refused[method] {
		return fmt.Errorf("GraphQL: %s merges are not allowed on this repository (mergePullRequest): merge method not allowed", method)
	}
	cur, _ := g.git("rev-parse", "refs/heads/"+p.branch)
	if cur != head {
		return fmt.Errorf("Head branch was modified. Review and try the merge again.") //nolint:revive // GitHub's wording, which the client classifies
	}
	if g.queued {
		g.queues++
		return nil
	}
	if g.rules.Strict {
		if _, err := g.git("merge-base", "--is-ancestor", "main", head); err != nil {
			return fmt.Errorf("Base branch was modified. Review and try the merge again.") //nolint:revive // GitHub's wording, as the fake GitHub answers
		}
	}
	tree, err := g.git("merge-tree", "--write-tree", "main", head)
	if err != nil {
		return fmt.Errorf("merge conflict")
	}
	sha, err := g.git("commit-tree", strings.Split(tree, "\n")[0], "-p", "main", "-p", head, "-m", fmt.Sprintf("Merge pull request #%d", n))
	if err != nil {
		return err
	}
	if _, err := g.git("update-ref", "refs/heads/main", sha); err != nil {
		return err
	}
	p.state, p.merged = "MERGED", sha
	return nil
}

func (g *fakeGitHub) UpdateBranch(_ context.Context, n int) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.updates++
	if g.updateErr != "" {
		return fmt.Errorf("%s", g.updateErr)
	}
	p := g.find(strconv.Itoa(n))
	head, _ := g.git("rev-parse", "refs/heads/"+p.branch)
	tree, err := g.git("merge-tree", "--write-tree", head, "main")
	if err != nil {
		return fmt.Errorf("GraphQL: merge conflict between base and head (updatePullRequestBranch)")
	}
	sha, err := g.git("commit-tree", strings.Split(tree, "\n")[0], "-p", head, "-p", "main", "-m", "Merge branch 'main'")
	if err != nil {
		return err
	}
	_, err = g.git("update-ref", "refs/heads/"+p.branch, sha)
	return err
}

func (g *fakeGitHub) EmptyCommit(_ context.Context, branch, head, message string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.emptyCommits++
	if g.emptyErr != "" {
		return "", fmt.Errorf("%s", g.emptyErr)
	}
	cur, err := g.git("rev-parse", "refs/heads/"+branch)
	if err != nil {
		return "", err
	}
	if cur != head {
		return "", fmt.Errorf("gh: Update is not a fast forward (HTTP 422)")
	}
	tree, err := g.git("rev-parse", head+"^{tree}")
	if err != nil {
		return "", err
	}
	sha, err := g.git("commit-tree", tree, "-p", head, "-m", message)
	if err != nil {
		return "", err
	}
	if _, err := g.git("update-ref", "refs/heads/"+branch, sha, head); err != nil {
		return "", err
	}
	return sha, nil
}

func (g *fakeGitHub) ClosePR(_ context.Context, n int, comment string) error {
	g.mu.Lock()
	merges := g.closeMerges
	g.mu.Unlock()
	if merges {
		g.mergeByHand(g.t, n)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closeErr != "" {
		return fmt.Errorf("%s", g.closeErr)
	}
	p := g.find(strconv.Itoa(n))
	if p == nil || p.state != "OPEN" {
		return fmt.Errorf("PR %d is not open", n)
	}
	p.state = "CLOSED"
	p.comments = append(p.comments, comment)
	return nil
}

func (g *fakeGitHub) RerunFailed(_ context.Context, runID int64) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, p := range g.prs {
		if int64(1000+p.number) == runID {
			head, _ := g.git("rev-parse", "refs/heads/"+p.branch)
			if g.attempt == nil {
				g.attempt = map[string]int{}
			}
			g.attempt[head]++
			return nil
		}
	}
	return fmt.Errorf("workflow run %d: the workflow is disabled", runID)
}

func (g *fakeGitHub) Review(_ context.Context, n int, body string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	p := g.find(strconv.Itoa(n))
	if p == nil {
		return fmt.Errorf("no PR %d", n)
	}
	p.reviews = append(p.reviews, body)
	return nil
}

func (g *fakeGitHub) ReviewBodies(_ context.Context, n int) ([]string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	p := g.find(strconv.Itoa(n))
	if p == nil {
		return nil, fmt.Errorf("no PR %d", n)
	}
	return append([]string(nil), p.reviews...), nil
}

func (g *fakeGitHub) CreatePR(_ context.Context, branch, _, title, body string) (*github.PR, error) {
	g.open(branch)
	g.mu.Lock()
	p := g.find(branch)
	p.title, p.body = title, body
	g.mu.Unlock()
	return g.PR(context.Background(), branch)
}

func (g *fakeGitHub) EditBody(_ context.Context, n int, body string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	p := g.find(strconv.Itoa(n))
	if p == nil {
		return fmt.Errorf("no PR %d", n)
	}
	p.body = body
	return nil
}

func (g *fakeGitHub) Comment(_ context.Context, n int, body string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	p := g.find(strconv.Itoa(n))
	if p == nil {
		return fmt.Errorf("no PR %d", n)
	}
	p.comments = append(p.comments, body)
	return nil
}

func (g *fakeGitHub) CommentBodies(_ context.Context, n int) ([]string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	p := g.find(strconv.Itoa(n))
	if p == nil {
		return nil, fmt.Errorf("no PR %d", n)
	}
	return append([]string(nil), p.comments...), nil
}

func (g *fakeGitHub) FailedLog(context.Context, int64, int) (string, error) {
	return "--- FAIL: TestSomething", nil
}

func (g *fakeGitHub) Checks(_ context.Context, ref string) (*github.Commit, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.reads++
	if g.mainErr != "" {
		return nil, fmt.Errorf("%s", g.mainErr)
	}
	sha, err := g.git("rev-parse", "refs/heads/"+ref)
	if err != nil {
		return nil, err
	}
	c := github.Check{Typename: "CheckRun", Name: "test", Status: "COMPLETED", Conclusion: "SUCCESS",
		DetailsURL: "https://github.com/o/r/actions/runs/1/job/1"}
	if g.mainRed {
		c.Conclusion = "FAILURE"
	}
	if g.mainRun {
		c.Status, c.Conclusion = "IN_PROGRESS", ""
	}
	return &github.Commit{Oid: sha, CommittedAt: time.Now().Add(-g.mainOld), Checks: []github.Check{c}}, nil
}

func (g *fakeGitHub) DefaultBranch(context.Context) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.rulesErr != "" {
		return "", errors.New(g.rulesErr)
	}
	return "main", nil
}

func (g *fakeGitHub) BranchRules(context.Context, string) (*github.Rules, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	r := g.rules
	return &r, nil
}

// mergeByHand merges a PR the way the lead would on GitHub.
func (g *fakeGitHub) mergeByHand(t *testing.T, n int) {
	t.Helper()
	head, _ := g.git("rev-parse", "refs/heads/"+g.find(strconv.Itoa(n)).branch)
	strict := g.rules.Strict
	g.rules.Strict = false
	defer func() { g.rules.Strict = strict }()
	if err := g.Merge(context.Background(), n, g.rules.MergeMethods[0], head); err != nil {
		t.Fatal(err)
	}
}

// ---- fake agent backend: plays the skills with real bd and git ----

type script func(ctx context.Context, s agent.Spec, killed <-chan struct{}) agentrun.Result

type fakeBackend struct {
	mu     sync.Mutex
	script func(s agent.Spec) script
	// refine plays a refinement round, unrecorded in specs and runs; nil
	// hands it to script. The harness sets one that changes nothing, so a
	// test that is not about refinement need not script or count it.
	refine script
	specs  []agent.Spec
	runs   []*fakeRun
	parsed []string // the logs Parse read
	ask    func(context.Context, agent.Query) (string, error)
	probe  func(ctx context.Context, model string) error
	probes []string // the models Probe was asked about
	// probeDirs are the probes' workspaces, each as the probe saw it: its
	// folder, which existed then, or "" for none.
	probeDirs []string
}

type fakeRun struct {
	done   chan struct{}
	res    agentrun.Result
	killed chan struct{}
	once   sync.Once
	kills  atomic.Int32 // Kill calls
}

func (f *fakeBackend) Start(ctx context.Context, s agent.Spec) (agent.Run, error) {
	if f.refine != nil && s.JSONSchema == RefineSchema {
		r := &fakeRun{done: make(chan struct{}), killed: make(chan struct{})}
		go func() {
			defer close(r.done)
			r.res = f.refine(ctx, s, r.killed)
			r.res.SessionID = "session-refine"
		}()
		return r, nil
	}
	f.mu.Lock()
	f.specs = append(f.specs, s)
	// Like the Claude adapter, a new run gets its session here.
	session := s.SessionID
	if !s.Resume {
		session = fmt.Sprintf("session-%d", len(f.specs))
	}
	f.mu.Unlock()
	r := &fakeRun{done: make(chan struct{}), killed: make(chan struct{})}
	f.mu.Lock()
	f.runs = append(f.runs, r)
	f.mu.Unlock()
	// In a workspace the agent keeps its sessions there, as Claude Code does
	// in the run volume: a resume in a new workspace finds none.
	if dir := fakeSessions(s.Dir); dir != "" {
		mark := filepath.Join(dir, session)
		if _, err := os.Stat(mark); s.Resume && err != nil {
			close(r.done)
			r.res = agentrun.Result{SessionID: session, Err: agentrun.ErrSessionNotFound}
			return r, nil
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(mark, nil, 0o644); err != nil {
			return nil, err
		}
	}
	// Scripts run on this goroutine, not the test's, so they are not marked
	// t.Helper: a helper's failure would be reported at the next line.
	// t.Fatal there ends the goroutine with runtime.Goexit, so done is closed
	// in a defer or Wait and Kill would block forever.
	go func() {
		defer close(r.done)
		r.res = f.script(s)(ctx, s, r.killed)
		if r.res.SessionID == "" {
			r.res.SessionID = session
		}
	}()
	return r, nil
}

func (f *fakeBackend) Parse(logPath string, now time.Time) agentrun.Result {
	f.mu.Lock()
	f.parsed = append(f.parsed, logPath)
	f.mu.Unlock()
	return (&agent.Claude{}).Parse(logPath, now)
}

func (f *fakeBackend) Ask(ctx context.Context, q agent.Query) (string, error) {
	if f.ask != nil {
		return f.ask(ctx, q)
	}
	return "## Shipped\nNone.", nil
}

// Probe fails unless probe is set: a failed probe leaves every limit alone.
func (f *fakeBackend) Probe(ctx context.Context, s agent.Spec) error {
	model := s.Model
	dir := ""
	if _, err := os.Stat(filepath.Dir(s.Dir)); s.Dir != "" && err == nil {
		dir = filepath.Dir(s.Dir)
	}
	f.mu.Lock()
	f.probes = append(f.probes, model)
	f.probeDirs = append(f.probeDirs, dir)
	probe := f.probe
	f.mu.Unlock()
	if probe == nil {
		return errors.New("no probe")
	}
	return probe(ctx, model)
}

func (r *fakeRun) Wait() agentrun.Result { <-r.done; return r.res }
func (r *fakeRun) PID() int              { return 0 }
func (r *fakeRun) Kill() {
	r.kills.Add(1)
	r.once.Do(func() { close(r.killed) })
	<-r.done
}

// TestFakeRunEndsOnGoexit: a script that fails its test with t.Fatal exits
// its goroutine through runtime.Goexit; Wait and Kill must still return.
func TestFakeRunEndsOnGoexit(t *testing.T) {
	for name, end := range map[string]func(agent.Run){
		"wait": func(r agent.Run) { r.Wait() },
		"kill": func(r agent.Run) { r.Kill() },
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakeBackend{script: func(agent.Spec) script {
				return func(context.Context, agent.Spec, <-chan struct{}) agentrun.Result {
					runtime.Goexit()
					return agentrun.Result{}
				}
			}}
			r, err := f.Start(context.Background(), agent.Spec{})
			if err != nil {
				t.Fatal(err)
			}
			ended := make(chan struct{})
			go func() { end(r); close(ended) }()
			select {
			case <-ended:
			case <-time.After(5 * time.Second):
				t.Fatalf("%s still blocked after the script's Goexit", name)
			}
		})
	}
}

// ---- fake notifier ----

type fakeNotifier struct {
	mu   sync.Mutex
	sent []notify.Message
	// fail, when set, is asked before each send: its error fails the send,
	// which is then not in sent.
	fail func(notify.Message) error
}

func (n *fakeNotifier) Send(_ context.Context, m notify.Message) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.fail != nil {
		if err := n.fail(m); err != nil {
			return err
		}
	}
	n.sent = append(n.sent, m)
	return nil
}

// failWith makes every later send fail with err; nil makes them work again.
func (n *fakeNotifier) failWith(err error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.fail = nil
	if err != nil {
		n.fail = func(notify.Message) error { return err }
	}
}

func (n *fakeNotifier) Replies(ctx context.Context) <-chan notify.Reply {
	return notify.Noop{}.Replies(ctx)
}

func (n *fakeNotifier) messages() []notify.Message {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.sent)
}

func (n *fakeNotifier) texts() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	var s []string
	for _, m := range n.sent {
		s = append(s, m.Text)
	}
	return strings.Join(s, "\n---\n")
}

func (n *fakeNotifier) hasButton(label string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, m := range n.sent {
		for _, o := range m.Options {
			if o.Label == label {
				return true
			}
		}
	}
	return false
}

// ---- helpers ----

func run(t *testing.T, dir string, name string, args ...string) string {
	t.Helper()
	return runEnv(t, dir, nil, name, args...)
}

// runEnv is run with env added to the test's environment.
func runEnv(t *testing.T, dir string, env []string, name string, args ...string) string {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	if env != nil {
		cmd.Env = append(os.Environ(), env...)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// testRepo gives r the config c, the default models when c is nil, and the
// facts of a default branch main with no rules.
func testRepo(r *Repo, c *config.Repo) *Repo {
	if c == nil {
		c = &config.Repo{Models: config.DefaultModels()}
	}
	r.SetConfig(c)
	r.SetFacts(Facts{Branch: "main"})
	return r
}

// defaultRepo is the config of a repo with the default models.
func defaultRepo() *config.Repo {
	return &config.Repo{Models: config.DefaultModels(), Test: "make check"}
}
