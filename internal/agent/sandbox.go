package agent

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// A run that is not confined has a shell it may use freely, so it starts in
// its agent's built-in sandbox: Claude Code's sandbox settings, agy --sandbox.
// The sandbox wraps the commands the agent runs; the agent itself keeps its
// login and its web tools. A confined run may only run the commands it is
// allowed, some of which read bd and GitHub with the lead's credentials.
func sandboxed(s Spec) bool { return !s.Confined }

// SandboxNote is what every sandboxed run is told about its sandbox: the
// agents' deny rules refuse without saying why.
const SandboxNote = "You run in a sandbox, in your own clone of the repository. " +
	"The factory pushes your branch and opens and updates the pull request for you from the result you return, " +
	"so `git push`, `gh` and `bd` are refused, your commands cannot read the lead's credentials, " +
	"and they can write only in your folder, the temp folders and the build caches. " +
	"When something is refused, do not try to work around it: finish your work in your folder, commit it there, " +
	"and say in your result what was refused if you needed it."

// credentialPaths hold the lead's GitHub, SSH and git credentials. A leading
// "~/" is the home directory.
var credentialPaths = []string{"~/.ssh", "~/.config/gh", "~/.git-credentials", "~/.config/git/credentials", "~/.netrc", "~/.gnupg",
	// The login keychain, where gh keeps its token on macOS, and its Linux
	// counterpart.
	"~/Library/Keychains", "~/.local/share/keyrings"}

// credentials is credentialPaths as absolute paths, and where gh, git and
// the keyring look instead when the XDG variables a run keeps move them.
// Each is there as it is named and with its symlinks resolved, since the
// macOS sandbox matches real paths.
func credentials() []string {
	out := []string{}
	add := func(p string) {
		for _, p := range []string{filepath.Clean(p), realPath(p)} {
			if !slices.Contains(out, p) {
				out = append(out, p)
			}
		}
	}
	if home, err := os.UserHomeDir(); err == nil {
		home = realPath(home)
		for _, p := range credentialPaths {
			add(filepath.Join(home, strings.TrimPrefix(p, "~/")))
		}
	}
	if d := os.Getenv("XDG_CONFIG_HOME"); d != "" {
		add(filepath.Join(d, "gh"))
		add(filepath.Join(d, "git", "credentials"))
	}
	if d := os.Getenv("XDG_DATA_HOME"); d != "" {
		add(filepath.Join(d, "keyrings"))
	}
	return out
}

// realPath resolves p's symlinks, keeping p when it does not exist.
func realPath(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return filepath.Clean(p)
}

// cacheDir is the build cache of sandboxed runs, in the temp folder: a run
// may not write the lead's caches, whose entries the lead's builds trust.
func cacheDir() string { return filepath.Join(realPath(os.TempDir()), "factory-cache") }

// runCaches are the variables that move a toolchain's cache out of the
// lead's home, with its folder under cacheDir.
var runCaches = [][2]string{{"GOCACHE", "go-build"}, {"GOMODCACHE", "go-mod"}, {"STATICCHECK_CACHE", "staticcheck"},
	{"GOLANGCI_LINT_CACHE", "golangci-lint"}, {"XDG_CACHE_HOME", "xdg"}}

// passedEnv are the variables of the dispatcher a sandboxed run keeps: where
// it is and how it speaks, the network's proxy and certificates, and the
// factory's own (the FACTORY_ prefix). Everything else stays behind, the
// lead's tokens and SSH agent among it.
var passedEnv = []string{"PATH", "HOME", "USER", "LOGNAME", "SHELL", "TERM", "TZ", "LANG", "LANGUAGE", "TMPDIR",
	"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME",
	"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "no_proxy", "all_proxy",
	"SSL_CERT_FILE", "SSL_CERT_DIR", "NODE_EXTRA_CA_CERTS"}

// passedPrefixes are the prefixes of more variables a sandboxed run keeps.
var passedPrefixes = []string{"LC_", "FACTORY_"}

// runEnv is a run's environment: the dispatcher's, then s.Env and extra. A
// sandboxed run gets only passedEnv and its agent's own login from the
// dispatcher's, and the runs' caches.
func runEnv(s Spec, login []string, extra ...string) []string {
	env := os.Environ()
	if sandboxed(s) {
		env = nil
		for _, kv := range os.Environ() {
			k, _, _ := strings.Cut(kv, "=")
			// The hook's variables are a confined run's, given in extra.
			if k == PolicyEnv || k == BinEnv {
				continue
			}
			if slices.Contains(passedEnv, k) || slices.Contains(login, k) ||
				slices.ContainsFunc(passedPrefixes, func(p string) bool { return strings.HasPrefix(k, p) }) {
				env = append(env, kv)
			}
		}
		for _, c := range runCaches {
			env = append(env, c[0]+"="+filepath.Join(cacheDir(), c[1]))
		}
	}
	return append(append(env, s.Env...), extra...)
}

// claudeLogin are the variables Claude Code signs in with.
var claudeLogin = []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL", "CLAUDE_CODE_OAUTH_TOKEN", "CLAUDE_CONFIG_DIR"}

// claudeSandbox is the Claude Code settings of a sandboxed run in s.Dir.
// Its commands run in Claude Code's sandbox and cannot leave it: they write
// only s.Dir, the temp folders and the runs' caches, cannot read the lead's
// credentials, may use local ports, and reach any host. Without the sandbox
// the run does not start. The file tools run outside the sandbox, so
// permission rules hold them: edits to s.Dir, reads to s.Dir (Claude Code
// lets them read the folder it starts in) and what readable names, and no
// read of the credentials.
func claudeSandbox(s Spec) string {
	// "//" makes the path absolute in a permission rule.
	under := func(tool, p string) string { return tool + "(/" + filepath.Join(p, "**") + ")" }
	dir, creds := realPath(s.Dir), credentials()
	allow, deny := []string{}, []string{}
	if slices.ContainsFunc(s.AllowedTools, isFileEdit) {
		allow = append(allow, under("Edit", dir))
	}
	for _, d := range readable(s) {
		allow = append(allow, under("Read", d))
	}
	for _, p := range creds {
		deny = append(deny, "Read(/"+p+")", under("Read", p))
	}
	b, err := json.Marshal(map[string]any{
		"sandbox": map[string]any{
			"enabled":                  true,
			"failIfUnavailable":        true,
			"allowUnsandboxedCommands": false,
			// Go and other tools check certificates with the system's trust
			// service on macOS, and the network is open anyway.
			"enableWeakerNetworkIsolation": true,
			"network":                      map[string]any{"allowLocalBinding": true, "allowedDomains": []string{"*"}},
			"filesystem":                   map[string]any{"allowWrite": []string{dir, cacheDir()}, "denyRead": creds},
		},
		"permissions": map[string]any{"allow": allow, "deny": deny},
	})
	if err != nil {
		panic(err)
	}
	return string(b)
}

// readable are the folders outside s.Dir a sandboxed run's file tools may
// read: the ones the run names, the plugin with its skills, and the temp
// folders and caches its commands write.
func readable(s Spec) []string {
	var out []string
	for _, d := range append(slices.Clone(s.AddDirs), s.PluginDir, os.TempDir(), "/tmp", cacheDir()) {
		if d == "" {
			continue
		}
		if d = realPath(d); !slices.Contains(out, d) {
			out = append(out, d)
		}
	}
	return out
}

// isFileRead reports whether an allowed-tools entry lets a run read any
// file with the tools Read rules govern: one of them with no path.
func isFileRead(tool string) bool { return slices.Contains(readFamily.tools, tool) }

// isFileEdit reports whether an allowed-tools entry lets a run edit files:
// the tools Edit rules govern, with a path or without.
func isFileEdit(tool string) bool {
	name, _, _ := strings.Cut(tool, "(")
	return slices.Contains(editFamily.tools, name)
}

// agySandbox is the agy settings of a sandboxed run in s.Dir, for agy
// --sandbox: commands run in agy's terminal sandbox without asking, and one
// that would leave it is refused, as nobody can approve it. The run may read
// any URL and what s names outside its folder, and commit: agy's sandbox
// keeps commands out of .git otherwise. s.DisallowedTools are refused.
func agySandbox(s Spec) (string, error) {
	dir := realPath(s.Dir)
	allow := []string{"read_url(*)", "write_file(" + filepath.Join(dir, ".git") + ")"}
	for _, d := range append(slices.Clone(s.AddDirs), s.PluginDir) {
		if d != "" {
			allow = append(allow, "read_file("+realPath(d)+")")
		}
	}
	deny := []string{}
	for _, r := range s.DisallowedTools {
		c, err := agyCommandRule(r)
		if err != nil {
			return "", err
		}
		deny = append(deny, c)
	}
	b, err := json.Marshal(map[string]any{
		"enableTerminalSandbox": true,
		"toolPermission":        "proceed-in-sandbox",
		"permissions":           map[string]any{"allow": allow, "deny": deny},
	})
	return string(b), err
}

// agyCommandRule is a Claude Code rule that refuses the commands starting
// with a prefix, such as "Bash(git push:*)", as agy's rule for the same.
func agyCommandRule(r string) (string, error) {
	spec, ok := strings.CutPrefix(r, "Bash(")
	spec, closed := strings.CutSuffix(spec, ")")
	prefix, star := strings.CutSuffix(spec, ":*")
	if !ok || !closed || !star || prefix == "" || strings.ContainsAny(prefix, "*()") {
		return "", fmt.Errorf("agy cannot refuse %q in a sandboxed run: only Bash(<prefix>:*) rules translate", r)
	}
	return "command(" + prefix + ")", nil
}
