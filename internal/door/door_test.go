package door

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/github"
)

// fakeBacklog records what reached it.
type fakeBacklog struct {
	shown []string
	filed []string
}

func (f *fakeBacklog) List(context.Context, string, string) ([]beads.Bead, error) {
	return []beads.Bead{{ID: "c-1", Title: "A bead", Status: "open"}}, nil
}

func (f *fakeBacklog) Show(_ context.Context, id string) (*beads.Bead, error) {
	f.shown = append(f.shown, id)
	return &beads.Bead{ID: id, Title: "A bead", Description: "why"}, nil
}

func (f *fakeBacklog) Comments(context.Context, string) ([]beads.Note, error) {
	return []beads.Note{{Author: "eric", Text: "answered: CSV first"}}, nil
}

func (f *fakeBacklog) File(_ context.Context, plan []byte) (string, error) {
	f.filed = append(f.filed, string(plan))
	if strings.Contains(string(plan), "bad") {
		return "", errors.New("the plan was rejected; nothing was written")
	}
	return "id  title\nc-2 New bead\n", nil
}

func (f *fakeBacklog) Brief(context.Context) ([]byte, error) {
	return []byte(`{"purpose":"A CLI.","goals":[]}`), nil
}

func (f *fakeBacklog) SetBrief(_ context.Context, brief []byte) (string, error) {
	if strings.Contains(string(brief), "bad") {
		return "", errors.New("the brief was rejected; nothing was written")
	}
	return "Stored.", nil
}

type fakeGitHub struct{}

func (fakeGitHub) PRList(context.Context, string, int) ([]github.PRSummary, error) {
	return []github.PRSummary{{Number: 3, Title: "A PR"}}, nil
}
func (fakeGitHub) PR(context.Context, string) (*github.PR, error) {
	return &github.PR{Number: 3, Title: "A PR", Body: "body"}, nil
}
func (fakeGitHub) PRDiff(context.Context, int) (string, error) {
	return strings.Repeat("x", maxText+10), nil
}
func (fakeGitHub) CommentBodies(context.Context, int) ([]string, error) {
	return []string{"a comment"}, nil
}
func (fakeGitHub) ReviewBodies(context.Context, int) ([]string, error) {
	return []string{"a review"}, nil
}
func (fakeGitHub) IssueList(context.Context, string, int) ([]github.Issue, error) {
	return []github.Issue{{Number: 9, Title: "An issue"}}, nil
}
func (fakeGitHub) IssueView(context.Context, int) (*github.Issue, error) {
	return &github.Issue{Number: 9, Body: "issue body"}, nil
}

const (
	testPlanSchema  = `{"type":"object","properties":{"beads":{"type":"array"}}}`
	testBriefSchema = `{"type":"object","properties":{"purpose":{"type":"string"}}}`
)

// connect starts the door for b over in-memory pipes and returns a client
// session to it.
func connect(t *testing.T, b Backlog) *mcp.ClientSession {
	t.Helper()
	s, err := Server(b, fakeGitHub{}, testPlanSchema, testBriefSchema)
	if err != nil {
		t.Fatal(err)
	}
	st, ct := mcp.NewInMemoryTransports()
	ss, err := s.Connect(t.Context(), st, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ss.Close() })
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(t.Context(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

// call calls a tool and returns its text and whether it failed.
func call(t *testing.T, cs *mcp.ClientSession, name string, args any) (string, bool) {
	t.Helper()
	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	var text strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			text.WriteString(tc.Text)
		}
	}
	return text.String(), res.IsError
}

// The door offers exactly its tools: reads, filing into the Backlog, and the
// product brief.
// Nothing queues, drops, answers or writes to GitHub.
func TestTools(t *testing.T) {
	cs := connect(t, &fakeBacklog{})
	res, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	want := slices.Sorted(slices.Values(Tools))
	if !slices.Equal(names, want) {
		t.Errorf("tools %v, want %v", names, want)
	}
	for _, n := range names {
		for _, verb := range []string{"queue", "later", "approve", "drop", "answer", "close", "merge", "delete", "comment"} {
			if strings.Contains(n, verb) {
				t.Errorf("tool %s %ss", n, verb)
			}
		}
	}
}

func TestCalls(t *testing.T) {
	b := &fakeBacklog{}
	cs := connect(t, b)
	for _, tt := range []struct {
		name, tool string
		args       map[string]any
		want       string // in the text
		fails      bool
	}{
		{"list beads", "list_beads", map[string]any{}, "c-1", false},
		{"list beads, bad status", "list_beads", map[string]any{"status": "--all"}, "open, closed or all", true},
		{"show a bead with comments", "show_bead", map[string]any{"id": "c-1"}, "answered: CSV first", false},
		{"show a flag", "show_bead", map[string]any{"id": "--json"}, "not a bead id", true},
		{"file", "file_beads", map[string]any{"beads": []any{}}, "c-2 New bead", false},
		{"file rejected", "file_beads", map[string]any{"beads": []any{"bad"}}, "rejected", true},
		{"show the brief", "show_brief", map[string]any{}, "A CLI.", false},
		{"set the brief", "set_brief", map[string]any{"purpose": "A tool."}, "Stored.", false},
		{"set a bad brief", "set_brief", map[string]any{"purpose": "bad"}, "rejected", true},
		{"list PRs", "list_prs", map[string]any{"state": "merged"}, "A PR", false},
		{"list PRs, too many", "list_prs", map[string]any{"limit": 500}, "limit is 1 to 100", true},
		{"show a PR", "show_pr", map[string]any{"number": 3}, "a review", false},
		{"show PR zero", "show_pr", map[string]any{"number": 0}, "positive", true},
		{"a diff is cut", "pr_diff", map[string]any{"number": 3}, "cut at", false},
		{"list issues", "list_issues", map[string]any{}, "An issue", false},
		{"issues are never merged", "list_issues", map[string]any{"state": "merged"}, "not one this list takes", true},
		{"show an issue", "show_issue", map[string]any{"number": 9}, "issue body", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			text, failed := call(t, cs, tt.tool, tt.args)
			if failed != tt.fails || !strings.Contains(text, tt.want) {
				t.Errorf("%s(%v) = %q, failed %v; want %q, failed %v", tt.tool, tt.args, text, failed, tt.want, tt.fails)
			}
		})
	}
	if slices.Contains(b.shown, "--json") {
		t.Error("a flag reached bd")
	}
}
