// Package github reads PRs, checks and branch rules, and merges, through gh.
package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/ericschaal/factory/internal/sh"
)

// PR is the part of `gh pr view --json` the factory reads.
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

// Client runs gh in one repo's checkout.
type Client struct {
	Dir string
	Bin string // default "gh"
}

func (c *Client) gh(ctx context.Context, args ...string) ([]byte, error) {
	bin := c.Bin
	if bin == "" {
		bin = "gh"
	}
	return sh.Run(ctx, c.Dir, nil, bin, args...)
}

const prFields = "number,url,title,body,state,headRefName,headRefOid,baseRefName,mergeable,mergeStateStatus,mergeCommit,statusCheckRollup"

// PR reads one PR by number, URL or branch.
func (c *Client) PR(ctx context.Context, ref string) (*PR, error) {
	out, err := c.gh(ctx, "pr", "view", ref, "--json", prFields)
	if err != nil {
		return nil, err
	}
	var p PR
	if err := json.Unmarshal(out, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

// Review posts a comment review. The reviewer may share the author's GitHub
// account, and GitHub refuses an approval of one's own PR, so the verdict is
// in the body, not the review state.
func (c *Client) Review(ctx context.Context, number int, body string) error {
	bin := c.Bin
	if bin == "" {
		bin = "gh"
	}
	_, err := sh.Run(ctx, c.Dir, []byte(body), bin, "pr", "review", strconv.Itoa(number), "--comment", "--body-file", "-")
	return err
}

// CreatePR opens a PR from branch into base and returns it.
func (c *Client) CreatePR(ctx context.Context, branch, base, title, body string) (*PR, error) {
	bin := c.Bin
	if bin == "" {
		bin = "gh"
	}
	if _, err := sh.Run(ctx, c.Dir, []byte(body), bin, "pr", "create", "--head", branch, "--base", base, "--title", title, "--body-file", "-"); err != nil {
		return nil, err
	}
	return c.PR(ctx, branch)
}

// Comment posts a PR comment.
func (c *Client) Comment(ctx context.Context, number int, body string) error {
	bin := c.Bin
	if bin == "" {
		bin = "gh"
	}
	_, err := sh.Run(ctx, c.Dir, []byte(body), bin, "pr", "comment", strconv.Itoa(number), "--body-file", "-")
	return err
}

// CommentBodies returns the bodies of a PR's comments.
func (c *Client) CommentBodies(ctx context.Context, number int) ([]string, error) {
	out, err := c.gh(ctx, "pr", "view", strconv.Itoa(number), "--json", "comments", "--jq", "[.comments[].body]")
	if err != nil {
		return nil, err
	}
	var bodies []string
	return bodies, json.Unmarshal(out, &bodies)
}

// FailedLog returns the end of the failed jobs' log of a workflow run.
func (c *Client) FailedLog(ctx context.Context, runID int64, lines int) (string, error) {
	out, err := c.gh(ctx, "run", "view", strconv.FormatInt(runID, 10), "--log-failed")
	if err != nil {
		return "", err
	}
	all := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
	if len(all) > lines {
		all = all[len(all)-lines:]
	}
	return strings.Join(all, "\n"), nil
}

// ReviewBodies returns the bodies of a PR's reviews.
func (c *Client) ReviewBodies(ctx context.Context, number int) ([]string, error) {
	out, err := c.gh(ctx, "pr", "view", strconv.Itoa(number), "--json", "reviews", "--jq", "[.reviews[].body]")
	if err != nil {
		return nil, err
	}
	var bodies []string
	return bodies, json.Unmarshal(out, &bodies)
}

// FindPR returns the newest PR whose head is branch, or nil.
func (c *Client) FindPR(ctx context.Context, branch string) (*PR, error) {
	out, err := c.gh(ctx, "pr", "list", "--head", branch, "--state", "all", "--json", "number", "--limit", "5")
	if err != nil {
		return nil, err
	}
	var ps []struct{ Number int }
	if err := json.Unmarshal(out, &ps); err != nil {
		return nil, err
	}
	if len(ps) == 0 {
		return nil, nil
	}
	sort.Slice(ps, func(i, j int) bool { return ps[i].Number > ps[j].Number })
	return c.PR(ctx, strconv.Itoa(ps[0].Number))
}

// Merge merges the PR with method, only if its head is still head.
func (c *Client) Merge(ctx context.Context, number int, method, head string) error {
	_, err := c.gh(ctx, "pr", "merge", strconv.Itoa(number), "--"+method, "--match-head-commit", head)
	return err
}

// RerunFailed reruns the failed and cancelled jobs of a completed workflow run.
func (c *Client) RerunFailed(ctx context.Context, runID int64) error {
	_, err := c.gh(ctx, "run", "rerun", strconv.FormatInt(runID, 10), "--failed")
	return err
}

// UpdateBranch merges the base branch into the PR branch on GitHub (no force push).
func (c *Client) UpdateBranch(ctx context.Context, number int) error {
	_, err := c.gh(ctx, "pr", "update-branch", strconv.Itoa(number))
	return err
}

// Slug returns owner/name of the checkout's GitHub repo.
func (c *Client) Slug(ctx context.Context) (string, error) {
	out, err := c.gh(ctx, "repo", "view", "--json", "nameWithOwner", "--jq", ".nameWithOwner")
	return strings.TrimSpace(string(out)), err
}

// DefaultBranch returns the repo's default branch from GitHub.
func (c *Client) DefaultBranch(ctx context.Context) (string, error) {
	out, err := c.gh(ctx, "repo", "view", "--json", "defaultBranchRef", "--jq", ".defaultBranchRef.name")
	return strings.TrimSpace(string(out)), err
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
	slug, err := c.Slug(ctx)
	if err != nil {
		return nil, err
	}
	api := func(path string) ([]byte, error) { return c.gh(ctx, "api", "repos/"+slug+path) }

	out, err := api("")
	if err != nil {
		return nil, err
	}
	var settings struct {
		Squash bool `json:"allow_squash_merge"`
		Merge  bool `json:"allow_merge_commit"`
		Rebase bool `json:"allow_rebase_merge"`
	}
	if err := json.Unmarshal(out, &settings); err != nil {
		return nil, err
	}
	allowed := map[string]bool{"squash": settings.Squash, "merge": settings.Merge, "rebase": settings.Rebase}

	out, err = api("/rules/branches/" + url.PathEscape(branch))
	if err != nil {
		return nil, err
	}
	var rules []struct {
		Type       string          `json:"type"`
		Parameters json.RawMessage `json:"parameters"`
	}
	if err := json.Unmarshal(out, &rules); err != nil {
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
	out, err = api("/branches/" + url.PathEscape(branch) + "/protection")
	if err == nil {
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
		if json.Unmarshal(out, &p) == nil {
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
		}
	} else if !strings.Contains(err.Error(), "404") && !strings.Contains(err.Error(), "Not Found") && !strings.Contains(err.Error(), "not protected") {
		return nil, err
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
	out, err := c.gh(ctx, "pr", "list", "--state", "merged", "--limit", "5", "--json", "statusCheckRollup")
	if err != nil {
		return nil, err
	}
	var ps []struct {
		Checks []Check `json:"statusCheckRollup"`
	}
	if err := json.Unmarshal(out, &ps); err != nil {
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
	sort.Strings(names)
	return names, nil
}

// Describe returns "#N" for logs.
func (p *PR) Describe() string { return fmt.Sprintf("#%d", p.Number) }
