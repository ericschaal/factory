package agent

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/container"
)

// SignIn is how one provider's CLI signs in for container runs: where its
// sign-in is kept, the command that makes it and the one that checks it.
// The CLIs keep their sign-ins differently, and the runs read them so
// (docs/containers.md), each in a docker volume: Claude's is a long-lived
// token the runs mount read-only; agy's is a ~/.gemini the runs copy in;
// Codex's is a home the runs copy in and write back, since its refresh
// supersedes an old copy. `factory login` and the checks at start hide that
// difference.
type SignIn struct {
	Provider string
	// Volume holds the sign-in, mounted at Target; "" for none.
	Volume, Target string
	// Root runs the CLI as root with the agent's home: agy's volume is
	// written and read as root, as the step that copies it into a run does.
	Root bool
	// Login signs in, interactively; Status exits 0 when signed in.
	Login, Status []string
	// Token, for a login that prints a token to keep rather than writing
	// one (Claude's): the variable runs set from it. The login runs without
	// the volume, and the pasted token is stored in it.
	Token string
}

// Providers are the providers whose CLIs factory login signs in.
var Providers = []string{"claude", "agy", "codex"}

// SignInFor is provider's SignIn under c.
func SignInFor(provider string, c config.Containers) (SignIn, error) {
	switch provider {
	case "claude":
		return SignIn{Provider: provider, Volume: c.ClaudeAuthVolume, Target: container.ClaudeAuthTarget, Token: "CLAUDE_CODE_OAUTH_TOKEN",
			Login: []string{"claude", "setup-token"}, Status: container.WithClaudeToken("claude", "auth", "status")}, nil
	case "agy":
		return SignIn{Provider: provider, Volume: c.AgyAuthVolume, Target: container.AgyHomeTarget, Root: true,
			Login: []string{"agy", "login", "--no-browser"}, Status: []string{"agy", "login", "--status"}}, nil
	case "codex":
		return SignIn{Provider: provider, Volume: c.CodexAuthVolume, Target: container.CodexHomeTarget,
			Login: []string{"codex", "login", "--device-auth"}, Status: []string{"codex", "login", "status"}}, nil
	}
	return SignIn{}, fmt.Errorf("no sign-in for provider %q: want one of %s", provider, strings.Join(Providers, ", "))
}

// LoginName is the name of the container provider's login runs in, so a
// cancelled one, or one a killed login left, can be removed by name.
func LoginName(provider string) string { return "factory-login-" + provider }

// LoginArgs are the docker arguments that run s's login in image, attached
// to the terminal when tty. Ctrl-C has to stop a login waiting on the
// browser, which a CLI does not do on its own in a container: as its first
// process it ignores the signal, and one with its own screen (claude) reads
// the key as input. So the CLI runs under --init, and on a terminal Ctrl-C
// is docker's detach key: docker lets go of the container, and the caller
// removes it (LoginName). It has no factory-home label: a starting
// dispatcher's sweep would remove a login under way.
func LoginArgs(s SignIn, image string, tty bool) ([]string, error) {
	attach := []string{"--interactive"}
	if tty {
		attach = []string{"-it", "--detach-keys", "ctrl-c"}
	}
	return s.args(image, LoginName(s.Provider), attach, s.Login, false)
}

// StatusArgs are the docker arguments that check s in image, in a container
// named name: the command exits 0 when the CLI finds a sign-in. That is a
// sign-in present, not proven: claude's says yes to a revoked token.
func StatusArgs(s SignIn, image, name string) ([]string, error) {
	return s.args(image, name, nil, s.Status, true)
}

func (s SignIn) args(image, name string, extra, cmd []string, check bool) ([]string, error) {
	if image == "" || len(cmd) == 0 {
		return nil, errors.New("a sign-in needs an image and a command")
	}
	args := append([]string{"run", "--rm", "--init", "--name", name}, extra...)
	if s.Root {
		args = append(args, "--user", "0", "--env", "HOME=/home/agent")
	}
	switch {
	case s.Volume != "" && check:
		args = append(args, "--mount", "type=volume,src="+s.Volume+",dst="+s.Target+",readonly")
	case s.Volume != "" && s.Token == "":
		args = append(args, "--mount", "type=volume,src="+s.Volume+",dst="+s.Target)
	}
	return append(append(args, "--entrypoint", cmd[0], image), cmd[1:]...), nil
}

// TokenOf is the token a login printed, as pasted: bare or as
// VARIABLE=token; an error when it is not one: empty, or with a space or a
// line break in it.
func (s SignIn) TokenOf(pasted string) (string, error) {
	token := strings.TrimPrefix(strings.TrimSpace(pasted), s.Token+"=")
	if token == "" || strings.ContainsAny(token, " \t\r\n") {
		return "", errors.New("that is not a token: paste the one line the login printed")
	}
	return token, nil
}

// Used are the providers of Providers that cfgs name a model of, in order.
func Used(cfgs ...*config.Repo) []string {
	var out []string
	for _, p := range Providers {
		if slices.ContainsFunc(cfgs, func(c *config.Repo) bool { return c.Models.Uses(p) }) {
			out = append(out, p)
		}
	}
	return out
}
