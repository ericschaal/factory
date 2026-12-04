// Package ghtype holds the pull request and check data the factory reads
// from GitHub, and the pure verdicts over it. It starts no processes, so
// internal/pipeline can decide on PRs without linking the gh client in
// internal/github.
package ghtype

import (
	"fmt"
	"regexp"
	"strconv"
	"time"
)

// PR states, as gh reports PR.State.
const (
	PROpen   = "OPEN"
	PRMerged = "MERGED"
	PRClosed = "CLOSED"
)

// MergeableConflicting is the PR.Mergeable value of a PR that conflicts with
// its base.
const MergeableConflicting = "CONFLICTING"

// CI states: the values of CI.State, and of a single check's result.
const (
	CIPass    = "pass"
	CIFail    = "fail"
	CIPending = "pending"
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
	Typename     string `json:"__typename"`
	Name         string `json:"name"`
	WorkflowName string `json:"workflowName"` // CheckRun of an Actions job
	Context      string `json:"context"`
	Status       string `json:"status"`     // CheckRun: QUEUED, IN_PROGRESS, COMPLETED
	Conclusion   string `json:"conclusion"` // CheckRun: SUCCESS, FAILURE, ...
	State        string `json:"state"`      // StatusContext: SUCCESS, PENDING, FAILURE, ERROR
	DetailsURL   string `json:"detailsUrl"`
	TargetURL    string `json:"targetUrl"`
}

// CheckKey tells checks apart: two workflows may each have a job of the same
// name, while a rerun of a job has its key and replaces it.
type CheckKey struct{ workflow, label string }

// Key returns c's workflow and label key.
func (c Check) Key() CheckKey { return CheckKey{c.WorkflowName, c.Label()} }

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

// result is CIPass, CIFail or CIPending.
func (c Check) result() string {
	if c.Typename == "StatusContext" || (c.Status == "" && c.State != "") {
		switch c.State {
		case "SUCCESS":
			return CIPass
		case "FAILURE", "ERROR":
			return CIFail
		}
		return CIPending
	}
	if c.Status != "COMPLETED" {
		return CIPending
	}
	switch c.Conclusion {
	case "SUCCESS", "NEUTRAL", "SKIPPED":
		return CIPass
	}
	return CIFail
}

// CI is the verdict over a PR's checks on its current head.
type CI struct {
	State   string  // CIPass, CIFail or CIPending; "" when not read
	Failed  []Check // the failing checks
	Pending []Check // the checks reported but not finished
	// Missing are the required names no check has reported.
	Missing []string
}

// Evaluate judges checks against the required names. With no required names,
// every reported check must pass. A name stands for every check of that name,
// one per workflow. No checks at all is pending, never green: CI may not have
// reported yet.
func Evaluate(checks []Check, required []string) CI {
	latest := map[CheckKey]Check{}
	byName := map[string][]CheckKey{}
	var order []string
	for _, c := range checks {
		k := c.Key()
		if _, seen := latest[k]; !seen {
			if _, named := byName[k.label]; !named {
				order = append(order, k.label)
			}
			byName[k.label] = append(byName[k.label], k)
		}
		latest[k] = c // a re-run comes later in the rollup
	}
	names := required
	if len(names) == 0 {
		names = order
	}
	if len(names) == 0 {
		return CI{State: CIPending}
	}
	ci := CI{State: CIPass}
	for _, n := range names {
		keys, ok := byName[n]
		if !ok {
			ci.Missing = append(ci.Missing, n)
			if ci.State == CIPass {
				ci.State = CIPending
			}
			continue
		}
		for _, k := range keys {
			c := latest[k]
			switch c.result() {
			case CIFail:
				ci.Failed = append(ci.Failed, c)
			case CIPending:
				ci.Pending = append(ci.Pending, c)
				if ci.State == CIPass {
					ci.State = CIPending
				}
			}
		}
	}
	// A failure is judged only once nothing is pending: a failed job can be
	// rerun only after its workflow run completes.
	if len(ci.Failed) > 0 && ci.State == CIPass {
		ci.State = CIFail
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

// Issue is a GitHub issue with its comments, as gh issue list reports it.
type Issue struct {
	Number   int            `json:"number"`
	Title    string         `json:"title"`
	Body     string         `json:"body"`
	State    string         `json:"state"` // "OPEN" or "CLOSED"
	URL      string         `json:"url"`
	ClosedAt time.Time      `json:"closedAt"`
	Author   Login          `json:"author"`
	Comments []IssueComment `json:"comments"`
}

// IssueComment is one comment on an issue.
type IssueComment struct {
	Author    Login     `json:"author"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"createdAt"`
	URL       string    `json:"url"`
}

// Login is a GitHub account as gh reports an author.
type Login struct {
	Login string `json:"login"`
}
