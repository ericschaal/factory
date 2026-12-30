package container

import "fmt"

// Where agy's home lives: a subfolder of the run volume, mounted as the
// agent's ~/.gemini, so a later run of the session finds its conversation.
const (
	AgyHome       = "agy-home"
	AgyHomeTarget = "/home/agent/.gemini"
	authDir       = "/auth"
)

// seedScript makes agy's home in the run volume unless it exists, and copies
// the sign-in at /auth, when it is mounted, over it: every seed, so a new
// sign-in reaches a resumed run, which keeps its conversations. An empty
// sign-in is an error, not a home that never signs in. It runs as root,
// since the sign-in may belong to another user than the image's, and gives
// the home to user agent.
const seedScript = `set -eu
h=` + WorkDir + `/` + AgyHome + `
if [ -d ` + authDir + ` ] && [ -z "$(ls -A ` + authDir + `)" ]; then
  echo "the agy sign-in volume is empty: sign in to agy into it" >&2
  exit 1
fi
mkdir -p "$h"
if [ -d ` + authDir + ` ]; then cp -a ` + authDir + `/. "$h/"; fi
chown -R agent:agent "$h"`

// SeedArgs makes agy's home in the run volume, at AgyHome, and copies the
// signed-in ~/.gemini in the volume auth over it, unless auth is "". The
// agent's container mounts the home with a SubpathMount, which needs it to
// exist. A missing auth volume would be made, empty, by docker: the caller
// checks that it exists.
func SeedArgs(s Step, auth string) ([]string, error) {
	o := stepOpts{rw: true, root: true}
	if auth != "" {
		m, err := authMount(auth, true)
		if err != nil {
			return nil, err
		}
		o.mounts = []string{m}
	}
	return s.args("seed", o, seedScript)
}

// Where Codex's home lives: a subfolder of the run volume, mounted as the
// agent's CODEX_HOME, so a later run of the session finds its thread.
const (
	CodexHome       = "codex-home"
	CodexHomeTarget = "/home/agent/.codex"
)

// codexNewer defines newer, which holds when the Codex sign-in file $1 was
// refreshed later than $2. Codex rotates the refresh token in auth.json and
// stamps last_refresh, and the copy left behind stops working, so the later
// of two is the one to keep. A file the run wrote counts only when it is a
// regular file with a refresh token and a last_refresh that is not in the
// future: a date ahead of the clock would win over every real refresh after
// it.
const codexNewer = `refreshed() {
  [ -f "$1" ] && [ ! -L "$1" ] || return 0
  t=$(jq -r 'select(.tokens.refresh_token | type == "string" and length > 0) | .last_refresh | sub("\\.[0-9]+"; "") | sub("\\+00:00$"; "Z") | fromdateiso8601 | floor' "$1" 2>/dev/null) || return 0
  case "$t" in ''|*[!0-9]*) return 0 ;; esac
  echo "$t"
}
newer() {
  a=$(refreshed "$1"); b=$(refreshed "$2")
  [ -n "$a" ] && [ -n "$b" ] && [ "$a" -gt "$b" ] && [ "$a" -le $(($(date +%s) + 300)) ]
}
`

// codexSeedScript makes Codex's home ($2) in the run volume unless it
// exists, owned by $3, and copies the sign-in of $1 into it: every seed, so
// a new sign-in reaches a resumed run, which keeps its threads. It keeps the
// home's own sign-in when that is the newer one, which a run whose
// write-back never happened leaves: the volume's copy is then superseded.
const codexSeedScript = `set -eu
auth=$1 home=$2
` + codexNewer + `if [ ! -f "$auth/auth.json" ]; then
  echo "the codex sign-in volume has no auth.json: sign in with factory login codex" >&2
  exit 1
fi
mkdir -p "$home"
if ! newer "$home/auth.json" "$auth/auth.json"; then
  rm -rf "$home/auth.json" "$home/.auth.json.part"
  cp "$auth/auth.json" "$home/.auth.json.part"
  mv "$home/.auth.json.part" "$home/auth.json"
fi
chmod 600 "$home/auth.json"
chown -R "$3" "$home"`

// codexSaveScript copies the run's sign-in, in Codex's home ($1), over the
// sign-in volume's ($2) when the run refreshed it, and prints saved or
// kept. The copy is checked, not the run's file, given the old file's owner
// and mode, and moved in place, so a killed step leaves the old sign-in
// whole.
const codexSaveScript = `set -eu
home=$1 auth=$2
` + codexNewer + `if [ ! -f "$home/auth.json" ] || [ -L "$home/auth.json" ] || [ ! -f "$auth/auth.json" ]; then echo kept; exit 0; fi
tmp=$(mktemp "$auth/.auth.json.XXXXXX")
trap 'rm -f "$tmp"' EXIT
cp "$home/auth.json" "$tmp"
if ! newer "$tmp" "$auth/auth.json"; then echo kept; exit 0; fi
chown "$(stat -c %u:%g "$auth/auth.json")" "$tmp"
chmod "$(stat -c %a "$auth/auth.json")" "$tmp"
mv "$tmp" "$auth/auth.json"
echo saved`

// authMount mounts the sign-in volume auth at authDir.
func authMount(auth string, readonly bool) (string, error) {
	if err := checkWord("auth volume", auth); err != nil {
		return "", err
	}
	m := "type=volume,src=" + auth + ",dst=" + authDir
	if readonly {
		m += ",readonly"
	}
	return m, nil
}

// CodexSeedArgs makes Codex's home in the run volume, at CodexHome, with the
// auth.json of the signed-in volume auth (see codexSeedScript), and fails
// when the volume has none. The agent's container mounts the home with a
// SubpathMount, which needs it to exist. A missing auth volume would be
// made, empty, by docker: the caller checks that it exists.
func CodexSeedArgs(s Step, auth string) ([]string, error) {
	m, err := authMount(auth, true)
	if err != nil {
		return nil, err
	}
	return s.args("seed", stepOpts{rw: true, root: true, mounts: []string{m}}, codexSeedScript, authDir, WorkDir+"/"+CodexHome, "agent:agent")
}

// CodexSaveArgs copies the auth.json a run's Codex refreshed back to the
// sign-in volume auth, from a container with no network and the run volume
// read-only (see ParseCodexSave). Without it the volume's refresh token,
// which Codex rotates, would be a superseded one days later.
func CodexSaveArgs(s Step, auth string) ([]string, error) {
	m, err := authMount(auth, false)
	if err != nil {
		return nil, err
	}
	return s.args("save", stepOpts{root: true, mounts: []string{m}}, codexSaveScript, WorkDir+"/"+CodexHome, authDir)
}

// ParseCodexSave reads the save step's output: whether it replaced the
// volume's sign-in.
func ParseCodexSave(b []byte) (bool, error) {
	switch string(b) {
	case "saved\n":
		return true, nil
	case "kept\n":
		return false, nil
	}
	return false, fmt.Errorf("codex save step: unexpected output %q", b)
}

// Where a run finds Claude's sign-in: a long-lived token (claude
// setup-token) alone in the file token of the sign-in volume, mounted
// read-only. It never refreshes, so every run reads the one copy.
const (
	ClaudeAuthTarget = "/factory/claude-auth"
	ClaudeTokenFile  = ClaudeAuthTarget + "/token"
)

// WithClaudeToken is cmd run with CLAUDE_CODE_OAUTH_TOKEN read from
// ClaudeTokenFile, where Claude Code looks for it.
func WithClaudeToken(cmd ...string) []string {
	return append([]string{"sh", "-c",
		`CLAUDE_CODE_OAUTH_TOKEN="$(cat ` + ClaudeTokenFile + `)" && export CLAUDE_CODE_OAUTH_TOKEN && exec "$@"`, "sh"}, cmd...)
}

// ClaudeTokenStoreArgs keeps the token on stdin as ClaudeTokenFile in the
// volume auth, readable by the agent user alone. It runs as root, since a
// new volume's folder is root's.
func ClaudeTokenStoreArgs(image, auth string) ([]string, error) {
	if err := checkWord("image", image); err != nil {
		return nil, err
	}
	if err := checkWord("auth volume", auth); err != nil {
		return nil, err
	}
	return []string{"run", "--rm", "--interactive", "--network", "none", "--user", "0",
		"--mount", "type=volume,src=" + auth + ",dst=" + ClaudeAuthTarget, "--entrypoint", "sh", image, "-c",
		`umask 077 && cat > ` + ClaudeTokenFile + `.new && chown agent ` + ClaudeTokenFile + `.new && mv ` + ClaudeTokenFile + `.new ` + ClaudeTokenFile}, nil
}
