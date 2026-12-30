package container

import (
	"fmt"
	"regexp"
)

// Where a live session (factory plan) finds its factory tools: named pipes
// in the run volume. The firewall keeps containers off the host, so the
// host reaches in: the session's MCP server command is RelayCmd, which
// makes a pair of pipes for its connection and names the connection on the
// control pipe, where the host listens (RelayListenArgs) and joins a tool
// server's stdin and stdout to the pair (RelayInArgs, RelayOutArgs). No
// port, no socket mount. A pair per connection keeps a session that
// connects again from meeting what its last connection left.
const (
	relayDir     = WorkDir + "/.door"
	relayConnect = relayDir + "/connect"
	relayConn    = relayDir + "/c."
)

// SessionMCP is the name of a live session's MCP server, the only one it
// has; its command is RelayCmd.
const SessionMCP = "factory"

// SessionDetachKeys replaces docker's detach keys, whose default starts
// with Ctrl-P, a key the agent CLIs use.
const SessionDetachKeys = "ctrl-^,ctrl-^"

// RelayCmd is the MCP server command of a session in a container: it copies
// its stdin to its connection's requests pipe and the responses pipe to its
// stdout, and exits when either ends, so the session sees a server that
// went away on the host as closed, and can connect again.
func RelayCmd() []string {
	return []string{"sh", "-c", `exec 3<&0
c=` + relayConn + `$$
rm -f "$c.in" "$c.out"
mkfifo "$c.in" "$c.out" || exit 1
echo $$ > ` + relayConnect + `
cat <&3 > "$c.in" & in=$!
cat "$c.out" & out=$!
while kill -0 "$in" 2>/dev/null && kill -0 "$out" 2>/dev/null; do sleep 0.2; done
kill "$in" "$out" 2>/dev/null
rm -f "$c.in" "$c.out"
exit 0`}
}

var relayConnRe = regexp.MustCompile(`^[0-9]{1,10}$`)

func relayExec(name string, stdin bool, script string) ([]string, error) {
	if !IsAgentName(name) {
		return nil, fmt.Errorf("container %q: not a run's agent container", name)
	}
	args := []string{"exec"}
	if stdin {
		args = append(args, "--interactive")
	}
	return append(args, name, "sh", "-c", script), nil
}

// RelayListenArgs prints, from the running container name, the connection
// each RelayCmd names as it starts, a line each. It holds the control pipe
// open both ways, so it never ends while the container runs.
func RelayListenArgs(name string) ([]string, error) {
	return relayExec(name, false, "exec 3<>"+relayConnect+"; exec cat <&3")
}

// RelayInArgs prints what the RelayCmd of connection conn, a line
// RelayListenArgs printed, was sent: the tool server's stdin.
func RelayInArgs(name, conn string) ([]string, error) {
	if !relayConnRe.MatchString(conn) {
		return nil, fmt.Errorf("relay connection %q: not a number", conn)
	}
	return relayExec(name, false, "exec cat "+relayConn+conn+".in")
}

// RelayCloseArgs ends the RelayCmd of connection conn by opening and
// closing its responses pipe, for a connection the host does not serve: the
// session then sees the server close instead of waiting on it. It gives up
// after ten seconds without a relay there.
func RelayCloseArgs(name, conn string) ([]string, error) {
	if !relayConnRe.MatchString(conn) {
		return nil, fmt.Errorf("relay connection %q: not a number", conn)
	}
	out := relayConn + conn + ".out"
	return relayExec(name, false, `[ -p `+out+` ] || exit 0
: > `+out+` & p=$!
i=0
while kill -0 "$p" 2>/dev/null && [ "$i" -lt 50 ]; do sleep 0.2; i=$((i+1)); done
kill "$p" 2>/dev/null
exit 0`)
}

// RelayOutArgs sends its stdin, the tool server's stdout, to the RelayCmd
// of connection conn.
func RelayOutArgs(name, conn string) ([]string, error) {
	if !relayConnRe.MatchString(conn) {
		return nil, fmt.Errorf("relay connection %q: not a number", conn)
	}
	out := relayConn + conn + ".out"
	return relayExec(name, true, "[ -p "+out+" ] || exit 1; exec cat > "+out)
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

// sessionSeedScript makes the relay's control pipe and writes Claude Code's
// settings ($1 .claude.json, $2 settings.json) in the run volume.
const sessionSeedScript = `set -eu
mkdir -p ` + relayDir + ` ` + claudeConfigDir + `
rm -rf ` + relayDir + `
mkdir ` + relayDir + `
mkfifo ` + relayConnect + `
printf '%s\n' "$1" > ` + claudeConfigDir + `/.claude.json
printf '%s\n' "$2" > ` + claudeConfigDir + `/settings.json`

// SessionSeedArgs readies the run volume for a live session: the relay's
// pipes, and the settings that skip Claude Code's first-run screens.
func SessionSeedArgs(s Step) ([]string, error) {
	return s.args("session-seed", stepOpts{rw: true}, sessionSeedScript, SessionClaudeJSON, SessionSettingsJSON)
}

// Where a live Codex session finds its requirements file: a subfolder of the
// run volume, mounted at Codex's system folder.
const (
	CodexSystem       = "codex-system"
	CodexSystemTarget = "/etc/codex"
)

// Codex's settings for a live session, so it opens straight into the
// conversation: a new CODEX_HOME otherwise asks to trust the clone.
const sessionCodexConfig = `check_for_update_on_startup = false

[projects."` + RepoDir + `"]
trust_level = "trusted"
`

// sessionCodexRequirements is Codex's allowlist of MCP servers, by name and
// command: SessionMCP alone. A trusted clone's own .codex/config.toml may
// configure others, and Codex starts none that is not on the list.
var sessionCodexRequirements = fmt.Sprintf("[mcp_servers.%s.identity]\ncommand = %q\n", SessionMCP, RelayCmd()[0])

// codexSessionSeedScript writes a live Codex session's config.toml ($1) in
// Codex's home, which CodexSeedArgs made, and its requirements ($2).
const codexSessionSeedScript = `set -eu
mkdir -p ` + WorkDir + `/` + CodexSystem + `
printf '%s' "$1" > ` + WorkDir + `/` + CodexHome + `/config.toml
printf '%s' "$2" > ` + WorkDir + `/` + CodexSystem + `/requirements.toml`

// CodexSessionSeedArgs readies Codex's home in the run volume for a live
// session, which may start no MCP server but SessionMCP.
func CodexSessionSeedArgs(s Step) ([]string, error) {
	return s.args("codex-session-seed", stepOpts{rw: true}, codexSessionSeedScript, sessionCodexConfig, sessionCodexRequirements)
}

// codexTranscriptScript prints the rollout files of every Codex thread in
// the run volume, one after another: a /new, a fork and a subagent each
// have their own.
const codexTranscriptScript = `set -eu
cd ` + WorkDir + `/` + CodexHome + ` 2>/dev/null || exit 0
for d in sessions archived_sessions; do
  [ ! -d "$d" ] || find "$d" -type f -name 'rollout-*.jsonl'
done | sort | while IFS= read -r f; do cat "$f"; echo; done`

// CodexTranscriptArgs is TranscriptArgs for the Codex threads in the run
// volume.
func CodexTranscriptArgs(s Step) ([]string, error) {
	return s.args("transcript", stepOpts{}, codexTranscriptScript)
}

// transcriptScript prints the transcripts of every Claude Code session in
// the run volume, one after another: the sessions' own, or with $1
// "subagents" those of their subagents. The volume is new for each live
// session, so they are all its own: a /clear goes on under a new session id.
const transcriptScript = `set -eu
cd ` + claudeConfigDir + `/projects 2>/dev/null || exit 0
if [ "$1" = subagents ]; then
  for f in ./*/*/subagents/*.jsonl; do [ -f "$f" ] && [ ! -L "$f" ] && cat "$f"; done
else
  for f in ./*/*.jsonl; do [ -f "$f" ] && [ ! -L "$f" ] && cat "$f"; done
fi
exit 0`

// TranscriptArgs prints the transcripts of the Claude Code sessions in the
// run volume, or of their subagents, from a container with no network and
// the volume read-only: they leave as a stream the host writes to a file it
// names, never as files.
func TranscriptArgs(s Step, subagents bool) ([]string, error) {
	which := "sessions"
	if subagents {
		which = "subagents"
	}
	return s.args("transcript", stepOpts{}, transcriptScript, which)
}
