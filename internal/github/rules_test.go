package github

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
)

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

func TestBranchRulesForbidden(t *testing.T) {
	const upgrade = `{"message":"Upgrade to GitHub Pro or make this repository public to enable this feature."}`
	const denied = `{"message":"Resource not accessible by integration"}`
	for _, tc := range []struct {
		name, rules, protection string
		want                    *Rules
	}{
		{"plan excludes both", upgrade, upgrade, &Rules{MergeMethods: []string{"squash", "merge"}}},
		{"rules inaccessible", denied, upgrade, nil},
		{"protection inaccessible", "", denied, nil},
		{"rules still apply", "", upgrade, &Rules{MergeMethods: []string{"squash", "merge"}, RequiredChecks: []string{"go"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			route := rulesRoute(func() (int, string) { return 403, tc.protection })
			gh := fake(t, func(path string) (int, string) {
				if path == "/repos/o/r/rules/branches/main" && tc.rules != "" {
					return 403, tc.rules
				}
				return route(path)
			})
			got, err := gh.BranchRules(ctx, "main")
			if tc.want == nil {
				if got != nil || err == nil || !strings.Contains(err.Error(), "403") {
					t.Fatalf("got %+v, %v, want HTTP 403", got, err)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %+v, %v, want %+v", got, err, tc.want)
			}
		})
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
