// Package github reads PRs, checks and branch rules, and merges, through the
// gh CLI. Branch rules alone are read with go-gh's REST client.
package github

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cli/go-gh/v2/pkg/api"

	"github.com/ericschaal/factory/internal/github/ghtype"
	"github.com/ericschaal/factory/internal/sh"
)

// The PR and check data lives in ghtype, which starts no processes; these
// names keep the package's callers unchanged.
type (
	PR       = ghtype.PR
	Check    = ghtype.Check
	CheckKey = ghtype.CheckKey
	CI       = ghtype.CI
	Issue    = ghtype.Issue
)

const (
	PROpen               = ghtype.PROpen
	PRMerged             = ghtype.PRMerged
	PRClosed             = ghtype.PRClosed
	MergeableConflicting = ghtype.MergeableConflicting
	CIPass               = ghtype.CIPass
	CIFail               = ghtype.CIFail
	CIPending            = ghtype.CIPending
)

// Evaluate is ghtype.Evaluate.
func Evaluate(checks []Check, required []string) CI { return ghtype.Evaluate(checks, required) }

// Client runs gh in one repo's checkout. gh resolves the repo and the login.
type Client struct {
	Dir string

	bin       string            // default "gh"; tests point it at a fake
	transport http.RoundTripper // BranchRules' REST calls; tests point it at a local server
}

func (c *Client) gh(ctx context.Context, stdin []byte, args ...string) ([]byte, error) {
	bin := c.bin
	if bin == "" {
		bin = "gh"
	}
	return sh.Run(ctx, c.Dir, stdin, bin, args...)
}

// ghJSON runs gh and decodes its JSON output into v.
func (c *Client) ghJSON(ctx context.Context, v any, args ...string) error {
	out, err := c.gh(ctx, nil, args...)
	if err != nil {
		return err
	}
	return json.Unmarshal(out, v)
}

const prFields = "number,url,title,body,state,headRefName,headRefOid,baseRefName,mergeable,mergeStateStatus,mergeCommit,statusCheckRollup"

// PR reads one PR by number, URL or branch. A branch gives its open PR, else
// its newest.
func (c *Client) PR(ctx context.Context, ref string) (*PR, error) {
	var p PR
	if err := c.ghJSON(ctx, &p, "pr", "view", ref, "--json", prFields); err != nil {
		return nil, err
	}
	return &p, nil
}

// FindPR returns the newest PR whose head is branch, or nil.
func (c *Client) FindPR(ctx context.Context, branch string) (*PR, error) {
	var ps []struct{ Number int }
	if err := c.ghJSON(ctx, &ps, "pr", "list", "--head", branch, "--state", "all", "--json", "number", "--limit", "5"); err != nil {
		return nil, err
	}
	if len(ps) == 0 {
		return nil, nil
	}
	newest := slices.MaxFunc(ps, func(a, b struct{ Number int }) int { return cmp.Compare(a.Number, b.Number) })
	return c.PR(ctx, strconv.Itoa(newest.Number))
}

// Commit is a commit and the checks reported on it.
type Commit struct {
	Oid         string
	CommittedAt time.Time
	Checks      []Check
}

// commitChecksQuery reads a ref's commit and its check rollup, in the same
// shape as a PR's statusCheckRollup.
const commitChecksQuery = `query($owner: String!, $name: String!, $ref: String!) {
  repository(owner: $owner, name: $name) {
    object(expression: $ref) {
      ... on Commit {
        oid
        committedDate
        statusCheckRollup {
          contexts(first: 100) {
            nodes {
              __typename
              ... on CheckRun { name status conclusion detailsUrl checkSuite { workflowRun { workflow { name } } } }
              ... on StatusContext { context state targetUrl }
            }
          }
        }
      }
    }
  }
}`

// checkNode is a rollup node as GraphQL returns it: a CheckRun's workflow
// name is nested, where gh pr view flattens it into workflowName.
type checkNode struct {
	Check
	CheckSuite *struct {
		WorkflowRun *struct {
			Workflow struct {
				Name string `json:"name"`
			} `json:"workflow"`
		} `json:"workflowRun"`
	} `json:"checkSuite"`
}

// Checks reads the commit at ref (a branch name) and its checks, in one
// call. gh fills in the checkout's owner and repo.
func (c *Client) Checks(ctx context.Context, ref string) (*Commit, error) {
	var out struct {
		Data struct {
			Repository struct {
				Object *struct {
					Oid               string    `json:"oid"`
					CommittedDate     time.Time `json:"committedDate"`
					StatusCheckRollup *struct {
						Contexts struct {
							Nodes []checkNode `json:"nodes"`
						} `json:"contexts"`
					} `json:"statusCheckRollup"`
				} `json:"object"`
			} `json:"repository"`
		} `json:"data"`
	}
	if err := c.ghJSON(ctx, &out, "api", "graphql", "-F", "owner={owner}", "-F", "name={repo}", "-f", "ref="+ref, "-f", "query="+commitChecksQuery); err != nil {
		return nil, err
	}
	o := out.Data.Repository.Object
	if o == nil || o.Oid == "" {
		return nil, fmt.Errorf("github: no commit at %s", ref)
	}
	cm := &Commit{Oid: o.Oid, CommittedAt: o.CommittedDate}
	if o.StatusCheckRollup != nil {
		for _, n := range o.StatusCheckRollup.Contexts.Nodes {
			c := n.Check
			if s := n.CheckSuite; s != nil && s.WorkflowRun != nil {
				c.WorkflowName = s.WorkflowRun.Workflow.Name
			}
			cm.Checks = append(cm.Checks, c)
		}
	}
	return cm, nil
}

// Merge merges the PR with method, only if its head is still head. On a
// branch with a merge queue, gh adds the PR to the queue instead, and leaves
// a PR already in it there.
func (c *Client) Merge(ctx context.Context, number int, method, head string) error {
	_, err := c.gh(ctx, nil, "pr", "merge", strconv.Itoa(number), "--"+method, "--match-head-commit", head)
	return err
}

// transientRE matches gh's words for a request GitHub never answered, or
// failed on its side.
var transientRE = regexp.MustCompile(`error connecting to|dial tcp|no such host|connection refused|connection reset|` +
	`i/o timeout|tls handshake timeout|timeout awaiting response headers|client\.timeout exceeded|unexpected eof|` +
	`network is unreachable|something went wrong while executing your query|` +
	`\bhttp 5\d\d\b|\b5\d\d (?:internal server error|bad gateway|service unavailable|gateway timeout)\b`)

// Transient reports whether err, from a gh command, says nothing about the
// request: gh never ran to an answer (killed at the timeout, or not
// started), the network failed, or GitHub failed on its side (a 5xx). Any
// other error is GitHub's answer.
func Transient(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return true
	}
	var se *sh.Error
	if errors.As(err, &se) && se.Code == -1 {
		return true
	}
	return transientRE.MatchString(strings.ToLower(err.Error()))
}

// Review posts a comment review. The reviewer may share the author's GitHub
// account, and GitHub refuses an approval of one's own PR, so the verdict is
// in the body, not the review state.
func (c *Client) Review(ctx context.Context, number int, body string) error {
	_, err := c.gh(ctx, []byte(body), "pr", "review", strconv.Itoa(number), "--comment", "--body-file", "-")
	return err
}

// CreatePR opens a PR from branch into base and returns it.
func (c *Client) CreatePR(ctx context.Context, branch, base, title, body string) (*PR, error) {
	out, err := c.gh(ctx, []byte(body), "pr", "create", "--head", branch, "--base", base, "--title", title, "--body-file", "-")
	if err != nil {
		return nil, err
	}
	// gh prints the new PR's URL last.
	f := strings.Fields(string(out))
	if len(f) == 0 {
		return nil, fmt.Errorf("github: gh pr create printed no URL")
	}
	return c.PR(ctx, f[len(f)-1])
}

// EditBody replaces a PR's body.
func (c *Client) EditBody(ctx context.Context, number int, body string) error {
	_, err := c.gh(ctx, []byte(body), "pr", "edit", strconv.Itoa(number), "--body-file", "-")
	return err
}

// Comment posts a PR comment.
func (c *Client) Comment(ctx context.Context, number int, body string) error {
	_, err := c.gh(ctx, []byte(body), "pr", "comment", strconv.Itoa(number), "--body-file", "-")
	return err
}

// Issues lists the issues on repo ("owner/name") that this account opened
// with label, open and closed, newest first, with their comments. Anyone may
// label an issue on a public repo, so only the account's own count.
func (c *Client) Issues(ctx context.Context, repo, label string) ([]Issue, error) {
	var out []Issue
	err := c.ghJSON(ctx, &out, "issue", "list", "-R", repo, "--label", label, "--author", "@me",
		"--state", "all", "--limit", "100", "--json", "number,title,body,state,url,closedAt,author,comments")
	return out, err
}

// PRSummary is a PR as a list shows it.
type PRSummary struct {
	Number      int    `json:"number"`
	Title       string `json:"title"`
	State       string `json:"state"`
	HeadRefName string `json:"headRefName"`
	URL         string `json:"url"`
}

// PRList lists this repo's PRs in state (open, closed, merged or all), newest
// first, at most limit.
func (c *Client) PRList(ctx context.Context, state string, limit int) ([]PRSummary, error) {
	var out []PRSummary
	err := c.ghJSON(ctx, &out, "pr", "list", "--state", state, "--limit", strconv.Itoa(limit),
		"--json", "number,title,state,headRefName,url")
	return out, err
}

// PRDiff is a PR's diff.
func (c *Client) PRDiff(ctx context.Context, number int) (string, error) {
	out, err := c.gh(ctx, nil, "pr", "diff", strconv.Itoa(number))
	return string(out), err
}

// IssueList lists this repo's issues in state (open, closed or all), newest
// first, at most limit, without their comments.
func (c *Client) IssueList(ctx context.Context, state string, limit int) ([]Issue, error) {
	var out []Issue
	err := c.ghJSON(ctx, &out, "issue", "list", "--state", state, "--limit", strconv.Itoa(limit),
		"--json", "number,title,state,url,author")
	return out, err
}

// IssueView reads one of this repo's issues with its comments.
func (c *Client) IssueView(ctx context.Context, number int) (*Issue, error) {
	var out Issue
	if err := c.ghJSON(ctx, &out, "issue", "view", strconv.Itoa(number),
		"--json", "number,title,body,state,url,closedAt,author,comments"); err != nil {
		return nil, err
	}
	return &out, nil
}

// EnsureLabel creates label on repo, or updates it if it exists.
func (c *Client) EnsureLabel(ctx context.Context, repo, label, description string) error {
	_, err := c.gh(ctx, nil, "label", "create", label, "-R", repo, "--force", "--description", description)
	return err
}

// CreateIssue opens an issue on repo with label and returns its URL.
func (c *Client) CreateIssue(ctx context.Context, repo, label, title, body string) (string, error) {
	out, err := c.gh(ctx, []byte(body), "issue", "create", "-R", repo, "--label", label, "--title", title, "--body-file", "-")
	return lastField(out, "issue create", err)
}

// CommentIssue comments on an issue of repo and returns the comment's URL.
func (c *Client) CommentIssue(ctx context.Context, repo string, number int, body string) (string, error) {
	out, err := c.gh(ctx, []byte(body), "issue", "comment", strconv.Itoa(number), "-R", repo, "--body-file", "-")
	return lastField(out, "issue comment", err)
}

// lastField is the URL gh prints last.
func lastField(out []byte, cmd string, err error) (string, error) {
	if err != nil {
		return "", err
	}
	f := strings.Fields(string(out))
	if len(f) == 0 {
		return "", fmt.Errorf("github: gh %s printed no URL", cmd)
	}
	return f[len(f)-1], nil
}

// bodies returns the bodies of a PR's comments or reviews (field), oldest
// first.
func (c *Client) bodies(ctx context.Context, number int, field string) ([]string, error) {
	var out map[string][]struct {
		Body string `json:"body"`
	}
	if err := c.ghJSON(ctx, &out, "pr", "view", strconv.Itoa(number), "--json", field); err != nil {
		return nil, err
	}
	var bs []string
	for _, x := range out[field] {
		bs = append(bs, x.Body)
	}
	return bs, nil
}

// CommentBodies returns the bodies of all of a PR's comments, oldest first.
func (c *Client) CommentBodies(ctx context.Context, number int) ([]string, error) {
	return c.bodies(ctx, number, "comments")
}

// ReviewBodies returns the bodies of all of a PR's reviews, oldest first.
func (c *Client) ReviewBodies(ctx context.Context, number int) ([]string, error) {
	return c.bodies(ctx, number, "reviews")
}

// FailedLog returns the end of each failed job's log in a workflow run: the
// lines of its failed steps.
func (c *Client) FailedLog(ctx context.Context, runID int64, lines int) (string, error) {
	out, err := c.gh(ctx, nil, "run", "view", strconv.FormatInt(runID, 10), "--log-failed")
	if err != nil {
		return "", err
	}
	// Each line is "job<TAB>step<TAB>text".
	var jobs []string
	logs := map[string][]string{}
	for _, l := range strings.Split(strings.TrimRight(string(out), "\n"), "\n") {
		f := strings.SplitN(l, "\t", 3)
		if len(f) < 3 {
			continue
		}
		if _, ok := logs[f[0]]; !ok {
			jobs = append(jobs, f[0])
		}
		logs[f[0]] = append(logs[f[0]], f[2])
	}
	var parts []string
	for _, j := range jobs {
		all := logs[j]
		if len(all) > lines {
			all = all[len(all)-lines:]
		}
		parts = append(parts, "== "+j+"\n"+strings.Join(all, "\n"))
	}
	return strings.Join(parts, "\n\n"), nil
}

// RerunFailed reruns the failed and cancelled jobs of a completed workflow run.
func (c *Client) RerunFailed(ctx context.Context, runID int64) error {
	_, err := c.gh(ctx, nil, "run", "rerun", strconv.FormatInt(runID, 10), "--failed")
	return err
}

// ClosePR comments on an open PR, then closes it.
func (c *Client) ClosePR(ctx context.Context, number int, comment string) error {
	_, err := c.gh(ctx, nil, "pr", "close", strconv.Itoa(number), "--comment", comment)
	return err
}

// UpdateBranch merges the base branch into the PR branch on GitHub (no force
// push). A branch already up to date is not an error. gh's refusal on a
// conflict says "conflicts".
func (c *Client) UpdateBranch(ctx context.Context, number int) error {
	_, err := c.gh(ctx, nil, "pr", "update-branch", strconv.Itoa(number))
	return err
}

// EmptyCommit creates a commit with head's tree and head as its only parent,
// then moves branch to it without force so a head that moved in between fails
// instead of losing work. It returns the new commit's sha.
func (c *Client) EmptyCommit(ctx context.Context, branch, head, message string) (string, error) {
	if branch == "" || head == "" || message == "" {
		return "", fmt.Errorf("github: empty commit needs branch, head and message")
	}
	var parent struct {
		Tree struct {
			SHA string `json:"sha"`
		} `json:"tree"`
	}
	if err := c.ghJSON(ctx, &parent, "api", "repos/{owner}/{repo}/git/commits/"+url.PathEscape(head)); err != nil {
		return "", err
	}
	if parent.Tree.SHA == "" {
		return "", fmt.Errorf("github: commit %s has no tree", head)
	}
	var created struct {
		SHA string `json:"sha"`
	}
	if err := c.ghJSON(ctx, &created, "api", "-X", "POST", "repos/{owner}/{repo}/git/commits",
		"-f", "message="+message, "-f", "tree="+parent.Tree.SHA, "-f", "parents[]="+head); err != nil {
		return "", err
	}
	if created.SHA == "" {
		return "", fmt.Errorf("github: create commit returned no sha")
	}
	if _, err := c.gh(ctx, nil, "api", "-X", "PATCH", "repos/{owner}/{repo}/git/refs/heads/"+escapeRefPath(branch),
		"-f", "sha="+created.SHA, "-F", "force=false"); err != nil {
		return "", err
	}
	return created.SHA, nil
}

// escapeRefPath escapes each segment of a git branch name while keeping the
// slashes between them, as GitHub's git/refs endpoint expects.
func escapeRefPath(branch string) string {
	parts := strings.Split(branch, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return strings.Join(parts, "/")
}

// Slug returns owner/name of the checkout's GitHub repo, as gh resolves it.
func (c *Client) Slug(ctx context.Context) (string, error) {
	out, err := c.gh(ctx, nil, "repo", "view", "--json", "nameWithOwner", "--jq", ".nameWithOwner")
	return strings.TrimSpace(string(out)), err
}

// DefaultBranch returns the repo's default branch from GitHub.
func (c *Client) DefaultBranch(ctx context.Context) (string, error) {
	out, err := c.gh(ctx, nil, "repo", "view", "--json", "defaultBranchRef", "--jq", ".defaultBranchRef.name")
	return strings.TrimSpace(string(out)), err
}

// isNotFound reports whether err is GitHub answering 404.
func isNotFound(err error) bool {
	var he *api.HTTPError
	return errors.As(err, &he) && he.StatusCode == http.StatusNotFound
}

// Rules is what a branch accepts, read from repo settings, rulesets and
// classic branch protection together.
type Rules struct {
	MergeMethods   []string // in preference order: squash, merge, rebase
	RequiredChecks []string
	// Strict: a PR must be up to date with the branch before it merges.
	Strict     bool
	MergeQueue bool
}

// AllMethods is the order merge methods are listed in.
var AllMethods = []string{"squash", "merge", "rebase"}

// BranchRules reads the merge methods and required checks branch accepts.
//
// It calls the REST API through go-gh rather than gh api: a branch with no
// classic protection answers 404, which only a typed error tells apart from a
// real failure.
func (c *Client) BranchRules(ctx context.Context, branch string) (*Rules, error) {
	slug, err := c.Slug(ctx)
	if err != nil {
		return nil, err
	}
	opts := api.ClientOptions{Timeout: sh.Timeout} // bounded, as gh is by sh.Run
	if c.transport != nil {
		opts.Transport, opts.AuthToken = c.transport, "test"
	}
	rest, err := api.NewRESTClient(opts)
	if err != nil {
		return nil, err
	}
	get := func(path string, v any) error {
		return rest.DoWithContext(ctx, http.MethodGet, "repos/"+slug+path, nil, v)
	}

	var settings struct {
		Squash bool `json:"allow_squash_merge"`
		Merge  bool `json:"allow_merge_commit"`
		Rebase bool `json:"allow_rebase_merge"`
	}
	if err := get("", &settings); err != nil {
		return nil, err
	}
	acc := ruleSet{
		allowed: map[string]bool{"squash": settings.Squash, "merge": settings.Merge, "rebase": settings.Rebase},
		checks:  map[string]bool{},
	}

	var rules []rulesetRule
	if err := get("/rules/branches/"+url.PathEscape(branch), &rules); err != nil {
		return nil, err
	}
	for _, rule := range rules {
		acc.applyRule(rule)
	}

	// 404 means the branch has no classic protection.
	var p protection
	if err := get("/branches/"+url.PathEscape(branch)+"/protection", &p); err != nil && !isNotFound(err) {
		return nil, err
	}
	acc.applyProtection(p)
	return acc.rules(), nil
}

// rulesetRule is one rule of the rulesets that apply to a branch.
type rulesetRule struct {
	Type       string          `json:"type"`
	Parameters json.RawMessage `json:"parameters"`
}

// protection is a branch's classic protection.
type protection struct {
	Linear *struct {
		Enabled bool `json:"enabled"`
	} `json:"required_linear_history"`
	Status *struct {
		Strict   bool     `json:"strict"`
		Contexts []string `json:"contexts"`
		Checks   []struct {
			Context string `json:"context"`
		} `json:"checks"`
	} `json:"required_status_checks"`
}

// ruleSet gathers what a branch accepts from each place GitHub keeps it.
type ruleSet struct {
	allowed    map[string]bool // merge method → still allowed
	checks     map[string]bool // the required checks
	strict     bool
	mergeQueue bool
}

func (a *ruleSet) applyRule(rule rulesetRule) {
	switch rule.Type {
	case "pull_request":
		var p struct {
			Allowed []string `json:"allowed_merge_methods"`
		}
		_ = json.Unmarshal(rule.Parameters, &p)
		if len(p.Allowed) == 0 {
			return
		}
		for m := range a.allowed {
			a.allowed[m] = a.allowed[m] && slices.Contains(p.Allowed, m)
		}
	case "required_linear_history":
		a.allowed["merge"] = false
	case "required_status_checks":
		var p struct {
			Strict bool `json:"strict_required_status_checks_policy"`
			Checks []struct {
				Context string `json:"context"`
			} `json:"required_status_checks"`
		}
		_ = json.Unmarshal(rule.Parameters, &p)
		a.strict = a.strict || p.Strict
		for _, ch := range p.Checks {
			a.checks[ch.Context] = true
		}
	case "merge_queue":
		a.mergeQueue = true
	}
}

func (a *ruleSet) applyProtection(p protection) {
	if p.Linear != nil && p.Linear.Enabled {
		a.allowed["merge"] = false
	}
	if p.Status == nil {
		return
	}
	a.strict = a.strict || p.Status.Strict
	for _, ctx := range p.Status.Contexts {
		a.checks[ctx] = true
	}
	for _, ch := range p.Status.Checks {
		a.checks[ch.Context] = true
	}
}

func (a *ruleSet) rules() *Rules {
	r := &Rules{Strict: a.strict, MergeQueue: a.mergeQueue, RequiredChecks: slices.Sorted(maps.Keys(a.checks))}
	for _, m := range AllMethods {
		if a.allowed[m] {
			r.MergeMethods = append(r.MergeMethods, m)
		}
	}
	return r
}

// RecentCheckNames returns the check names seen on recent merged PRs, for repos
// with no required checks in their rules.
func (c *Client) RecentCheckNames(ctx context.Context) ([]string, error) {
	var ps []PR
	if err := c.ghJSON(ctx, &ps, "pr", "list", "--state", "merged", "--limit", "5", "--json", "statusCheckRollup"); err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var names []string
	for _, p := range ps {
		for _, ch := range p.Checks {
			if n := ch.Label(); n != "" && !seen[n] {
				seen[n] = true
				names = append(names, n)
			}
		}
	}
	slices.Sort(names)
	return names, nil
}
