package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// home points the home directory at a temp folder and returns it with
// symlinks resolved.
func home(t *testing.T) string {
	t.Helper()
	h, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", h)
	return h
}

func TestClaudeSandbox(t *testing.T) {
	h := home(t)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Sandbox struct {
			Enabled                      bool
			FailIfUnavailable            bool
			AllowUnsandboxedCommands     *bool
			EnableWeakerNetworkIsolation bool
			Network                      struct {
				AllowLocalBinding bool
				AllowedDomains    []string
			}
			Filesystem struct{ AllowWrite, DenyRead []string }
		}
		Permissions struct{ Allow, Deny []string }
	}
	s := Spec{Dir: dir, AddDirs: []string{"/r"}, PluginDir: "/p", AllowedTools: []string{"Read", "Edit", "Write", "Bash"}}
	if err := json.Unmarshal([]byte(claudeSandbox(s)), &got); err != nil {
		t.Fatal(err)
	}
	sb := got.Sandbox
	if !sb.Enabled || !sb.FailIfUnavailable || sb.AllowUnsandboxedCommands == nil || *sb.AllowUnsandboxedCommands {
		t.Errorf("the run could start or run a command outside the sandbox: %+v", sb)
	}
	if !sb.Network.AllowLocalBinding || !slices.Equal(sb.Network.AllowedDomains, []string{"*"}) {
		t.Errorf("network = %+v, want local ports and every host", sb.Network)
	}
	if want := []string{dir, cacheDir()}; !slices.Equal(sb.Filesystem.AllowWrite, want) {
		t.Errorf("allowWrite = %q, want %q", sb.Filesystem.AllowWrite, want)
	}
	for _, p := range []string{".ssh", ".config/gh", "Library/Keychains", ".netrc"} {
		p = filepath.Join(h, p)
		if !slices.Contains(sb.Filesystem.DenyRead, p) {
			t.Errorf("commands may read %s: denyRead = %q", p, sb.Filesystem.DenyRead)
		}
		if !slices.Contains(got.Permissions.Deny, "Read(/"+p+")") || !slices.Contains(got.Permissions.Deny, "Read(/"+p+"/**)") {
			t.Errorf("the Read tool may read %s: deny = %q", p, got.Permissions.Deny)
		}
	}
	// The file tools edit the run's folder and read, outside it, only what
	// the run names, the plugin, temp and the caches.
	tmp := realPath(os.TempDir())
	want := []string{"Edit(/" + dir + "/**)", "Read(//r/**)", "Read(//p/**)", "Read(/" + tmp + "/**)"}
	// On Linux the temp folder is /tmp itself.
	if realPath("/tmp") != tmp {
		want = append(want, "Read(/"+realPath("/tmp")+"/**)")
	}
	want = append(want, "Read(/"+cacheDir()+"/**)")
	if !slices.Equal(got.Permissions.Allow, want) {
		t.Errorf("allow = %q, want %q", got.Permissions.Allow, want)
	}

	// A run with no file-editing tool gets no rule that lets it edit.
	s.AllowedTools = []string{"Read", "Bash"}
	if err := json.Unmarshal([]byte(claudeSandbox(s)), &got); err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(got.Permissions.Allow, func(r string) bool { return strings.HasPrefix(r, "Edit(") }) {
		t.Errorf("a run without Edit may edit: %q", got.Permissions.Allow)
	}
}

// Credentials are denied where the XDG variables a run keeps move them, and
// by the real path of one that is a symlink.
func TestCredentialsElsewhere(t *testing.T) {
	h := home(t)
	elsewhere, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(h, ".config"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(h, ".config", "gh")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CONFIG_HOME", "/x/cfg")
	t.Setenv("XDG_DATA_HOME", "/x/data")
	var got struct {
		Sandbox struct {
			Filesystem struct{ DenyRead []string }
		}
		Permissions struct{ Deny []string }
	}
	if err := json.Unmarshal([]byte(claudeSandbox(Spec{Dir: t.TempDir()})), &got); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{filepath.Join(h, ".config", "gh"), elsewhere, "/x/cfg/gh", "/x/cfg/git/credentials", "/x/data/keyrings"} {
		if !slices.Contains(got.Sandbox.Filesystem.DenyRead, p) {
			t.Errorf("commands may read %s: denyRead = %q", p, got.Sandbox.Filesystem.DenyRead)
		}
		if !slices.Contains(got.Permissions.Deny, "Read(/"+p+"/**)") {
			t.Errorf("the Read tool may read %s: deny = %q", p, got.Permissions.Deny)
		}
	}
}

func TestAgySandbox(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := Spec{Dir: dir, AddDirs: []string{"/r"}, PluginDir: "/p", DisallowedTools: []string{"Bash(git push:*)", "Bash(gh:*)"}}
	raw, err := agySandbox(s)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		EnableTerminalSandbox bool
		ToolPermission        string
		Permissions           struct{ Allow, Deny []string }
	}
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatal(err)
	}
	if !got.EnableTerminalSandbox || got.ToolPermission != "proceed-in-sandbox" {
		t.Errorf("commands are not held to the sandbox: %s", raw)
	}
	if want := []string{"read_url(*)", "write_file(" + dir + "/.git)", "read_file(/r)", "read_file(/p)"}; !slices.Equal(got.Permissions.Allow, want) {
		t.Errorf("allow = %q, want %q", got.Permissions.Allow, want)
	}
	if want := []string{"command(git push)", "command(gh)"}; !slices.Equal(got.Permissions.Deny, want) {
		t.Errorf("deny = %q, want %q", got.Permissions.Deny, want)
	}

	for _, rule := range []string{"Bash(git push)", "Read(/x)", "Bash(git * push:*)", "Bash(:*)"} {
		t.Run(rule, func(t *testing.T) {
			s.DisallowedTools = []string{rule}
			if raw, err := agySandbox(s); err == nil {
				t.Errorf("a rule agy cannot express was dropped: %s", raw)
			}
		})
	}
}

func TestRunEnv(t *testing.T) {
	for k, v := range map[string]string{"GH_TOKEN": "t", "GITHUB_TOKEN": "t", "SSH_AUTH_SOCK": "/s", "GEMINI_API_KEY": "k",
		PolicyEnv: "/other/run.policy.json", BinEnv: "/other/factory",
		"ANTHROPIC_API_KEY": "a", "FACTORY_HOME": "/f", "LC_ALL": "C", "LANG": "C", "GOCACHE": "/lead/cache"} {
		t.Setenv(k, v)
	}
	has := func(env []string, kv string) bool { return slices.Contains(env, kv) }
	named := func(env []string, k string) bool {
		return slices.ContainsFunc(env, func(kv string) bool { return strings.HasPrefix(kv, k+"=") })
	}

	env := runEnv(Spec{Env: []string{"FACTORY_RUN_ID=r1"}}, claudeLogin, "X=1")
	for _, k := range []string{"GH_TOKEN", "GITHUB_TOKEN", "SSH_AUTH_SOCK", "GEMINI_API_KEY", PolicyEnv, BinEnv} {
		if named(env, k) {
			t.Errorf("a sandboxed run has %s", k)
		}
	}
	for _, kv := range []string{"ANTHROPIC_API_KEY=a", "FACTORY_HOME=/f", "LC_ALL=C", "LANG=C", "FACTORY_RUN_ID=r1", "X=1",
		"GOCACHE=" + filepath.Join(cacheDir(), "go-build")} {
		if !has(env, kv) {
			t.Errorf("a sandboxed run lacks %s", kv)
		}
	}
	if !named(env, "PATH") || !named(env, "HOME") {
		t.Errorf("a sandboxed run lacks PATH or HOME: %q", env)
	}
	if has(env, "GOCACHE=/lead/cache") {
		t.Error("a sandboxed run writes the lead's build cache")
	}
	if env := runEnv(Spec{}, nil); named(env, "ANTHROPIC_API_KEY") {
		t.Error("a run has another agent's login")
	}

	// A confined run reads bd and GitHub with the lead's credentials, and is
	// given its hook's variables.
	env = runEnv(Spec{Confined: true}, nil, PolicyEnv+"=/p.json")
	if !has(env, "GH_TOKEN=t") || !has(env, "GOCACHE=/lead/cache") || env[len(env)-1] != PolicyEnv+"=/p.json" {
		t.Errorf("a confined run lost the dispatcher's environment: %q", env)
	}
}
