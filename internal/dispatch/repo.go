package dispatch

import (
	"context"
	"path/filepath"
	"sync"
	"sync/atomic"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/github"
	"github.com/ericschaal/factory/internal/gitx"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
)

// GitHub is what the dispatcher needs from GitHub. *github.Client implements
// it; tests use a fake.
type GitHub interface {
	PR(ctx context.Context, ref string) (*github.PR, error)
	FindPR(ctx context.Context, branch string) (*github.PR, error)
	Merge(ctx context.Context, number int, method, head string) error
	UpdateBranch(ctx context.Context, number int) error
	EmptyCommit(ctx context.Context, branch, head, message string) (string, error)
	ClosePR(ctx context.Context, number int, comment string) error
	RerunFailed(ctx context.Context, runID int64) error
	DefaultBranch(ctx context.Context) (string, error)
	BranchRules(ctx context.Context, branch string) (*github.Rules, error)
	Review(ctx context.Context, number int, body string) error
	ReviewBodies(ctx context.Context, number int) ([]string, error)
	CreatePR(ctx context.Context, branch, base, title, body string) (*github.PR, error)
	EditBody(ctx context.Context, number int, body string) error
	Comment(ctx context.Context, number int, body string) error
	CommentBodies(ctx context.Context, number int) ([]string, error)
	FailedLog(ctx context.Context, runID int64, lines int) (string, error)
	Checks(ctx context.Context, ref string) (*github.Commit, error)
}

type beadStore interface {
	BlockOn(ctx context.Context, actor, id string, deps []string) error
	Blocks(ctx context.Context, id string) ([]beads.Bead, error)
	Children(ctx context.Context, id string) ([]beads.Bead, error)
	Claim(ctx context.Context, id, actor string) error
	CloseWithResult(ctx context.Context, id, actor, reason string) (*beads.Bead, error)
	Comment(ctx context.Context, id, actor, text string) error
	Comments(ctx context.Context, id string) ([]beads.Note, error)
	Deps(ctx context.Context, id string) ([]beads.Dep, error)
	File(ctx context.Context, actor string, spec beads.Spec) (string, error)
	Heartbeat(ctx context.Context, id, actor string) error
	KVGet(ctx context.Context, key string) (string, bool, error)
	KVSet(ctx context.Context, key, value string) error
	Lint(ctx context.Context, id string) string
	List(ctx context.Context, status, label string) ([]beads.Bead, error)
	ListByIDs(ctx context.Context, ids ...string) ([]beads.Bead, error)
	ListFull(ctx context.Context, status, label string) ([]beads.Bead, error)
	Ready(ctx context.Context, anyLabel []string) ([]beads.Bead, error)
	Show(ctx context.Context, id string) (*beads.Bead, error)
	Unblock(ctx context.Context, actor, id, dependsOn string) error
	Update(ctx context.Context, id, actor string, u beads.Update) error
}

// Repo is one registered repo.
type Repo struct {
	Name      string
	Path      string
	BD        beadStore
	GH        GitHub
	Git       *gitx.Repo
	Log       *events.Log
	PluginDir string
	// Mirror is the repo's bare mirror, the clone runs start from
	// (gitx.Repo.SyncMirror).
	Mirror string

	// The dispatcher pins this for the lifetime of a repo’s running jobs.
	tartImage string

	// cfg is the repo's config, swapped when the config file changes.
	cfg atomic.Pointer[config.Repo]
	// facts are what GitHub says of the default branch, read at start and
	// after a refused merge.
	facts atomic.Pointer[Facts]
	usage atomic.Pointer[boardUsage]

	// mainHead is main's head sha and when this process first saw it, read
	// by the tick and the lead's merge list (mainChecks). It is not kept
	// across restarts: after one, the age counts from the restart, so red
	// PRs wait at most pipeline.MainChecksAfter longer, the safe direction.
	mainMu   sync.Mutex
	mainHead pipeline.MainHead

	// Only the tick uses these logs. A rerun has a new job URL even
	// when GitHub reuses the workflow run ID.
	failedLogs map[string]string
	// Tick retries just the failed writes. Startup also covers a crash
	// between bd close and cleanup.
	pendingCleanup map[string]struct{}

	// logf hears of history writes that failed, for recordEvent; New sets it
	// to the dispatcher's log. The fallback is never standard output: the
	// planner's MCP server speaks its protocol there.
	logf func(string, ...any)

	// onRecord, when set (tests), hears every record committed to a bead.
	onRecord func(id string, d runrec.Doc)
	// onAnswerWritten, when set (tests), runs once an answer has reopened
	// bead id, before its comment is written.
	onAnswerWritten func(id string)
}

// NewRepo is the repo at path, named after its directory, with its clients.
func NewRepo(path string, cfg *config.Repo) *Repo {
	name := filepath.Base(path)
	r := &Repo{Name: name, Path: path,
		BD: &beads.Client{Dir: path}, GH: &github.Client{Dir: path},
		Git: &gitx.Repo{Dir: path}, Log: events.Open(path, name)}
	r.SetConfig(cfg)
	return r
}

// Config is the repo's config as it is now.
func (r *Repo) Config() *config.Repo { return r.cfg.Load() }

// SetConfig replaces the repo's config.
func (r *Repo) SetConfig(c *config.Repo) { r.cfg.Store(c) }

// Facts are what GitHub says of a repo: its default branch and that
// branch's rules.
type Facts struct {
	Branch string
	Rules  github.Rules
}

// Branch is the repo's default branch, where PRs go and merge; "" until
// LoadRules has read it.
func (r *Repo) Branch() string {
	if f := r.facts.Load(); f != nil {
		return f.Branch
	}
	return ""
}

// RequiredChecks are the checks the default branch's rules require; none
// means every check on the PR.
func (r *Repo) RequiredChecks() []string {
	if f := r.facts.Load(); f != nil {
		return f.Rules.RequiredChecks
	}
	return nil
}

// SetFacts sets what GitHub says of the repo, for tests and LoadRules.
func (r *Repo) SetFacts(f Facts) { r.facts.Store(&f) }

// LoadRules reads the repo's default branch and its rules from GitHub. On an
// error the facts read before stay in force.
func (r *Repo) LoadRules(ctx context.Context) error {
	branch, err := r.GH.DefaultBranch(ctx)
	if err != nil {
		return err
	}
	rules, err := r.GH.BranchRules(ctx, branch)
	if err != nil {
		return err
	}
	r.SetFacts(Facts{Branch: branch, Rules: *rules})
	return nil
}

func (r *Repo) policy(autoMerge bool) pipeline.Policy {
	p := pipeline.Policy{
		Models:        r.Config().Models,
		DefaultBranch: r.Branch(),
		AutoMerge:     autoMerge,
		StuckAfter:    StuckAfter,
	}
	if f := r.facts.Load(); f != nil {
		p.MergeQueue = f.Rules.MergeQueue
		p.MergeMethods = f.Rules.MergeMethods
	}
	return p
}

// controlKey identifies a checkout in the control file by its path, cleaned
// so two spellings of one checkout are one request.
func controlKey(r *Repo) string { return filepath.Clean(r.Path) }
