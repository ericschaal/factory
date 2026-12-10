package agent

import (
	"slices"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/config"
)

var testContainers = config.Containers{ClaudeEnvFile: "/h/claude-token", AgyAuthVolume: "agy-vol", CodexAuthVolume: "codex-vol"}

// A login runs under --init and, on a terminal, with Ctrl-C as the detach
// key, so Ctrl-C stops it; by a name it can be removed by, with its
// sign-in where runs read it.
func TestLoginArgs(t *testing.T) {
	for name, c := range map[string]struct {
		provider string
		tty      bool
		want     []string // in order, among the args
		not      []string
	}{
		"claude": {provider: "claude", tty: true,
			want: []string{"run", "--rm", "--init", "--name", "factory-login-claude", "-it", "--detach-keys", "ctrl-c", "--entrypoint", "claude", "img", "setup-token"},
			not:  []string{"--env-file", "--mount", "--user", "--label"}},
		"agy": {provider: "agy", tty: true,
			want: []string{"--init", "-it", "--user", "0", "--mount", "type=volume,src=agy-vol,dst=/home/agent/.gemini", "--entrypoint", "agy", "img", "login", "--no-browser"}},
		"codex, no terminal": {provider: "codex",
			want: []string{"--init", "--interactive", "--mount", "type=volume,src=codex-vol,dst=/home/agent/.codex", "--entrypoint", "codex", "img", "login", "--device-auth"},
			not:  []string{"-it", "--detach-keys", "--user"}},
	} {
		t.Run(name, func(t *testing.T) {
			s, err := SignInFor(c.provider, testContainers)
			if err != nil {
				t.Fatal(err)
			}
			got, err := LoginArgs(s, "img", c.tty)
			if err != nil {
				t.Fatal(err)
			}
			if !inOrder(got, c.want) {
				t.Errorf("LoginArgs = %q, want %q in order", got, c.want)
			}
			for _, n := range c.not {
				if slices.Contains(got, n) {
					t.Errorf("LoginArgs = %q, want no %q", got, n)
				}
			}
		})
	}
}

// A check reads the sign-in the way runs do: Claude's token file as env.
func TestStatusArgs(t *testing.T) {
	for name, c := range map[string]struct {
		provider string
		want     []string
	}{
		"claude": {"claude", []string{"--init", "--name", "check-1", "--env-file", "/h/claude-token", "--entrypoint", "claude", "img", "auth", "status"}},
		"agy":    {"agy", []string{"--user", "0", "--mount", "type=volume,src=agy-vol,dst=/home/agent/.gemini", "agy", "img", "login", "--status"}},
		"codex":  {"codex", []string{"--mount", "type=volume,src=codex-vol,dst=/home/agent/.codex", "codex", "img", "login", "status"}},
	} {
		t.Run(name, func(t *testing.T) {
			s, err := SignInFor(c.provider, testContainers)
			if err != nil {
				t.Fatal(err)
			}
			got, err := StatusArgs(s, "img", "check-1")
			if err != nil {
				t.Fatal(err)
			}
			if !inOrder(got, c.want) || slices.Contains(got, "-it") || slices.Contains(got, "--label") {
				t.Errorf("StatusArgs = %q, want %q in order, no terminal, no label", got, c.want)
			}
		})
	}
}

func TestSignInForUnknown(t *testing.T) {
	if _, err := SignInFor("gpt", testContainers); err == nil || !strings.Contains(err.Error(), "claude, agy, codex") {
		t.Errorf("SignInFor(gpt) = %v, want an error naming the providers", err)
	}
}

func TestTokenLine(t *testing.T) {
	s, _ := SignInFor("claude", testContainers)
	for name, c := range map[string]struct {
		in, want string
	}{
		"bare":          {"sk-ant-oat01-abc\n", "CLAUDE_CODE_OAUTH_TOKEN=sk-ant-oat01-abc\n"},
		"as a variable": {"  CLAUDE_CODE_OAUTH_TOKEN=sk-ant-oat01-abc ", "CLAUDE_CODE_OAUTH_TOKEN=sk-ant-oat01-abc\n"},
		"empty":         {"\n", ""},
		"two words":     {"sk-ant abc", ""},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := s.TokenLine(c.in)
			if got != c.want || (err == nil) != (c.want != "") {
				t.Errorf("TokenLine(%q) = %q, %v; want %q", c.in, got, err, c.want)
			}
		})
	}
}

func TestUsed(t *testing.T) {
	repo := func(implement ...string) *config.Repo {
		c := config.DefaultRepo()
		c.Models = config.Models{Implement: implement}
		return c
	}
	got := Used(repo("codex:gpt-6.2-sol"), repo("claude:claude-opus-5-5", "codex:x"))
	if want := []string{"claude", "codex"}; !slices.Equal(got, want) {
		t.Errorf("Used = %q, want %q", got, want)
	}
}

// inOrder reports whether want appears in got in order, not necessarily
// next to each other.
func inOrder(got, want []string) bool {
	i := 0
	for _, g := range got {
		if i < len(want) && g == want[i] {
			i++
		}
	}
	return i == len(want)
}
