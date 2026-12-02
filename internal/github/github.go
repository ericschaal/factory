// Package github reads PRs, checks and branch rules, and merges, through
// GitHub's REST and GraphQL APIs (github.com/cli/go-gh/v2).
package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/cli/go-gh/v2/pkg/api"
	"github.com/cli/go-gh/v2/pkg/repository"

	"github.com/ericschaal/factory/internal/sh"
)

// PR is the part of a pull request the factory reads.
type PR struct {
	Number           int    `json:"number"`
	URL              string `json:"url"`
	Title            string `json:"title"`
	Body             string `json:"body"`
	State            string `json:"state"` // OPEN, CLOSED, MERGED
	HeadRefName      string `json:"headRefName"`
	HeadRefOid       string `json:"headRefOid"`
	BaseRefName      string `json:"baseRefName"`
	Mergeable        string `json:"mergeable"`        // MERGEABLE, CONFLICTING, UNKNOWN
	MergeStateStatus string `json:"mergeStateStatus"` // BEHIND, BLOCKED, CLEAN, DIRTY, ...
	MergeCommit      *struct {
		Oid string `json:"oid"`
	} `json:"mergeCommit"`
	Checks []Check `json:"statusCheckRollup"`
}

// Check is one entry of statusCheckRollup: a CheckRun or a StatusContext.
type Check struct {
	Typename   string `json:"__typename"`
	Name       string `json:"name"`
	Context    string `json:"context"`
	Status     string `json:"status"`     // CheckRun: QUEUED, IN_PROGRESS, COMPLETED
	Conclusion string `json:"conclusion"` // CheckRun: SUCCESS, FAILURE, ...
	State      string `json:"state"`      // StatusContext: SUCCESS, PENDING, FAILURE, ERROR
	DetailsURL string `json:"detailsUrl"`
	TargetURL  string `json:"targetUrl"`
}

// Label returns the check's name.
func (c Check) Label() string {
	if c.Name != "" {
		return c.Name
	}
	return c.Context
}

// Link returns the check's URL.
func (c Check) Link() string {
	if c.DetailsURL != "" {
		return c.DetailsURL
	}
	return c.TargetURL
}

// result is "pass", "fail" or "pending".
func (c Check) result() string {
	if c.Typename == "StatusContext" || (c.Status == "" && c.State != "") {
		switch c.State {
		case "SUCCESS":
			return "pass"
		case "FAILURE", "ERROR":
			return "fail"
		}
		return "pending"
	}
	if c.Status != "COMPLETED" {
		return "pending"
	}
	switch c.Conclusion {
	case "SUCCESS", "NEUTRAL", "SKIPPED":
		return "pass"
	}
	return "fail"
}

// CI is the verdict over a PR's checks on its current head.
type CI struct {
	State  string  // "pass", "fail" or "pending"
	Failed []Check // the failing checks
}

// Evaluate judges checks against the required names. With no required names,
// every reported check must pass. No checks at all is pending, never green:
// CI may not have reported yet.
func Evaluate(checks []Check, required []string) CI {
	latest := map[string]Check{}
	var order []string
	for _, c := range checks {
		if _, seen := latest[c.Label()]; !seen {
			order = append(order, c.Label())
		}
		latest[c.Label()] = c // a re-run comes later in the rollup
	}
	names := required
	if len(names) == 0 {
		names = order
	}
	if len(names) == 0 {
		return CI{State: "pending"}
	}
	ci := CI{State: "pass"}
	for _, n := range names {
		c, ok := latest[n]
		if !ok {
			if ci.State == "pass" {
				ci.State = "pending"
			}
			continue
		}
		switch c.result() {
		case "fail":
			ci.Failed = append(ci.Failed, c)
		case "pending":
			if ci.State == "pass" {
				ci.State = "pending"
			}
		}
	}
	// A failure is judged only once nothing is pending: a failed job can be
	// rerun only after its workflow run completes.
	if len(ci.Failed) > 0 && ci.State == "pass" {
		ci.State = "fail"
	}
	return ci
}

// Infra reports whether a failed check stopped for a reason outside the code:
// cancelled (often a runner that never came), timed out, failed to start, or
// stale. Rerunning it is the fix.
func (c Check) Infra() bool {
	switch c.Conclusion {
	case "CANCELLED", "TIMED_OUT", "STARTUP_FAILURE", "STALE":
		return true
	}
	return false
}

var runIDRE = regexp.MustCompile(`/actions/runs/(\d+)`)

// RunID is the GitHub Actions workflow run of the check, 0 if it is not an
// Actions job (it cannot be rerun from here).
func (c Check) RunID() int64 {
	m := runIDRE.FindStringSubmatch(c.Link())
	if m == nil {
		return 0
	}
	n, _ := strconv.ParseInt(m[1], 10, 64)
	return n
}

// Client talks to the GitHub repo of one checkout (its origin remote) through
// go-gh's REST and GraphQL clients, with gh's own auth: GH_TOKEN, else gh's
// stored login (go-gh asks `gh auth token` for a login kept in the keychain).
type Client struct {
	Dir string

	// transport, if set, carries every request; tests point it at a local
	// server.
	transport http.RoundTripper

	mu   sync.Mutex
	repo repository.Repository
	rest *api.RESTClient
	gql  *api.GraphQLClient
}

// connect reads the origin remote and builds the API clients. It keeps them
// only once that succeeds, so a failure (no remote yet, no login) is retried
// on the next call.
func (c *Client) connect(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.gql != nil {
		return nil
	}
	out, err := sh.Run(ctx, c.Dir, nil, "git", "remote", "get-url", "origin")
	if err != nil {
		return fmt.Errorf("github: read origin remote: %w", err)
	}
	repo, err := repository.Parse(strings.TrimSpace(string(out)))
	if err != nil {
		return fmt.Errorf("github: origin remote: %w", err)
	}
	// Every call is bounded, as the gh commands were by sh.Run.
	opts := api.ClientOptions{Host: repo.Host, Timeout: sh.Timeout}
	if c.transport != nil {
		opts.Transport, opts.AuthToken = c.transport, "test"
	}
	rest, err := api.NewRESTClient(opts)
	if err != nil {
		return err
	}
	// gh asks for the merge-info preview so mergeStateStatus is filled in.
	opts.Headers = map[string]string{"Accept": "application/vnd.github.merge-info-preview+json"}
	gql, err := api.NewGraphQLClient(opts)
	if err != nil {
		return err
	}
	c.repo, c.rest, c.gql = repo, rest, gql
	return nil
}

func (c *Client) repoPath() string { return "repos/" + c.repo.Owner + "/" + c.repo.Name }

// send makes a REST call whose response body the factory does not read (it
// may be empty).
func (c *Client) send(ctx context.Context, method, path string, body any) error {
	if err := c.connect(ctx); err != nil {
		return err
	}
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		r = bytes.NewReader(b)
	}
	resp, err := c.rest.RequestWithContext(ctx, method, c.repoPath()+path, r)
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

// get reads a REST resource of the repo into v.
func (c *Client) get(ctx context.Context, path string, v any) error {
	if err := c.connect(ctx); err != nil {
		return err
	}
	return c.rest.DoWithContext(ctx, http.MethodGet, c.repoPath()+path, nil, v)
}

// query runs a GraphQL query against the repo ($owner and $name are set).
func (c *Client) query(ctx context.Context, q string, vars map[string]any, v any) error {
	if err := c.connect(ctx); err != nil {
		return err
	}
	all := map[string]any{"owner": c.repo.Owner, "name": c.repo.Name}
	for k, x := range vars {
		all[k] = x
	}
	return c.gql.DoWithContext(ctx, q, all, v)
}

// prFields is what PR reads: the fields gh pr view --json gave, with the
// head commit's check runs and status contexts (statusCheckRollup).
const prFields = `fragment pr on PullRequest {
  number url title body state headRefName headRefOid baseRefName mergeable mergeStateStatus
  mergeCommit { oid }
  commits(last: 1) { nodes { commit { statusCheckRollup {
    contexts(first: 100, after: $after) {
      pageInfo { hasNextPage endCursor }
      nodes {
        __typename
        ... on CheckRun { name status conclusion detailsUrl }
        ... on StatusContext { context state targetUrl }
      }
    }
  } } } }
}`

const prByNumber = `query($owner: String!, $name: String!, $number: Int!, $after: String) {
  repository(owner: $owner, name: $name) { pullRequest(number: $number) { ...pr } }
}
` + prFields

const prsByHead = `query($owner: String!, $name: String!, $head: String!, $after: String) {
  repository(owner: $owner, name: $name) {
    pullRequests(headRefName: $head, states: [OPEN, CLOSED, MERGED], first: 5, orderBy: {field: CREATED_AT, direction: DESC}) { nodes { ...pr } }
  }
}
` + prFields

// prNode is a pull request as prFields returns it.
type prNode struct {
	PR
	Commits struct {
		Nodes []struct {
			Commit struct {
				Rollup *struct {
					Contexts struct {
						PageInfo struct {
							HasNextPage bool   `json:"hasNextPage"`
							EndCursor   string `json:"endCursor"`
						} `json:"pageInfo"`
						Nodes []Check `json:"nodes"`
					} `json:"contexts"`
				} `json:"statusCheckRollup"`
			} `json:"commit"`
		} `json:"nodes"`
	} `json:"commits"`
}

// checks returns this page of the rollup and the cursor of the next, "" if
// it is the last.
func (n *prNode) checks() ([]Check, string) {
	if len(n.Commits.Nodes) == 0 || n.Commits.Nodes[0].Commit.Rollup == nil {
		return nil, ""
	}
	cs := n.Commits.Nodes[0].Commit.Rollup.Contexts
	if !cs.PageInfo.HasNextPage {
		return cs.Nodes, ""
	}
	return cs.Nodes, cs.PageInfo.EndCursor
}

// complete turns a node into a PR, reading the rest of its rollup in API
// order (a rerun comes later).
func (c *Client) complete(ctx context.Context, n *prNode) (*PR, error) {
	p := n.PR
	page, after := n.checks()
	p.Checks = page
	for after != "" {
		var out struct {
			Repository struct {
				PullRequest *prNode `json:"pullRequest"`
			} `json:"repository"`
		}
		if err := c.query(ctx, prByNumber, map[string]any{"number": p.Number, "after": after}, &out); err != nil {
			return nil, err
		}
		if out.Repository.PullRequest == nil {
			break
		}
		page, after = out.Repository.PullRequest.checks()
		p.Checks = append(p.Checks, page...)
	}
	return &p, nil
}

func (c *Client) byNumber(ctx context.Context, number int) (*PR, error) {
	var out struct {
		Repository struct {
			PullRequest *prNode `json:"pullRequest"`
		} `json:"repository"`
	}
	if err := c.query(ctx, prByNumber, map[string]any{"number": number}, &out); err != nil {
		return nil, err
	}
	if out.Repository.PullRequest == nil {
		return nil, fmt.Errorf("github: no pull request #%d in %s/%s", number, c.repo.Owner, c.repo.Name)
	}
	return c.complete(ctx, out.Repository.PullRequest)
}

// byHead returns the PRs whose head branch is branch, newest first.
func (c *Client) byHead(ctx context.Context, branch string) ([]*prNode, error) {
	var out struct {
		Repository struct {
			PullRequests struct {
				Nodes []*prNode `json:"nodes"`
			} `json:"pullRequests"`
		} `json:"repository"`
	}
	if err := c.query(ctx, prsByHead, map[string]any{"head": branch}, &out); err != nil {
		return nil, err
	}
	ns := out.Repository.PullRequests.Nodes
	sort.SliceStable(ns, func(i, j int) bool { return ns[i].Number > ns[j].Number })
	return ns, nil
}

var prURLRE = regexp.MustCompile(`/pull/(\d+)/?$`)

// PR reads one PR by number, URL or branch. A branch gives its open PR, else
// its newest.
func (c *Client) PR(ctx context.Context, ref string) (*PR, error) {
	if n, err := strconv.Atoi(ref); err == nil {
		return c.byNumber(ctx, n)
	}
	if m := prURLRE.FindStringSubmatch(ref); m != nil {
		n, _ := strconv.Atoi(m[1])
		return c.byNumber(ctx, n)
	}
	ns, err := c.byHead(ctx, ref)
	if err != nil {
		return nil, err
	}
	if len(ns) == 0 {
		return nil, fmt.Errorf("github: no pull requests found for branch %q", ref)
	}
	pick := ns[0]
	for _, n := range ns {
		if n.State == "OPEN" {
			pick = n
			break
		}
	}
	return c.complete(ctx, pick)
}

// FindPR returns the newest PR whose head is branch, or nil.
func (c *Client) FindPR(ctx context.Context, branch string) (*PR, error) {
	ns, err := c.byHead(ctx, branch)
	if err != nil || len(ns) == 0 {
		return nil, err
	}
	return c.complete(ctx, ns[0])
}

// Merge merges the PR with method, only if its head is still head. On a
// branch with a merge queue it does what gh pr merge does: it enables auto
// merge at that head, which adds the PR to the queue, and a PR already in the
// queue is left there.
func (c *Client) Merge(ctx context.Context, number int, method, head string) error {
	var out struct {
		Repository struct {
			PullRequest *struct {
				ID      string `json:"id"`
				Queue   bool   `json:"isMergeQueueEnabled"`
				InQueue bool   `json:"isInMergeQueue"`
			} `json:"pullRequest"`
		} `json:"repository"`
	}
	const q = `query($owner: String!, $name: String!, $number: Int!) {
  repository(owner: $owner, name: $name) { pullRequest(number: $number) { id isMergeQueueEnabled isInMergeQueue } }
}`
	if err := c.query(ctx, q, map[string]any{"number": number}, &out); err != nil {
		return err
	}
	pr := out.Repository.PullRequest
	if pr == nil {
		return fmt.Errorf("github: no pull request #%d in %s/%s", number, c.repo.Owner, c.repo.Name)
	}
	if pr.InQueue {
		return nil
	}
	if pr.Queue {
		const m = `mutation($id: ID!, $method: PullRequestMergeMethod!, $head: GitObjectID!) {
  enablePullRequestAutoMerge(input: {pullRequestId: $id, mergeMethod: $method, expectedHeadOid: $head}) { clientMutationId }
}`
		return c.query(ctx, m, map[string]any{"id": pr.ID, "method": strings.ToUpper(method), "head": head}, &struct{}{})
	}
	return c.send(ctx, http.MethodPut, "/pulls/"+strconv.Itoa(number)+"/merge",
		map[string]string{"merge_method": method, "sha": head})
}

// Review posts a comment review. The reviewer may share the author's GitHub
// account, and GitHub refuses an approval of one's own PR, so the verdict is
// in the body, not the review state.
func (c *Client) Review(ctx context.Context, number int, body string) error {
	return c.send(ctx, http.MethodPost, "/pulls/"+strconv.Itoa(number)+"/reviews",
		map[string]string{"body": body, "event": "COMMENT"})
}

// CreatePR opens a PR from branch into base and returns it.
func (c *Client) CreatePR(ctx context.Context, branch, base, title, body string) (*PR, error) {
	if err := c.connect(ctx); err != nil {
		return nil, err
	}
	b, err := json.Marshal(map[string]string{"head": branch, "base": base, "title": title, "body": body})
	if err != nil {
		return nil, err
	}
	var out struct {
		Number int `json:"number"`
	}
	if err := c.rest.DoWithContext(ctx, http.MethodPost, c.repoPath()+"/pulls", bytes.NewReader(b), &out); err != nil {
		return nil, err
	}
	return c.byNumber(ctx, out.Number)
}

// Comment posts a PR comment.
func (c *Client) Comment(ctx context.Context, number int, body string) error {
	return c.send(ctx, http.MethodPost, "/issues/"+strconv.Itoa(number)+"/comments", map[string]string{"body": body})
}

// CommentBodies returns the bodies of all of a PR's comments, oldest first.
func (c *Client) CommentBodies(ctx context.Context, number int) ([]string, error) {
	var bodies []string
	for page := 1; ; page++ {
		var out []struct {
			Body string `json:"body"`
		}
		if err := c.get(ctx, fmt.Sprintf("/issues/%d/comments?per_page=100&page=%d", number, page), &out); err != nil {
			return nil, err
		}
		for _, x := range out {
			bodies = append(bodies, x.Body)
		}
		if len(out) < 100 {
			return bodies, nil
		}
	}
}

// FailedLog returns the end of each failed job's log in a workflow run.
func (c *Client) FailedLog(ctx context.Context, runID int64, lines int) (string, error) {
	var jobs struct {
		Jobs []struct {
			ID         int64  `json:"id"`
			Name       string `json:"name"`
			Conclusion string `json:"conclusion"`
		} `json:"jobs"`
	}
	if err := c.get(ctx, "/actions/runs/"+strconv.FormatInt(runID, 10)+"/jobs?filter=latest&per_page=100", &jobs); err != nil {
		return "", err
	}
	var out []string
	for _, j := range jobs.Jobs {
		if j.Conclusion != "failure" {
			continue
		}
		resp, err := c.rest.RequestWithContext(ctx, http.MethodGet, c.repoPath()+"/actions/jobs/"+strconv.FormatInt(j.ID, 10)+"/logs", nil)
		if err != nil {
			return "", err
		}
		b, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			return "", err
		}
		all := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
		if len(all) > lines {
			all = all[len(all)-lines:]
		}
		out = append(out, "== "+j.Name+"\n"+strings.Join(all, "\n"))
	}
	return strings.Join(out, "\n\n"), nil
}

// ReviewBodies returns the bodies of all of a PR's reviews, oldest first.
func (c *Client) ReviewBodies(ctx context.Context, number int) ([]string, error) {
	const q = `query($owner: String!, $name: String!, $number: Int!, $after: String) {
  repository(owner: $owner, name: $name) { pullRequest(number: $number) {
    reviews(first: 100, after: $after) { pageInfo { hasNextPage endCursor } nodes { body } }
  } }
}`
	var bodies []string
	var after any // nil: the first page
	for {
		var out struct {
			Repository struct {
				PullRequest *struct {
					Reviews struct {
						PageInfo struct {
							HasNextPage bool   `json:"hasNextPage"`
							EndCursor   string `json:"endCursor"`
						} `json:"pageInfo"`
						Nodes []struct {
							Body string `json:"body"`
						} `json:"nodes"`
					} `json:"reviews"`
				} `json:"pullRequest"`
			} `json:"repository"`
		}
		if err := c.query(ctx, q, map[string]any{"number": number, "after": after}, &out); err != nil {
			return nil, err
		}
		pr := out.Repository.PullRequest
		if pr == nil {
			return nil, fmt.Errorf("github: no pull request #%d in %s/%s", number, c.repo.Owner, c.repo.Name)
		}
		for _, n := range pr.Reviews.Nodes {
			bodies = append(bodies, n.Body)
		}
		if !pr.Reviews.PageInfo.HasNextPage {
			return bodies, nil
		}
		after = pr.Reviews.PageInfo.EndCursor
	}
}

// RerunFailed reruns the failed and cancelled jobs of a completed workflow run.
func (c *Client) RerunFailed(ctx context.Context, runID int64) error {
	return c.send(ctx, http.MethodPost, "/actions/runs/"+strconv.FormatInt(runID, 10)+"/rerun-failed-jobs", nil)
}

// ClosePR comments on an open PR, then closes it.
func (c *Client) ClosePR(ctx context.Context, number int, comment string) error {
	n := strconv.Itoa(number)
	if err := c.send(ctx, http.MethodPost, "/issues/"+n+"/comments", map[string]string{"body": comment}); err != nil {
		return err
	}
	return c.send(ctx, http.MethodPatch, "/pulls/"+n, map[string]string{"state": "closed"})
}

// UpdateBranch merges the base branch into the PR branch on GitHub (no force
// push). A branch already up to date is not an error, as with gh. GitHub's
// refusal on a conflict says "merge conflict".
func (c *Client) UpdateBranch(ctx context.Context, number int) error {
	err := c.send(ctx, http.MethodPut, "/pulls/"+strconv.Itoa(number)+"/update-branch", nil)
	var he *api.HTTPError
	if errors.As(err, &he) && he.StatusCode == http.StatusUnprocessableEntity &&
		strings.Contains(strings.ToLower(he.Message), "no new commits") {
		return nil
	}
	return err
}

// Slug returns owner/name of the checkout's GitHub repo (its origin remote).
func (c *Client) Slug(ctx context.Context) (string, error) {
	if err := c.connect(ctx); err != nil {
		return "", err
	}
	return c.repo.Owner + "/" + c.repo.Name, nil
}

// DefaultBranch returns the repo's default branch from GitHub.
func (c *Client) DefaultBranch(ctx context.Context) (string, error) {
	var repo struct {
		DefaultBranch string `json:"default_branch"`
	}
	err := c.get(ctx, "", &repo)
	return repo.DefaultBranch, err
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
func (c *Client) BranchRules(ctx context.Context, branch string) (*Rules, error) {
	var settings struct {
		Squash bool `json:"allow_squash_merge"`
		Merge  bool `json:"allow_merge_commit"`
		Rebase bool `json:"allow_rebase_merge"`
	}
	if err := c.get(ctx, "", &settings); err != nil {
		return nil, err
	}
	allowed := map[string]bool{"squash": settings.Squash, "merge": settings.Merge, "rebase": settings.Rebase}

	var rules []struct {
		Type       string          `json:"type"`
		Parameters json.RawMessage `json:"parameters"`
	}
	if err := c.get(ctx, "/rules/branches/"+url.PathEscape(branch), &rules); err != nil {
		return nil, err
	}
	r := &Rules{}
	checks := map[string]bool{}
	for _, rule := range rules {
		switch rule.Type {
		case "pull_request":
			var p struct {
				Allowed []string `json:"allowed_merge_methods"`
			}
			_ = json.Unmarshal(rule.Parameters, &p)
			if len(p.Allowed) > 0 {
				ok := map[string]bool{}
				for _, m := range p.Allowed {
					ok[m] = true
				}
				for m := range allowed {
					allowed[m] = allowed[m] && ok[m]
				}
			}
		case "required_linear_history":
			allowed["merge"] = false
		case "required_status_checks":
			var p struct {
				Strict bool `json:"strict_required_status_checks_policy"`
				Checks []struct {
					Context string `json:"context"`
				} `json:"required_status_checks"`
			}
			_ = json.Unmarshal(rule.Parameters, &p)
			r.Strict = r.Strict || p.Strict
			for _, ch := range p.Checks {
				checks[ch.Context] = true
			}
		case "merge_queue":
			r.MergeQueue = true
		}
	}

	// Classic branch protection. 404 means the branch has none.
	var p struct {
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
	if err := c.get(ctx, "/branches/"+url.PathEscape(branch)+"/protection", &p); err != nil && !isNotFound(err) {
		return nil, err
	}
	if p.Linear != nil && p.Linear.Enabled {
		allowed["merge"] = false
	}
	if p.Status != nil {
		r.Strict = r.Strict || p.Status.Strict
		for _, ctx := range p.Status.Contexts {
			checks[ctx] = true
		}
		for _, ch := range p.Status.Checks {
			checks[ch.Context] = true
		}
	}

	for _, m := range AllMethods {
		if allowed[m] {
			r.MergeMethods = append(r.MergeMethods, m)
		}
	}
	for ch := range checks {
		r.RequiredChecks = append(r.RequiredChecks, ch)
	}
	sort.Strings(r.RequiredChecks)
	return r, nil
}

// RecentCheckNames returns the check names seen on recent merged PRs, for repos
// with no required checks in their rules.
func (c *Client) RecentCheckNames(ctx context.Context) ([]string, error) {
	const q = `query($owner: String!, $name: String!, $after: String) {
  repository(owner: $owner, name: $name) {
    pullRequests(states: [MERGED], first: 5, orderBy: {field: CREATED_AT, direction: DESC}) { nodes { ...pr } }
  }
}
` + prFields
	var out struct {
		Repository struct {
			PullRequests struct {
				Nodes []*prNode `json:"nodes"`
			} `json:"pullRequests"`
		} `json:"repository"`
	}
	if err := c.query(ctx, q, nil, &out); err != nil {
		return nil, err
	}
	var ps []*PR
	for _, n := range out.Repository.PullRequests.Nodes {
		p, err := c.complete(ctx, n)
		if err != nil {
			return nil, err
		}
		ps = append(ps, p)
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
	sort.Strings(names)
	return names, nil
}

// Describe returns "#N" for logs.
func (p *PR) Describe() string { return fmt.Sprintf("#%d", p.Number) }

// Missing returns the required check names that have not reported on the
// head. With no required names, a head with no checks at all is "(any check)".
func Missing(checks []Check, required []string) []string {
	if len(required) == 0 {
		if len(checks) == 0 {
			return []string{"(any check)"}
		}
		return nil
	}
	seen := map[string]bool{}
	for _, c := range checks {
		seen[c.Label()] = true
	}
	var out []string
	for _, n := range required {
		if !seen[n] {
			out = append(out, n)
		}
	}
	return out
}
