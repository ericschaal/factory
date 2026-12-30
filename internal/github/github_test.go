package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/sh"
)

var ctx = context.Background()

// fakeGH is a gh that answers each command line matching a shell pattern
// with a testdata file's contents or a literal output, or with "!message" as
// a failure. It
// records every command line, and the stdin of the last.
type fakeGH struct {
	dir string
}

func newFake(t *testing.T, answers map[string]string) (*Client, *fakeGH) {
	t.Helper()
	f := &fakeGH{dir: t.TempDir()}
	var b strings.Builder
	fmt.Fprintf(&b, "#!/bin/sh\nprintf '%%s\\n' \"$*\" >> %q\ncat > %q\ncase \"$*\" in\n", f.path("calls"), f.path("stdin"))
	n := 0
	for pat, ans := range answers {
		if msg, ok := strings.CutPrefix(ans, "!"); ok {
			fmt.Fprintf(&b, "%s) echo %q >&2; exit 1;;\n", pat, msg)
			continue
		}
		// ans names a testdata file, else it is the output itself.
		src, err := filepath.Abs(filepath.Join("testdata", ans))
		if _, serr := os.Stat(src); ans == "" || err != nil || serr != nil {
			n++
			src = f.path(fmt.Sprintf("answer%d", n))
			if err := os.WriteFile(src, []byte(ans), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		fmt.Fprintf(&b, "%s) cat %q;;\n", pat, src)
	}
	b.WriteString("*) echo \"unexpected: gh $*\" >&2; exit 1;;\nesac\n")
	bin := f.path("gh")
	if err := os.WriteFile(bin, []byte(b.String()), 0o755); err != nil {
		t.Fatal(err)
	}
	return &Client{Dir: f.dir, bin: bin}, f
}

func (f *fakeGH) path(name string) string { return filepath.Join(f.dir, name) }

func (f *fakeGH) calls() []string {
	b, _ := os.ReadFile(f.path("calls"))
	return strings.Split(strings.TrimRight(string(b), "\n"), "\n")
}

func (f *fakeGH) stdin() string {
	b, _ := os.ReadFile(f.path("stdin"))
	return string(b)
}

func TestPR(t *testing.T) {
	// testdata/pr_view.json: gh pr view 17 --json <prFields> on this repo.
	gh, f := newFake(t, map[string]string{"'pr view 17 --json " + prFields + "'": "pr_view.json"})
	pr, err := gh.PR(ctx, "17")
	if err != nil {
		t.Fatal(err)
	}
	if pr.Number != 17 || pr.URL != "https://github.com/ericschaal/factory/pull/17" || pr.Body != "B" || pr.State != "MERGED" ||
		pr.HeadRefName != "bead/factory-f6n" || pr.BaseRefName != "main" || pr.MergeCommit == nil || pr.MergeCommit.Oid == "" {
		t.Fatalf("got %+v", pr)
	}
	if len(pr.Checks) != 1 || pr.Checks[0].Label() != "go" || pr.Checks[0].WorkflowName != "ci" || pr.Checks[0].RunID() != 46890427903 {
		t.Fatalf("checks %+v", pr.Checks)
	}
	if ci := Evaluate(pr.Checks, []string{"go"}); ci.State != "pass" {
		t.Fatalf("ci %+v", ci)
	}
	if c := f.calls(); len(c) != 1 {
		t.Fatalf("calls %q", c)
	}
}

func TestFindPRIsNewest(t *testing.T) {
	gh, f := newFake(t, map[string]string{
		"'pr list --head bead/x --state all --json number --limit 5'": `[{"number":5},{"number":8}]`,
		"'pr view 8 --json '*": "pr_view.json",
	})
	if pr, err := gh.FindPR(ctx, "bead/x"); err != nil || pr == nil {
		t.Fatalf("got %+v %v", pr, err)
	}
	if c := f.calls(); len(c) != 2 || !strings.HasPrefix(c[1], "pr view 8 ") {
		t.Fatalf("calls %q", c)
	}
}

func TestFindPRNone(t *testing.T) {
	gh, _ := newFake(t, map[string]string{"'pr list '*": `[]`})
	if pr, err := gh.FindPR(ctx, "bead/x"); err != nil || pr != nil {
		t.Fatalf("got %+v %v", pr, err)
	}
}

func TestActions(t *testing.T) {
	cases := []struct {
		name string
		call func(*Client) error
		want string
	}{
		{"merge", func(gh *Client) error { return gh.Merge(ctx, 7, "squash", "aaa") }, "pr merge 7 --squash --match-head-commit aaa"},
		{"rerun", func(gh *Client) error { return gh.RerunFailed(ctx, 9) }, "run rerun 9 --failed"},
		{"update branch", func(gh *Client) error { return gh.UpdateBranch(ctx, 7) }, "pr update-branch 7"},
		{"close", func(gh *Client) error { return gh.ClosePR(ctx, 7, "dropped") }, "pr close 7 --comment dropped"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gh, _ := newFake(t, map[string]string{"'" + tc.want + "'": ""})
			if err := tc.call(gh); err != nil {
				t.Errorf("%v", err)
			}
		})
	}
	// gh's refusal comes back as the error, with its message.
	gh, _ := newFake(t, map[string]string{"'pr update-branch 7'": "!X Cannot update PR branch due to conflicts"})
	if err := gh.UpdateBranch(ctx, 7); err == nil || !strings.Contains(err.Error(), "conflicts") {
		t.Fatalf("conflict: %v", err)
	}
}

func TestEmptyCommit(t *testing.T) {
	const (
		branch   = "bead/factory-oaqu"
		head     = "1111111111111111111111111111111111111111"
		tree     = "2222222222222222222222222222222222222222"
		newHead  = "3333333333333333333333333333333333333333"
		message  = "Start CI again"
		getCall  = "api repos/{owner}/{repo}/git/commits/" + head
		postCall = "api -X POST repos/{owner}/{repo}/git/commits -f message=" + message + " -f tree=" + tree + " -f parents[]=" + head
		patCall  = "api -X PATCH repos/{owner}/{repo}/git/refs/heads/" + branch + " -f sha=" + newHead + " -F force=false"
	)

	t.Run("creates commit and moves branch without force", func(t *testing.T) {
		gh, f := newFake(t, map[string]string{
			"'" + getCall + "'":  `{"sha":"` + head + `","tree":{"sha":"` + tree + `"}}`,
			"'" + postCall + "'": `{"sha":"` + newHead + `"}`,
			"'" + patCall + "'":  `{"ref":"refs/heads/` + branch + `","object":{"sha":"` + newHead + `"}}`,
		})
		got, err := gh.EmptyCommit(ctx, branch, head, message)
		if err != nil {
			t.Fatal(err)
		}
		if got != newHead {
			t.Errorf("sha = %q, want %q", got, newHead)
		}
		wantCalls := []string{getCall, postCall, patCall}
		if !reflect.DeepEqual(f.calls(), wantCalls) {
			t.Errorf("calls:\n%s\nwant:\n%s", strings.Join(f.calls(), "\n"), strings.Join(wantCalls, "\n"))
		}
	})

	t.Run("head moved fails without moving branch", func(t *testing.T) {
		gh, f := newFake(t, map[string]string{
			"'" + getCall + "'":  `{"sha":"` + head + `","tree":{"sha":"` + tree + `"}}`,
			"'" + postCall + "'": `{"sha":"` + newHead + `"}`,
			"'" + patCall + "'":  "!gh: Update is not a fast forward (HTTP 422)",
		})
		got, err := gh.EmptyCommit(ctx, branch, head, message)
		if err == nil || !strings.Contains(err.Error(), "not a fast forward") {
			t.Fatalf("got (%q, %v), want non-fast-forward error", got, err)
		}
		if got != "" {
			t.Errorf("sha = %q, want empty on error", got)
		}
		if Transient(err) {
			t.Errorf("422 head-moved classified as transient: %v", err)
		}
		wantCalls := []string{getCall, postCall, patCall}
		if !reflect.DeepEqual(f.calls(), wantCalls) {
			t.Errorf("calls:\n%s\nwant:\n%s", strings.Join(f.calls(), "\n"), strings.Join(wantCalls, "\n"))
		}
	})

	t.Run("commit without tree stops before moving branch", func(t *testing.T) {
		gh, f := newFake(t, map[string]string{
			"'" + getCall + "'": `{"sha":"` + head + `","tree":{}}`,
		})
		if _, err := gh.EmptyCommit(ctx, branch, head, message); err == nil {
			t.Fatal("expected error for commit without tree")
		}
		if len(f.calls()) != 1 {
			t.Errorf("calls = %q, want only the commit read", f.calls())
		}
	})

	t.Run("missing arguments", func(t *testing.T) {
		gh, _ := newFake(t, map[string]string{})
		for _, tc := range [][3]string{
			{"", head, message},
			{branch, "", message},
			{branch, head, ""},
		} {
			if _, err := gh.EmptyCommit(ctx, tc[0], tc[1], tc[2]); err == nil {
				t.Errorf("EmptyCommit(%q, %q, %q) succeeded, want error", tc[0], tc[1], tc[2])
			}
		}
	})
}

func TestBodiesGoOnStdin(t *testing.T) {
	body := "verdict: merge\n\n\"quoted\" `code` $HOME"
	gh, f := newFake(t, map[string]string{
		"'pr review 7 --comment --body-file -'":                            "",
		"'pr comment 7 --body-file -'":                                     "",
		"'pr create --head bead/x --base main --title T --body-file -'":    "https://github.com/ericschaal/factory/pull/17\n",
		"'pr view https://github.com/ericschaal/factory/pull/17 --json '*": "pr_view.json",
	})
	if err := gh.Review(ctx, 7, body); err != nil || f.stdin() != body {
		t.Fatalf("review: %v %q", err, f.stdin())
	}
	if err := gh.Comment(ctx, 7, body); err != nil || f.stdin() != body {
		t.Fatalf("comment: %v %q", err, f.stdin())
	}
	pr, err := gh.CreatePR(ctx, "bead/x", "main", "T", body)
	if err != nil || pr.Number != 17 {
		t.Fatalf("create: %+v %v", pr, err)
	}
	if c := f.calls(); !strings.HasPrefix(c[2], "pr create ") {
		t.Fatalf("calls %q", c)
	}
}

func TestReviewAndCommentBodies(t *testing.T) {
	// testdata/pr_reviews.json: gh pr view 17 --json reviews on this repo.
	gh, _ := newFake(t, map[string]string{
		"'pr view 7 --json reviews'":  "pr_reviews.json",
		"'pr view 7 --json comments'": `{"comments":[{"body":"one"},{"body":"two"}]}`,
	})
	bodies, err := gh.ReviewBodies(ctx, 7)
	if err != nil || len(bodies) != 2 || !strings.HasPrefix(bodies[0], "**Factory review: CHANGES** (round 1)") ||
		!strings.HasPrefix(bodies[1], "**Factory review: MERGE** (round 2)") {
		t.Fatalf("reviews %q %v", bodies, err)
	}
	if bodies, err := gh.CommentBodies(ctx, 7); err != nil || !reflect.DeepEqual(bodies, []string{"one", "two"}) {
		t.Fatalf("comments %q %v", bodies, err)
	}
}

func TestFailedLogKeepsTheEndOfEachJob(t *testing.T) {
	// testdata/log_failed.txt: gh run view --log-failed on this repo, trimmed,
	// and a second job.
	b, _ := os.ReadFile("testdata/log_failed.txt")
	gh, _ := newFake(t, map[string]string{"'run view 9 --log-failed'": string(b) + "e2e\tRun go test\tFAIL TestX\n"})
	log, err := gh.FailedLog(ctx, 9, 2)
	if err != nil {
		t.Fatal(err)
	}
	want := "== go\n2026-12-02T09:18:55.4904495Z ##[error]fatal: couldn't find remote ref e8b4e88e46a4015ba6d7808e8125666477463a33b44ca3f060bce24b61d11c63\n" +
		"2026-12-02T09:18:55.4969754Z ##[error]The process '/usr/bin/git' failed with exit code 128\n\n== e2e\nFAIL TestX"
	if log != want {
		t.Fatalf("got\n%s", log)
	}
}

func TestSlugAndDefaultBranch(t *testing.T) {
	gh, _ := newFake(t, map[string]string{
		"'repo view --json nameWithOwner --jq .nameWithOwner'":            "o/r\n",
		"'repo view --json defaultBranchRef --jq .defaultBranchRef.name'": "main\n",
	})
	if s, err := gh.Slug(ctx); err != nil || s != "o/r" {
		t.Fatalf("slug %q %v", s, err)
	}
	if b, err := gh.DefaultBranch(ctx); err != nil || b != "main" {
		t.Fatalf("default branch %q %v", b, err)
	}
}

func TestChecksAtRef(t *testing.T) {
	gh, f := newFake(t, map[string]string{"'api graphql '*": `{"data":{"repository":{"object":{"oid":"abc","committedDate":"2026-12-02T09:18:55Z","statusCheckRollup":{"contexts":{"nodes":[
	  {"__typename":"CheckRun","name":"go","status":"COMPLETED","conclusion":"FAILURE","detailsUrl":"https://github.com/o/r/actions/runs/5/job/6","checkSuite":{"workflowRun":{"workflow":{"name":"ci"}}}},
	  {"__typename":"StatusContext","context":"ci/legacy","state":"SUCCESS","targetUrl":"https://ci.example.com/1"}]}}}}}}`})
	c, err := gh.Checks(ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2026, 12, 2, 9, 18, 55, 0, time.UTC); !c.CommittedAt.Equal(want) {
		t.Fatalf("committed at %v, want %v", c.CommittedAt, want)
	}
	if c.Oid != "abc" || len(c.Checks) != 2 || c.Checks[0].Label() != "go" || c.Checks[0].WorkflowName != "ci" || c.Checks[1].Label() != "ci/legacy" {
		t.Fatalf("got %+v", c)
	}
	if ci := Evaluate(c.Checks, nil); ci.State != "fail" || len(ci.Failed) != 1 || ci.Failed[0].RunID() != 5 {
		t.Fatalf("evaluate: %+v", ci)
	}
	if calls := f.calls(); !strings.HasPrefix(calls[0], "api graphql ") || !strings.Contains(calls[0], "-F owner={owner} -F name={repo} -f ref=main") {
		t.Fatalf("calls: %q", calls)
	}
}

func TestChecksAtMissingRef(t *testing.T) {
	gh, _ := newFake(t, map[string]string{"'api graphql '*": `{"data":{"repository":{"object":null}}}`})
	if _, err := gh.Checks(ctx, "nope"); err == nil {
		t.Fatal("a missing ref read as a commit")
	}
}

// BranchRules reads the REST API through go-gh: route answers each GET by
// path, and gh itself only names the repo.
type route func(path string) (int, string)

type toServer struct{ u *url.URL }

func (s toServer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.URL.Scheme, r.URL.Host, r.Host = s.u.Scheme, s.u.Host, s.u.Host
	return http.DefaultTransport.RoundTrip(r)
}

func fake(t *testing.T, answer route) *Client {
	t.Helper()
	t.Setenv("GH_CONFIG_DIR", t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		code, body := answer(r.URL.EscapedPath())
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(code)
		io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	gh, _ := newFake(t, map[string]string{"'repo view --json nameWithOwner '*": "o/r\n"})
	gh.transport = toServer{u}
	return gh
}

func branchRulesRoute(rulesBody string, protection func() (int, string)) route {
	return func(path string) (int, string) {
		switch path {
		case "/repos/o/r":
			return 200, `{"full_name":"o/r","default_branch":"main","allow_squash_merge":true,"allow_merge_commit":true,"allow_rebase_merge":false}`
		case "/repos/o/r/rules/branches/main":
			return 200, rulesBody
		case "/repos/o/r/branches/main/protection":
			return protection()
		}
		return 404, `{"message":"Not Found"}`
	}
}

func rulesRoute(protection func() (int, string)) route {
	return branchRulesRoute(
		`[{"type":"required_status_checks","ruleset_id":1,"parameters":{"strict_required_status_checks_policy":false,"required_status_checks":[{"context":"go"}]}}]`,
		protection,
	)
}

func TestBranchRulesWithoutClassicProtection(t *testing.T) {
	// Recorded: GET /repos/{owner}/{repo}/branches/main/protection on a branch with none.
	gh := fake(t, rulesRoute(func() (int, string) {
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
	gh := fake(t, rulesRoute(func() (int, string) {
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
	gh := fake(t, rulesRoute(func() (int, string) {
		return 403, `{"message":"Resource not accessible by integration","status":"403"}`
	}))
	if _, err := gh.BranchRules(ctx, "main"); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("got %v", err)
	}
}

func TestBranchRulesInvalidParametersFail(t *testing.T) {
	noProtection := func() (int, string) {
		return 404, `{"message":"Branch not protected","status":"404"}`
	}
	for _, tc := range []struct {
		name      string
		ruleType  string
		rulesBody string
	}{
		{
			name:      "pull_request non-object parameters",
			ruleType:  "pull_request",
			rulesBody: `[{"type":"pull_request","parameters":[]}]`,
		},
		{
			name:      "pull_request incompatible field type",
			ruleType:  "pull_request",
			rulesBody: `[{"type":"pull_request","parameters":{"allowed_merge_methods":"squash"}}]`,
		},
		{
			name:      "pull_request fails after earlier valid rule without publishing accumulator",
			ruleType:  "pull_request",
			rulesBody: `[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"go"}]}},{"type":"pull_request","parameters":{"allowed_merge_methods":"squash"}}]`,
		},
		{
			name:      "required_status_checks non-object parameters",
			ruleType:  "required_status_checks",
			rulesBody: `[{"type":"required_status_checks","parameters":"bad"}]`,
		},
		{
			name:      "required_status_checks incompatible strict field type",
			ruleType:  "required_status_checks",
			rulesBody: `[{"type":"required_status_checks","parameters":{"strict_required_status_checks_policy":"true"}}]`,
		},
		{
			name:      "required_status_checks incompatible checks field type",
			ruleType:  "required_status_checks",
			rulesBody: `[{"type":"required_status_checks","parameters":{"required_status_checks":["go"]}}]`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gh := fake(t, branchRulesRoute(tc.rulesBody, noProtection))
			r, err := gh.BranchRules(ctx, "main")
			if r != nil {
				t.Errorf("rules = %+v, want nil", r)
			}
			if err == nil {
				t.Fatal("err = nil, want decode error")
			}
			if !strings.Contains(err.Error(), tc.ruleType) {
				t.Errorf("err = %q, want rule type %q", err, tc.ruleType)
			}
			var ute *json.UnmarshalTypeError
			if !errors.As(err, &ute) {
				t.Errorf("err = %v, want wrapped *json.UnmarshalTypeError", err)
			}
		})
	}
}

func TestBranchRulesEmptyOrOmittedParametersPreserveBaseline(t *testing.T) {
	noProtection := func() (int, string) {
		return 404, `{"message":"Branch not protected","status":"404"}`
	}
	want := &Rules{MergeMethods: []string{"squash", "merge"}}
	for _, ruleType := range []string{"pull_request", "required_status_checks"} {
		for _, tc := range []struct {
			name string
			body string
		}{
			{"omitted", fmt.Sprintf(`[{"type":%q}]`, ruleType)},
			{"null", fmt.Sprintf(`[{"type":%q,"parameters":null}]`, ruleType)},
			{"empty object", fmt.Sprintf(`[{"type":%q,"parameters":{}}]`, ruleType)},
		} {
			t.Run(ruleType+"/"+tc.name, func(t *testing.T) {
				gh := fake(t, branchRulesRoute(tc.body, noProtection))
				r, err := gh.BranchRules(ctx, "main")
				if err != nil {
					t.Fatalf("BranchRules() error = %v", err)
				}
				if !reflect.DeepEqual(r, want) {
					t.Errorf("rules = %+v, want %+v", r, want)
				}
			})
		}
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

func TestTransient(t *testing.T) {
	for _, tc := range []struct {
		name, stderr string
		want         bool
	}{
		{"offline", "error connecting to api.github.com\ncheck your internet connection or https://githubstatus.com", true},
		{"dns", `Post "https://api.github.com/graphql": dial tcp: lookup api.github.com: no such host`, true},
		{"reset", `Post "https://api.github.com/graphql": read tcp 10.0.0.2:5123->140.82.121.6:443: read: connection reset by peer`, true},
		{"timeout", `Post "https://api.github.com/graphql": net/http: TLS handshake timeout`, true},
		{"bad gateway", "HTTP 502: Bad Gateway (https://api.github.com/graphql)", true},
		{"unavailable", "non-200 OK status code: 503 Service Unavailable body: \"\"", true},
		{"graphql timeout", "GraphQL: Something went wrong while executing your query. This may be the result of a timeout, or it could be a GitHub bug.", true},
		{"method", "GraphQL: Squash merges are not allowed on this repository. (mergePullRequest)", false},
		{"head moved", "GraphQL: Head branch was modified. Review and try the merge again. (mergePullRequest)", false},
		{"rules", "X Pull request o/r#7 is not mergeable: the base branch policy prohibits the merge.", false},
		{"forbidden", "HTTP 403: Resource not accessible by integration (https://api.github.com/graphql)", false},
		{"unknown", "something new", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := newFake(t, map[string]string{"'pr merge '*": "!" + tc.stderr})
			err := c.Merge(ctx, 7, "squash", "abc")
			if err == nil || !strings.Contains(err.Error(), strings.SplitN(tc.stderr, "\n", 2)[0]) {
				t.Fatalf("merge error %v, want gh's stderr %q", err, tc.stderr)
			}
			if got := Transient(err); got != tc.want {
				t.Errorf("Transient(%v) = %v, want %v", err, got, tc.want)
			}
		})
	}
	t.Run("killed", func(t *testing.T) {
		if !Transient(&sh.Error{Cmd: "gh pr merge", Code: -1, Err: errors.New("signal: killed")}) {
			t.Error("a gh killed at the timeout counts as GitHub's answer")
		}
	})
	t.Run("deadline", func(t *testing.T) {
		if !Transient(fmt.Errorf("merge: %w", context.DeadlineExceeded)) {
			t.Error("a deadline counts as GitHub's answer")
		}
	})
}

func TestReads(t *testing.T) {
	gh, _ := newFake(t, map[string]string{
		"'pr list --state open --limit 5 --json number,title,state,headRefName,url'": `[{"number":3,"title":"T","state":"OPEN","headRefName":"x"}]`,
		"'pr diff 3'": "diff --git a/x b/x\n",
		"'issue list --state all --limit 2 --json number,title,state,url,author'":    `[{"number":9,"title":"I"}]`,
		"'issue view 9 --json number,title,body,state,url,closedAt,author,comments'": `{"number":9,"body":"b","comments":[{"body":"c"}]}`,
	})
	if prs, err := gh.PRList(ctx, "open", 5); err != nil || len(prs) != 1 || prs[0].HeadRefName != "x" {
		t.Errorf("PRList: %+v %v", prs, err)
	}
	if d, err := gh.PRDiff(ctx, 3); err != nil || !strings.HasPrefix(d, "diff --git") {
		t.Errorf("PRDiff: %q %v", d, err)
	}
	if is, err := gh.IssueList(ctx, "all", 2); err != nil || len(is) != 1 || is[0].Title != "I" {
		t.Errorf("IssueList: %+v %v", is, err)
	}
	if is, err := gh.IssueView(ctx, 9); err != nil || is.Body != "b" || len(is.Comments) != 1 {
		t.Errorf("IssueView: %+v %v", is, err)
	}
}
