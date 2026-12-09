// Package door is the planner's one way to bd and GitHub. The planner runs
// in Claude Code's sandbox, where its shell can read the repo and nothing
// else; this MCP server runs outside it, for one repo fixed when it starts,
// and offers reads of beads and GitHub, the filing of a checked plan, and the
// repo's product brief. Nothing here queues, approves, drops, answers or writes to
// GitHub.
package door

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/github"
)

// Backlog is the repo's beads.
type Backlog interface {
	List(ctx context.Context, status, label string) ([]beads.Bead, error)
	Show(ctx context.Context, id string) (*beads.Bead, error)
	Comments(ctx context.Context, id string) ([]beads.Note, error)
	// File checks a plan whole and files it into the Backlog, returning
	// what it did; a rejected plan writes nothing and its error says why.
	File(ctx context.Context, plan []byte) (string, error)
	// Brief is the repo's product brief, as JSON.
	Brief(ctx context.Context) ([]byte, error)
	// SetBrief checks a whole brief and stores it, returning what it stored;
	// a rejected brief writes nothing and its error says why.
	SetBrief(ctx context.Context, brief []byte) (string, error)
}

// GitHub is the repo's GitHub, read only.
type GitHub interface {
	PRList(ctx context.Context, state string, limit int) ([]github.PRSummary, error)
	PR(ctx context.Context, ref string) (*github.PR, error)
	PRDiff(ctx context.Context, number int) (string, error)
	CommentBodies(ctx context.Context, number int) ([]string, error)
	ReviewBodies(ctx context.Context, number int) ([]string, error)
	IssueList(ctx context.Context, state string, limit int) ([]github.Issue, error)
	IssueView(ctx context.Context, number int) (*github.Issue, error)
}

// Tools are the door's tool names, all of them.
var Tools = []string{"list_beads", "show_bead", "file_beads", "show_brief", "set_brief", "list_prs", "show_pr", "pr_diff", "list_issues", "show_issue"}

// maxText is the most text a tool returns, so one diff cannot fill the
// planner's context.
const maxText = 60000

// beadID is what a bead id looks like; anything else, such as a flag, never
// reaches bd's command line.
var beadID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

type listBeadsIn struct {
	Status string `json:"status,omitempty" jsonschema:"open (the default: not closed), closed, or all"`
}

type idIn struct {
	ID string `json:"id" jsonschema:"the bead's id"`
}

type stateIn struct {
	State string `json:"state,omitempty" jsonschema:"open (the default), closed, merged (PRs only) or all"`
	Limit int    `json:"limit,omitempty" jsonschema:"at most this many, newest first; default 30, at most 100"`
}

type numberIn struct {
	Number int `json:"number" jsonschema:"the PR's or issue's number"`
}

type bead struct {
	*beads.Bead
	Comments []beads.Note `json:"comments,omitempty"`
}

type pr struct {
	*github.PR
	Comments []string `json:"comments,omitempty"`
	Reviews  []string `json:"reviews,omitempty"`
}

// Server is the door for one repo's beads and GitHub. planSchema is the
// JSON Schema of the plan file_beads takes, briefSchema of the brief
// set_brief takes.
func Server(b Backlog, gh GitHub, planSchema, briefSchema string) (*mcp.Server, error) {
	s := mcp.NewServer(&mcp.Implementation{Name: "factory", Version: "1"}, nil)
	mcp.AddTool(s, &mcp.Tool{Name: "list_beads", Description: "List the repo's beads: id, title, status, priority, labels. A bead with no stage: label is in the Backlog; 'ready' marks one ready to join the queue once refinement checks it."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in listBeadsIn) (*mcp.CallToolResult, any, error) {
			status := ""
			switch in.Status {
			case "", "open":
			case "closed":
				status = beads.StatusClosed
			case "all":
				status = "open,in_progress,blocked,deferred,closed"
			default:
				return nil, nil, fmt.Errorf("status is open, closed or all, not %q", in.Status)
			}
			bs, err := b.List(ctx, status, "")
			return jsonResult(bs, err)
		})
	mcp.AddTool(s, &mcp.Tool{Name: "show_bead", Description: "Show one bead in full: description, design, acceptance criteria, labels, dependencies, and its comments."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in idIn) (*mcp.CallToolResult, any, error) {
			if !beadID.MatchString(in.ID) {
				return nil, nil, fmt.Errorf("%q is not a bead id", in.ID)
			}
			bd, err := b.Show(ctx, in.ID)
			if err != nil {
				return nil, nil, err
			}
			ns, err := b.Comments(ctx, in.ID)
			return jsonResult(bead{bd, ns}, err)
		})
	var schema map[string]any
	if err := json.Unmarshal([]byte(planSchema), &schema); err != nil {
		return nil, fmt.Errorf("the plan's schema: %w", err)
	}
	s.AddTool(&mcp.Tool{Name: "file_beads", InputSchema: schema,
		Description: "File and groom beads into the Backlog: the plan is checked whole against the bar and the beads that exist, and a rejected plan writes nothing; its errors say what to fix. Filing never queues a bead: refinement does, and the lead approves its risks."},
		func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			out, err := b.File(ctx, req.Params.Arguments)
			if err != nil {
				return errorResult(out + err.Error()), nil
			}
			return textResult(out), nil
		})
	mcp.AddTool(s, &mcp.Tool{Name: "show_brief", Description: "Show the repo's product brief: what the repo is for, and its goals, the focus first. Refinement rates beads and bounds its ideas by it."},
		func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
			raw, err := b.Brief(ctx)
			if err != nil {
				return nil, nil, err
			}
			return textResult(string(raw)), nil, nil
		})
	var briefIn map[string]any
	if err := json.Unmarshal([]byte(briefSchema), &briefIn); err != nil {
		return nil, fmt.Errorf("the brief's schema: %w", err)
	}
	s.AddTool(&mcp.Tool{Name: "set_brief", InputSchema: briefIn,
		Description: "Replace the repo's product brief with this one, whole: show_brief first and change only what the lead asked. It is checked first, and a rejected brief writes nothing; its errors say what to fix."},
		func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			out, err := b.SetBrief(ctx, req.Params.Arguments)
			if err != nil {
				return errorResult(err.Error()), nil
			}
			return textResult(out), nil
		})
	mcp.AddTool(s, &mcp.Tool{Name: "list_prs", Description: "List the repo's pull requests: number, title, state, branch."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in stateIn) (*mcp.CallToolResult, any, error) {
			state, limit, err := listArgs(in, "merged")
			if err != nil {
				return nil, nil, err
			}
			prs, err := gh.PRList(ctx, state, limit)
			return jsonResult(prs, err)
		})
	mcp.AddTool(s, &mcp.Tool{Name: "show_pr", Description: "Show one pull request: title, body, state, branch, checks, comments and reviews."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in numberIn) (*mcp.CallToolResult, any, error) {
			if in.Number <= 0 {
				return nil, nil, fmt.Errorf("number must be positive")
			}
			p, err := gh.PR(ctx, fmt.Sprint(in.Number))
			if err != nil {
				return nil, nil, err
			}
			out := pr{PR: p}
			if out.Comments, err = gh.CommentBodies(ctx, in.Number); err != nil {
				return nil, nil, err
			}
			out.Reviews, err = gh.ReviewBodies(ctx, in.Number)
			return jsonResult(out, err)
		})
	mcp.AddTool(s, &mcp.Tool{Name: "pr_diff", Description: "A pull request's diff."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in numberIn) (*mcp.CallToolResult, any, error) {
			if in.Number <= 0 {
				return nil, nil, fmt.Errorf("number must be positive")
			}
			d, err := gh.PRDiff(ctx, in.Number)
			if err != nil {
				return nil, nil, err
			}
			return textResult(d), nil, nil
		})
	mcp.AddTool(s, &mcp.Tool{Name: "list_issues", Description: "List the repo's GitHub issues: number, title, state, author."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in stateIn) (*mcp.CallToolResult, any, error) {
			state, limit, err := listArgs(in, "")
			if err != nil {
				return nil, nil, err
			}
			is, err := gh.IssueList(ctx, state, limit)
			return jsonResult(is, err)
		})
	mcp.AddTool(s, &mcp.Tool{Name: "show_issue", Description: "Show one GitHub issue with its comments."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in numberIn) (*mcp.CallToolResult, any, error) {
			if in.Number <= 0 {
				return nil, nil, fmt.Errorf("number must be positive")
			}
			is, err := gh.IssueView(ctx, in.Number)
			return jsonResult(is, err)
		})
	return s, nil
}

// listArgs checks a list's state (extra is one more it allows, "" for
// none) and limit, and fills in their defaults.
func listArgs(in stateIn, extra string) (string, int, error) {
	state := in.State
	switch state {
	case "":
		state = "open"
	case "open", "closed", "all":
	default:
		if extra == "" || state != extra {
			return "", 0, fmt.Errorf("state %q is not one this list takes", state)
		}
	}
	switch {
	case in.Limit == 0:
		return state, 30, nil
	case in.Limit < 0 || in.Limit > 100:
		return "", 0, fmt.Errorf("limit is 1 to 100")
	}
	return state, in.Limit, nil
}

func jsonResult(v any, err error) (*mcp.CallToolResult, any, error) {
	if err != nil {
		return nil, nil, err
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, nil, err
	}
	return textResult(string(b)), nil, nil
}

func textResult(s string) *mcp.CallToolResult {
	if len(s) > maxText {
		s = s[:maxText] + fmt.Sprintf("\n… cut at %d characters", maxText)
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}}
}

func errorResult(s string) *mcp.CallToolResult {
	r := textResult(s)
	r.IsError = true
	return r
}
