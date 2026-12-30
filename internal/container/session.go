package container

import (
	"fmt"
	"regexp"
)

// Where a live session (factory plan) finds its factory tools: two named
// pipes in the run volume. The firewall keeps containers off the host, so
// the host reaches in: the session's MCP server command is RelayCmd, and the
// host joins the tool server's stdin and stdout to the pipes with
// RelayRequestsArgs and RelayResponsesArgs. No port, no socket mount.
const (
	relayDir       = WorkDir + "/.door"
	relayRequests  = relayDir + "/requests"
	relayResponses = relayDir + "/responses"
)

// SessionDetachKeys replaces docker's detach keys, whose default starts
// with Ctrl-P, a key Claude Code uses.
const SessionDetachKeys = "ctrl-^,ctrl-^"

// RelayCmd is the MCP server command of a session in a container: it copies
// its stdin to the requests pipe and the responses pipe to its stdout.
func RelayCmd() []string {
	return []string{"sh", "-c", `cat ` + relayResponses + ` & cat > ` + relayRequests + `; kill $! 2>/dev/null`}
}

// RelayRequestsArgs prints, from the running container name, what RelayCmd
// was sent: the tool server's stdin.
func RelayRequestsArgs(name string) ([]string, error) {
	if !IsAgentName(name) {
		return nil, fmt.Errorf("container %q: not a run's agent container", name)
	}
	return []string{"exec", name, "cat", relayRequests}, nil
}

// RelayResponsesArgs sends its stdin, the tool server's stdout, to RelayCmd
// in the running container name.
func RelayResponsesArgs(name string) ([]string, error) {
	if !IsAgentName(name) {
		return nil, fmt.Errorf("container %q: not a run's agent container", name)
	}
	return []string{"exec", "--interactive", name, "sh", "-c", "cat > " + relayResponses}, nil
}

// claudeConfigDir is Claude Code's config in the run volume (CLAUDE_CONFIG_DIR).
const claudeConfigDir = WorkDir + "/.claude-config"

// ClaudeConfigVar sets Claude Code's config folder in a run's container: in
// the run volume, so a later run's --resume finds its sessions.
const ClaudeConfigVar = "CLAUDE_CONFIG_DIR=" + claudeConfigDir

// Claude Code's settings for a live session, so it opens straight into the
// conversation: a new config folder otherwise shows the theme picker, asks
// to trust the clone and to confirm the permission mode.
const (
	SessionClaudeJSON   = `{"hasCompletedOnboarding":true,"projects":{"` + RepoDir + `":{"hasTrustDialogAccepted":true}}}`
	SessionSettingsJSON = `{"skipDangerousModePermissionPrompt":true}`
)

// sessionSeedScript makes the relay's pipes and writes Claude Code's
// settings ($1 .claude.json, $2 settings.json) in the run volume.
const sessionSeedScript = `set -eu
mkdir -p ` + relayDir + ` ` + claudeConfigDir + `
rm -f ` + relayRequests + ` ` + relayResponses + `
mkfifo ` + relayRequests + ` ` + relayResponses + `
printf '%s\n' "$1" > ` + claudeConfigDir + `/.claude.json
printf '%s\n' "$2" > ` + claudeConfigDir + `/settings.json`

// SessionSeedArgs readies the run volume for a live session: the relay's
// pipes, and the settings that skip Claude Code's first-run screens.
func SessionSeedArgs(s Step) ([]string, error) {
	return s.args("session-seed", stepOpts{rw: true}, sessionSeedScript, SessionClaudeJSON, SessionSettingsJSON)
}

var sessionIDRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// transcriptScript prints the transcript of Claude Code's session $1: its
// own, or with $2 "subagents" those of its subagents, one after another.
const transcriptScript = `set -eu
cd ` + claudeConfigDir + `/projects 2>/dev/null || exit 0
if [ "$2" = subagents ]; then
  for f in ./*/"$1"/subagents/*.jsonl; do [ -f "$f" ] && [ ! -L "$f" ] && cat "$f"; done
else
  for f in ./*/"$1".jsonl; do [ -f "$f" ] && [ ! -L "$f" ] && cat "$f"; done
fi
exit 0`

// TranscriptArgs prints the transcript of the Claude Code session in the
// run volume, or of its subagents, from a container with no network and the
// volume read-only: it leaves as a stream the host writes to a file it
// names, never as files.
func TranscriptArgs(s Step, session string, subagents bool) ([]string, error) {
	if !sessionIDRe.MatchString(session) {
		return nil, fmt.Errorf("session %q: not a session id", session)
	}
	which := "session"
	if subagents {
		which = "subagents"
	}
	return s.args("transcript", stepOpts{}, transcriptScript, session, which)
}
