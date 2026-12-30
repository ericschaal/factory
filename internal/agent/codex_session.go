package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os/exec"
	"slices"
	"time"

	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/container"
)

// InteractiveArgs is the command a live session starts in its container
// (Interactive): Codex on the terminal, sent s's skill as the image has it,
// with every permission, since the container is the boundary: no sandbox, no
// approval and no command list. Of MCP servers it has s's only: plugins and
// apps, which would add those installed on the signed-in account, are off,
// and CodexSessionSeedArgs refuses the clone's. The clone's hooks are off
// too: Codex asks to review them before it starts. A server started for the
// session alone, not Codex's shared one, takes these settings.
func (c *Codex) InteractiveArgs(s Spec) ([]string, error) {
	if len(s.Subagents) > 0 {
		return nil, errors.New("codex takes no subagents for a live session")
	}
	prompt, err := agyPromptAt(s, container.PluginDir)
	if err != nil {
		return nil, err
	}
	args := []string{"codex", "-m", s.Model, "--dangerously-bypass-approvals-and-sandbox", "--no-daemon", "-C", container.RepoDir,
		"--disable", "plugins", "--disable", "apps", "--disable", "hooks"}
	args = append(append(args, codexShell...), codexEffort(s)...)
	for _, name := range slices.Sorted(maps.Keys(s.MCP)) {
		argv := s.MCP[name]
		if len(argv) == 0 {
			return nil, fmt.Errorf("MCP server %s has no command", name)
		}
		// JSON's strings and arrays of them are TOML's too.
		command, err := json.Marshal(argv[0])
		if err != nil {
			return nil, err
		}
		rest, err := json.Marshal(argv[1:])
		if err != nil {
			return nil, err
		}
		server := "mcp_servers." + name
		args = append(args, "-c", server+".command="+string(command), "-c", server+".args="+string(rest),
			"-c", server+".tool_timeout_sec="+codexToolTimeout)
	}
	return append(args, "--", prompt), nil
}

// codexToolTimeout, in seconds, is how long a live session waits for one
// call of an MCP tool: filing beads takes longer than Codex's default, and
// a call it gave up on may be made twice.
const codexToolTimeout = "600"

// Interactive is Container.interactive for a live Codex session, s.
func (c *Codex) Interactive(s Spec, name string, tty bool) (*exec.Cmd, error) {
	if s.Container == nil {
		return nil, errUncontained
	}
	args, err := c.InteractiveArgs(s)
	if err != nil {
		return nil, err
	}
	mounts := append(codexHome(s.Container), container.SubpathMount{Volume: container.Volume(s.Container.RunID),
		Subpath: container.CodexSystem, Target: container.CodexSystemTarget})
	return s.Container.interactive("codex", name, tty, args, codexVars, mounts)
}

// Prepare readies the volume of a live session's container, c, for
// Interactive: Codex's home with the current sign-in and the settings that
// skip its first-run screens, and what Container.prepareSession makes.
func (*Codex) Prepare(ctx context.Context, c *Container) error {
	if err := c.prepareSession(ctx, "codex", c.seedCodex); err != nil {
		return err
	}
	return c.sessionStep(ctx, container.CodexSessionSeedArgs)
}

// End saves what a live session in c leaves, once its container is gone:
// the sign-in it refreshed, and every thread in its volume, subagents' too,
// in the host file main.
func (*Codex) End(c *Container, main, _ string) error {
	return errors.Join(c.saveRefreshed(), c.keepTranscript(main, container.CodexTranscriptArgs))
}

// rolloutLine is a line of the file Codex keeps a thread in.
type rolloutLine struct {
	Timestamp time.Time `json:"timestamp"`
	Type      string    `json:"type"` // "session_meta" begins a thread, "turn_context", "event_msg", …
	Payload   struct {
		ID    string `json:"id"`    // session_meta: the thread's
		Model string `json:"model"` // turn_context
		Type  string `json:"type"`  // event_msg: "token_count", "task_complete", …
		Info  *struct {
			Total codexUsage `json:"total_token_usage"`
			Last  codexUsage `json:"last_token_usage"`
		} `json:"info"` // token_count
		RateLimits *codexLimits `json:"rate_limits"` // token_count
		Error      *struct {
			Message string `json:"message"`
			Info    any    `json:"codex_error_info"` // a name, or an object for some errors
		} `json:"error"` // task_complete, when the turn failed
	} `json:"payload"`
}

// codexLimits are the usage windows of the account as Codex last saw them.
type codexLimits struct {
	Primary   *codexWindow `json:"primary"`
	Secondary *codexWindow `json:"secondary"`
}

type codexWindow struct {
	UsedPercent float64 `json:"used_percent"`
	ResetsAt    int64   `json:"resets_at"` // unix seconds
}

// reset is when the last of the used-up windows resets, zero if none is.
func (l *codexLimits) reset() time.Time {
	var last time.Time
	if l == nil {
		return last
	}
	for _, w := range []*codexWindow{l.Primary, l.Secondary} {
		if w != nil && w.UsedPercent >= 100 && w.ResetsAt > 0 && time.Unix(w.ResetsAt, 0).After(last) {
			last = time.Unix(w.ResetsAt, 0)
		}
	}
	return last
}

func (*Codex) ReadSession(transcripts ...string) (agentrun.Result, error) {
	var r agentrun.Result
	var last lastAnswer
	var limits *codexLimits
	l := codexLog{usage: map[string]codexUsage{}}
	err := readTranscripts(transcripts, func(ln []byte) {
		var e rolloutLine
		if json.Unmarshal(ln, &e) != nil {
			return
		}
		p := e.Payload
		switch {
		case e.Type == "session_meta":
			l.thread, l.model, limits = p.ID, "", nil
		case e.Type == "turn_context":
			l.model = p.Model
		case e.Type == "event_msg" && p.Type == "token_count":
			if p.RateLimits != nil {
				limits = p.RateLimits
			}
			if p.Info == nil {
				return
			}
			before, ok := l.usage[l.thread]
			if !ok {
				// A forked thread's total counts the thread it left, which
				// has a file of its own.
				before = p.Info.Total.minus(p.Info.Last)
				l.usage[l.thread] = before
			}
			if p.Info.Total != before {
				last.add(e.Timestamp, nil)
			}
			l.recordUsage(&r, l.thread, l.model, &p.Info.Total)
		case e.Type == "event_msg" && p.Type == "task_complete" && p.Error != nil:
			if p.Error.Info != "usage_limit_exceeded" && !codexLimitRE.MatchString(p.Error.Message) {
				return
			}
			reset := limits.reset()
			if reset.IsZero() {
				// The message's time is in the container's zone, taken to be
				// the timestamp's: UTC, unless a recipe's image sets another.
				reset = codexReset(p.Error.Message, e.Timestamp)
			}
			last.add(e.Timestamp, &agentrun.LimitError{Line: p.Error.Message, Reset: reset})
		}
	})
	r.Err = last.err()
	return r, err
}
