package github

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/sh"
)

// call is one request the fake GitHub received.
type call struct {
	Method, Path string
	Query        string         // GraphQL query text
	Vars         map[string]any // GraphQL variables
	Body         map[string]any // REST JSON body
}

// route answers one request: a status and a recorded body.
type route func(c call) (int, string)

// toServer sends every request to the test server, whatever host go-gh
// built the URL for.
type toServer struct{ u *url.URL }

func (s toServer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.URL.Scheme, r.URL.Host, r.Host = s.u.Scheme, s.u.Host, s.u.Host
	return http.DefaultTransport.RoundTrip(r)
}

// fake starts a GitHub that answers with route, and a Client on a checkout
// whose origin is github.com/o/r. It returns the calls seen.
func fake(t *testing.T, answer route) (*Client, *[]call) {
	t.Helper()
	t.Setenv("GH_CONFIG_DIR", t.TempDir())
	t.Setenv("GH_TOKEN", "")
	var calls []call
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := call{Method: r.Method, Path: r.URL.EscapedPath()}
		b, _ := io.ReadAll(r.Body)
		if r.URL.Path == "/graphql" {
			var gq struct {
				Query     string         `json:"query"`
				Variables map[string]any `json:"variables"`
			}
			_ = json.Unmarshal(b, &gq)
			c.Query, c.Vars = gq.Query, gq.Variables
		} else if len(b) > 0 {
			_ = json.Unmarshal(b, &c.Body)
		}
		calls = append(calls, c)
		code, body := answer(c)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(code)
		io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)

	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", "https://github.com/o/r.git"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return &Client{Dir: dir, transport: toServer{u}}, &calls
}

var ctx = context.Background()

// Recorded from api.github.com (statusCheckRollup on a PR head), trimmed.
const prPage1 = `{"data":{"repository":{"pullRequest":{
  "number":7,"url":"https://github.com/o/r/pull/7","title":"T","body":"B","state":"OPEN",
  "headRefName":"bead/x","headRefOid":"aaa","baseRefName":"main",
  "mergeable":"MERGEABLE","mergeStateStatus":"BEHIND","mergeCommit":null,
  "commits":{"nodes":[{"commit":{"statusCheckRollup":{"contexts":{
    "pageInfo":{"hasNextPage":true,"endCursor":"MQ"},
    "nodes":[
      {"__typename":"CheckRun","name":"go","status":"COMPLETED","conclusion":"FAILURE","detailsUrl":"https://github.com/o/r/actions/runs/9/job/1"},
      {"__typename":"StatusContext","context":"ci/legacy","state":"SUCCESS","targetUrl":"https://ci.example/1"}
    ]}}}}]}}}}}`

const prPage2 = `{"data":{"repository":{"pullRequest":{
  "number":7,"url":"https://github.com/o/r/pull/7","title":"T","body":"B","state":"OPEN",
  "headRefName":"bead/x","headRefOid":"aaa","baseRefName":"main",
  "mergeable":"MERGEABLE","mergeStateStatus":"BEHIND","mergeCommit":null,
  "commits":{"nodes":[{"commit":{"statusCheckRollup":{"contexts":{
    "pageInfo":{"hasNextPage":false,"endCursor":"Mg"},
    "nodes":[
      {"__typename":"CheckRun","name":"go","status":"COMPLETED","conclusion":"SUCCESS","detailsUrl":"https://github.com/o/r/actions/runs/9/job/2"}
    ]}}}}]}}}}}`

func prByNumberRoute(c call) (int, string) {
	if c.Vars["after"] == "MQ" {
		return 200, prPage2
	}
	return 200, prPage1
}

func TestPRReadsAllChecksInOrder(t *testing.T) {
	for _, ref := range []string{"7", "https://github.com/o/r/pull/7"} {
		gh, calls := fake(t, prByNumberRoute)
		pr, err := gh.PR(ctx, ref)
		if err != nil {
			t.Fatal(err)
		}
		if pr.Number != 7 || pr.URL != "https://github.com/o/r/pull/7" || pr.Title != "T" || pr.Body != "B" || pr.State != "OPEN" || pr.HeadRefName != "bead/x" ||
			pr.HeadRefOid != "aaa" || pr.BaseRefName != "main" || pr.Mergeable != "MERGEABLE" || pr.MergeStateStatus != "BEHIND" || pr.MergeCommit != nil {
			t.Fatalf("%s: got %+v", ref, pr)
		}
		want := []Check{
			{Typename: "CheckRun", Name: "go", Status: "COMPLETED", Conclusion: "FAILURE", DetailsURL: "https://github.com/o/r/actions/runs/9/job/1"},
			{Typename: "StatusContext", Context: "ci/legacy", State: "SUCCESS", TargetURL: "https://ci.example/1"},
			{Typename: "CheckRun", Name: "go", Status: "COMPLETED", Conclusion: "SUCCESS", DetailsURL: "https://github.com/o/r/actions/runs/9/job/2"},
		}
		if !reflect.DeepEqual(pr.Checks, want) {
			t.Fatalf("%s: checks %+v", ref, pr.Checks)
		}
		// The rerun came later, so it wins.
		if ci := Evaluate(pr.Checks, nil); ci.State != "pass" {
			t.Fatalf("%s: ci %+v", ref, ci)
		}
		if len(*calls) != 2 || (*calls)[0].Vars["owner"] != "o" || (*calls)[0].Vars["name"] != "r" || (*calls)[0].Vars["number"] != float64(7) {
			t.Fatalf("%s: calls %+v", ref, *calls)
		}
	}
}

func headRoute(body string) route {
	return func(c call) (int, string) {
		if strings.Contains(c.Query, "pullRequests(headRefName") && c.Vars["head"] == "bead/x" {
			return 200, body
		}
		return 404, `{"message":"Not Found"}`
	}
}

const twoPRs = `{"data":{"repository":{"pullRequests":{"nodes":[
  {"number":8,"url":"https://github.com/o/r/pull/8","state":"CLOSED","headRefName":"bead/x","headRefOid":"bbb","baseRefName":"main","mergeable":"UNKNOWN","mergeStateStatus":"UNKNOWN","mergeCommit":null,"commits":{"nodes":[]}},
  {"number":5,"url":"https://github.com/o/r/pull/5","state":"OPEN","headRefName":"bead/x","headRefOid":"aaa","baseRefName":"main","mergeable":"MERGEABLE","mergeStateStatus":"CLEAN","mergeCommit":null,"commits":{"nodes":[{"commit":{"statusCheckRollup":null}}]}}
]}}}}`

func TestFindPRIsNewestAndPRByBranchIsOpen(t *testing.T) {
	gh, _ := fake(t, headRoute(twoPRs))
	pr, err := gh.FindPR(ctx, "bead/x")
	if err != nil || pr == nil || pr.Number != 8 || pr.State != "CLOSED" {
		t.Fatalf("FindPR: %+v %v", pr, err)
	}
	pr, err = gh.PR(ctx, "bead/x")
	if err != nil || pr.Number != 5 || pr.Checks != nil {
		t.Fatalf("PR(branch): %+v %v", pr, err)
	}
}

func TestFindPRNone(t *testing.T) {
	gh, _ := fake(t, headRoute(`{"data":{"repository":{"pullRequests":{"nodes":[]}}}}`))
	pr, err := gh.FindPR(ctx, "bead/x")
	if err != nil || pr != nil {
		t.Fatalf("got %+v %v", pr, err)
	}
}

const mergedPR = `{"data":{"repository":{"pullRequest":{"number":7,"url":"u","state":"MERGED","headRefName":"bead/x","headRefOid":"aaa","baseRefName":"main","mergeable":"UNKNOWN","mergeStateStatus":"UNKNOWN","mergeCommit":{"oid":"mmm"},"commits":{"nodes":[]}}}}}`

func TestPRMergeCommit(t *testing.T) {
	gh, _ := fake(t, func(call) (int, string) { return 200, mergedPR })
	pr, err := gh.PR(ctx, "7")
	if err != nil || pr.MergeCommit == nil || pr.MergeCommit.Oid != "mmm" {
		t.Fatalf("got %+v %v", pr, err)
	}
}

func rulesRoute(protection func() (int, string)) route {
	return func(c call) (int, string) {
		switch c.Path {
		case "/repos/o/r":
			return 200, `{"full_name":"o/r","default_branch":"main","allow_squash_merge":true,"allow_merge_commit":true,"allow_rebase_merge":false}`
		case "/repos/o/r/rules/branches/main":
			return 200, `[{"type":"required_status_checks","ruleset_id":1,"parameters":{"strict_required_status_checks_policy":false,"required_status_checks":[{"context":"go"}]}}]`
		case "/repos/o/r/branches/main/protection":
			return protection()
		}
		return 404, `{"message":"Not Found"}`
	}
}

func TestBranchRulesWithoutClassicProtection(t *testing.T) {
	// Recorded: GET /repos/{owner}/{repo}/branches/main/protection on a branch with none.
	gh, _ := fake(t, rulesRoute(func() (int, string) {
		return 404, `{"message":"Branch not protected","documentation_url":"https://docs.github.com/rest/branches/branch-protection#get-branch-protection","status":"404"}`
	}))
	r, err := gh.BranchRules(ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	want := &Rules{MergeMethods: []string{"squash", "merge"}, RequiredChecks: []string{"go"}}
	if !reflect.DeepEqual(r, want) {
		t.Fatalf("got %+v", r)
	}
}

func TestBranchRulesWithClassicProtection(t *testing.T) {
	gh, _ := fake(t, rulesRoute(func() (int, string) {
		return 200, `{"required_linear_history":{"enabled":true},"required_status_checks":{"strict":true,"contexts":["lint"],"checks":[{"context":"e2e","app_id":15368}]}}`
	}))
	r, err := gh.BranchRules(ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	want := &Rules{MergeMethods: []string{"squash"}, RequiredChecks: []string{"e2e", "go", "lint"}, Strict: true}
	if !reflect.DeepEqual(r, want) {
		t.Fatalf("got %+v", r)
	}
}

func TestBranchRulesProtectionErrorFails(t *testing.T) {
	// A 403 is not "no protection": the rules are unknown.
	gh, _ := fake(t, rulesRoute(func() (int, string) {
		return 403, `{"message":"Resource not accessible by integration","status":"403"}`
	}))
	if _, err := gh.BranchRules(ctx, "main"); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("got %v", err)
	}
}

func TestSlugAndDefaultBranch(t *testing.T) {
	gh, _ := fake(t, rulesRoute(nil))
	if s, err := gh.Slug(ctx); err != nil || s != "o/r" {
		t.Fatalf("slug %q %v", s, err)
	}
	if b, err := gh.DefaultBranch(ctx); err != nil || b != "main" {
		t.Fatalf("default branch %q %v", b, err)
	}
}

func mergeRoute(queue, inQueue bool) route {
	return func(c call) (int, string) {
		switch {
		case strings.Contains(c.Query, "isMergeQueueEnabled"):
			return 200, `{"data":{"repository":{"pullRequest":{"id":"PR_1","isMergeQueueEnabled":` +
				strconv.FormatBool(queue) + `,"isInMergeQueue":` + strconv.FormatBool(inQueue) + `}}}}`
		case strings.Contains(c.Query, "enablePullRequestAutoMerge"):
			return 200, `{"data":{"enablePullRequestAutoMerge":{"clientMutationId":null}}}`
		case c.Method == "PUT" && c.Path == "/repos/o/r/pulls/7/merge":
			if c.Body["sha"] != "aaa" {
				return 409, `{"message":"Head branch was modified. Review and try the merge again."}`
			}
			return 200, `{"sha":"mmm","merged":true,"message":"Pull Request successfully merged"}`
		}
		return 404, `{"message":"Not Found"}`
	}
}

func TestMergeGuardsTheHead(t *testing.T) {
	gh, calls := fake(t, mergeRoute(false, false))
	if err := gh.Merge(ctx, 7, "squash", "aaa"); err != nil {
		t.Fatal(err)
	}
	last := (*calls)[len(*calls)-1]
	if last.Method != "PUT" || last.Body["merge_method"] != "squash" || last.Body["sha"] != "aaa" {
		t.Fatalf("got %+v", last)
	}
	if err := gh.Merge(ctx, 7, "squash", "old"); err == nil || !strings.Contains(err.Error(), "409") {
		t.Fatalf("moved head: %v", err)
	}
}

func TestMergeOnAMergeQueueEnablesAutoMerge(t *testing.T) {
	gh, calls := fake(t, mergeRoute(true, false))
	if err := gh.Merge(ctx, 7, "merge", "aaa"); err != nil {
		t.Fatal(err)
	}
	last := (*calls)[len(*calls)-1]
	if !strings.Contains(last.Query, "enablePullRequestAutoMerge") || last.Vars["id"] != "PR_1" ||
		last.Vars["method"] != "MERGE" || last.Vars["head"] != "aaa" {
		t.Fatalf("got %+v", last)
	}
}

func TestMergeAlreadyInQueueIsDone(t *testing.T) {
	gh, calls := fake(t, mergeRoute(true, true))
	if err := gh.Merge(ctx, 7, "squash", "aaa"); err != nil || len(*calls) != 1 {
		t.Fatalf("got %v %+v", err, *calls)
	}
}

func TestUpdateBranch(t *testing.T) {
	cases := []struct {
		name   string
		code   int
		body   string
		ok     bool
		substr string
	}{
		{"updated", 202, `{"message":"Updating pull request branch.","url":"https://github.com/o/r/pull/7"}`, true, ""},
		{"up to date", 422, `{"message":"There are no new commits on the base branch."}`, true, ""},
		{"conflict", 422, `{"message":"merge conflict between base and head"}`, false, "conflict"},
		{"other", 422, `{"message":"expected head sha didn't match current head ref."}`, false, "422"},
	}
	for _, tc := range cases {
		gh, calls := fake(t, func(c call) (int, string) {
			if c.Method == "PUT" && c.Path == "/repos/o/r/pulls/7/update-branch" {
				return tc.code, tc.body
			}
			return 404, `{"message":"Not Found"}`
		})
		err := gh.UpdateBranch(ctx, 7)
		if tc.ok != (err == nil) || (err != nil && !strings.Contains(strings.ToLower(err.Error()), tc.substr)) {
			t.Errorf("%s: got %v", tc.name, err)
		}
		if len(*calls) != 1 {
			t.Errorf("%s: calls %+v", tc.name, *calls)
		}
	}
}

func TestRerunFailed(t *testing.T) {
	gh, calls := fake(t, func(c call) (int, string) {
		if c.Method == "POST" && c.Path == "/repos/o/r/actions/runs/9/rerun-failed-jobs" {
			return 201, `{}`
		}
		return 404, `{"message":"Not Found"}`
	})
	if err := gh.RerunFailed(ctx, 9); err != nil || len(*calls) != 1 {
		t.Fatalf("got %v %+v", err, *calls)
	}
}

func TestRecentCheckNames(t *testing.T) {
	gh, _ := fake(t, func(c call) (int, string) {
		if strings.Contains(c.Query, "states: [MERGED]") {
			return 200, `{"data":{"repository":{"pullRequests":{"nodes":[
			  {"number":2,"commits":{"nodes":[{"commit":{"statusCheckRollup":{"contexts":{"pageInfo":{"hasNextPage":false},"nodes":[{"__typename":"CheckRun","name":"go"},{"__typename":"StatusContext","context":"ci/legacy"}]}}}}]}},
			  {"number":1,"commits":{"nodes":[{"commit":{"statusCheckRollup":{"contexts":{"pageInfo":{"hasNextPage":false},"nodes":[{"__typename":"CheckRun","name":"go"}]}}}}]}}
			]}}}}`
		}
		return 404, `{"message":"Not Found"}`
	})
	names, err := gh.RecentCheckNames(ctx)
	if err != nil || !reflect.DeepEqual(names, []string{"ci/legacy", "go"}) {
		t.Fatalf("got %v %v", names, err)
	}
}

func TestReviewPostsAComment(t *testing.T) {
	gh, calls := fake(t, func(c call) (int, string) {
		if c.Method == "POST" && c.Path == "/repos/o/r/pulls/7/reviews" {
			return 200, `{"id":1,"state":"COMMENTED","body":"ok"}`
		}
		return 404, `{"message":"Not Found"}`
	})
	if err := gh.Review(ctx, 7, "verdict: merge"); err != nil {
		t.Fatal(err)
	}
	if b := (*calls)[0].Body; b["event"] != "COMMENT" || b["body"] != "verdict: merge" {
		t.Fatalf("got %+v", b)
	}
}

func TestReviewBodiesReadsEveryPage(t *testing.T) {
	gh, calls := fake(t, func(c call) (int, string) {
		if c.Vars["after"] == "MQ" {
			return 200, `{"data":{"repository":{"pullRequest":{"reviews":{"pageInfo":{"hasNextPage":false,"endCursor":"Mg"},"nodes":[{"body":"two"}]}}}}}`
		}
		return 200, `{"data":{"repository":{"pullRequest":{"reviews":{"pageInfo":{"hasNextPage":true,"endCursor":"MQ"},"nodes":[{"body":"one"}]}}}}}`
	})
	bodies, err := gh.ReviewBodies(ctx, 7)
	if err != nil || !reflect.DeepEqual(bodies, []string{"one", "two"}) || len(*calls) != 2 || (*calls)[0].Vars["number"] != float64(7) {
		t.Fatalf("got %v %v %+v", bodies, err, *calls)
	}
}

func TestConnectRetriesAfterAFailure(t *testing.T) {
	gh, _ := fake(t, rulesRoute(nil))
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = gh.Dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("remote", "remove", "origin")
	if _, err := gh.DefaultBranch(ctx); err == nil || !strings.Contains(err.Error(), "origin") {
		t.Fatalf("no origin: %v", err)
	}
	run("remote", "add", "origin", "https://github.com/o/r.git")
	if b, err := gh.DefaultBranch(ctx); err != nil || b != "main" {
		t.Fatalf("after adding origin: %q %v", b, err)
	}
}

func TestCallsAreBounded(t *testing.T) {
	old := sh.Timeout
	sh.Timeout = 50 * time.Millisecond
	t.Cleanup(func() { sh.Timeout = old })
	gh, _ := fake(t, func(call) (int, string) {
		time.Sleep(time.Second)
		return 200, `{"default_branch":"main"}`
	})
	start := time.Now()
	if _, err := gh.DefaultBranch(ctx); err == nil || time.Since(start) > 500*time.Millisecond {
		t.Fatalf("got %v after %v", err, time.Since(start))
	}
}

// TestLive reads a real repo's PR and branch rules (GETs only). Run with
// FACTORY_LIVE_REPO=/path/to/checkout and FACTORY_LIVE_PR=<number>.
func TestLive(t *testing.T) {
	repo := os.Getenv("FACTORY_LIVE_REPO")
	if repo == "" {
		t.Skip("FACTORY_LIVE_REPO not set")
	}
	gh := &Client{Dir: repo}
	b, err := gh.DefaultBranch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	r, err := gh.BranchRules(ctx, b)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s: %+v", b, r)
	if n := os.Getenv("FACTORY_LIVE_PR"); n != "" {
		pr, err := gh.PR(ctx, n)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%+v", pr)
	}
}
