package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/container"
	"github.com/ericschaal/factory/internal/dispatch"
	"github.com/ericschaal/factory/internal/sh"
)

type loginCmd struct {
	Provider string `arg:"" optional:"" enum:"claude,agy,codex," default:"" help:"claude, agy or codex. Without one, --status checks every provider your repos use."`
	Status   bool   `help:"Only check the sign-in, and change nothing."`
}

func (c loginCmd) Run(ctx context.Context) error {
	if c.Provider == "" && !c.Status {
		return errors.New("name the provider to sign in to: factory login claude|agy|codex (or factory login --status)")
	}
	g, repos, err := load(true)
	if err != nil {
		return err
	}
	if _, err := container.PinContext(ctx, container.Docker{}); err != nil {
		return fmt.Errorf("pinning the docker context: %w", err)
	}
	ws := dispatch.NewDockerWorkspace(g.Containers)
	if err := repos[0].LoadRules(ctx); err != nil {
		return fmt.Errorf("reading %s's default branch from GitHub, to build the image the login runs in: %w", repos[0].Name, err)
	}
	image, err := ws.Image(ctx, repos[0])
	if err != nil {
		return fmt.Errorf("building the image the login runs in: %w", err)
	}
	if c.Status {
		providers := []string{c.Provider}
		if c.Provider == "" {
			providers = agent.Used(repoConfigs(repos)...)
		}
		return checkSignIns(ctx, g.Containers, image, providers, os.Stdout)
	}
	s, err := agent.SignInFor(c.Provider, g.Containers)
	if err != nil {
		return err
	}
	if err := login(ctx, s, image); err != nil {
		return err
	}
	return checkSignIns(ctx, g.Containers, image, []string{c.Provider}, os.Stdout)
}

// login runs s's login in image on this terminal; Ctrl-C cancels it and
// removes its container (agent.LoginArgs).
func login(ctx context.Context, s agent.SignIn, image string) error {
	args, err := agent.LoginArgs(s, image, isTerminal(os.Stdin))
	if err != nil {
		return err
	}
	name := agent.LoginName(s.Provider)
	_ = removeContainer(name) // one a killed login left
	fmt.Printf("Signing in to %s in a factory container. Ctrl-C cancels.\n", s.Provider)
	if err := dockerAttached(ctx, name, args); err != nil {
		return fmt.Errorf("%s login: %w", s.Provider, err)
	}
	if s.Token == "" {
		return nil
	}
	fmt.Print("Paste the token it printed, then Enter: ")
	line, err := readLine(ctx, os.Stdin)
	if err != nil {
		return err
	}
	token, err := s.TokenOf(line)
	if err != nil {
		return err
	}
	return storeToken(ctx, s, image, token)
}

// storeToken keeps token in s's sign-in volume, where runs read it.
func storeToken(ctx context.Context, s agent.SignIn, image, token string) error {
	args, err := container.ClaudeTokenStoreArgs(image, s.Volume)
	if err != nil {
		return err
	}
	if err := (container.Docker{}).RunInput(ctx, strings.NewReader(token+"\n"), args...); err != nil {
		return fmt.Errorf("keeping the token in the volume %s: %w", s.Volume, err)
	}
	return nil
}

// moveLegacyToken moves Claude's token from the file it was kept in before
// it moved to its sign-in volume, when the volume does not exist yet. It
// leaves the file, for the lead to delete.
func moveLegacyToken(ctx context.Context, s agent.SignIn, image string, out io.Writer) error {
	file := config.LegacyClaudeTokenFile()
	b, err := os.ReadFile(file)
	if err != nil {
		return nil //nolint:nilerr // no file, nothing to move
	}
	ok, err := container.Docker{}.VolumeExists(ctx, s.Volume)
	if err != nil || ok {
		return err
	}
	for line := range strings.Lines(string(b)) {
		if !strings.HasPrefix(line, s.Token+"=") {
			continue
		}
		token, err := s.TokenOf(line)
		if err != nil {
			return fmt.Errorf("%s: %w", file, err)
		}
		if err := storeToken(ctx, s, image, token); err != nil {
			return err
		}
		fmt.Fprintf(out, "moved Claude's token from %s into the volume %s; you can delete the file\n", file, s.Volume)
		return nil
	}
	return nil
}

// checkSignIns checks each of providers' sign-ins in image, the way runs
// read them, and says which are signed in. It fails naming each that is not,
// with why and the command that signs it in.
func checkSignIns(ctx context.Context, c config.Containers, image string, providers []string, out io.Writer) error {
	var bad []string
	for _, p := range providers {
		s, err := agent.SignInFor(p, c)
		if err != nil {
			return err
		}
		if s.Token != "" {
			if err := moveLegacyToken(ctx, s, image, out); err != nil {
				fmt.Fprintf(out, "%s: moving its old token file: %v\n", p, err)
			}
		}
		if err := checkSignIn(ctx, s, image); err != nil {
			fmt.Fprintf(out, "no    %s: %v\n", p, err)
			bad = append(bad, fmt.Sprintf("%s (%v): factory login %s", p, err, p))
			continue
		}
		fmt.Fprintf(out, "ok    %s signed in\n", p)
	}
	if len(bad) > 0 {
		return fmt.Errorf("not signed in: %s", strings.Join(bad, "; "))
	}
	return nil
}

func checkSignIn(ctx context.Context, s agent.SignIn, image string) error {
	if s.Volume != "" {
		ok, err := container.Docker{}.VolumeExists(ctx, s.Volume)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("no sign-in volume %s", s.Volume)
		}
	}
	name := fmt.Sprintf("factory-signin-check-%s-%d-%d", s.Provider, os.Getpid(), time.Now().UnixNano())
	args, err := agent.StatusArgs(s, image, name)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	_, err = container.Docker{}.Output(ctx, args...)
	if err == nil {
		return nil
	}
	_ = removeContainer(name) // one a timeout left running
	if se, ok := errors.AsType[*sh.Error](err); ok && notSignedIn(se.Code) {
		return errors.New("its CLI finds no sign-in")
	}
	return fmt.Errorf("could not ask its CLI: %w", err)
}

// notSignedIn reports whether docker run's exit code is the CLI's own
// failure, not docker's: docker uses 125 for itself, 126 and 127 for a
// command it could not run, and above for a signal.
func notSignedIn(code int) bool { return code > 0 && code < 125 }

// dockerAttached runs docker with args on this terminal, for container
// name. A container still there when docker returns was let go by Ctrl-C,
// the login's detach key, and is removed; so is one whose login ctx ended
// first (the factory was told to stop), which ends the docker CLI too.
func dockerAttached(ctx context.Context, name string, args []string) error {
	env, err := container.HostEnv(os.Environ(), nil)
	if err != nil {
		return err
	}
	cmd := exec.Command("docker", args...)
	cmd.Env, cmd.Stdin, cmd.Stdout, cmd.Stderr = env, os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if containerExists(name) {
			_ = removeContainer(name)
			return errors.New("cancelled")
		}
		return err
	case <-ctx.Done():
		_ = removeContainer(name)
		<-done //nolint:errcheck // docker exits once its container is gone; that says nothing new
		return errors.New("cancelled")
	}
}

func containerExists(name string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, err := container.Docker{}.Output(ctx, "container", "inspect", "--format", "{{.Name}}", name)
	return err == nil
}

// removeContainer removes container name, running or not.
func removeContainer(name string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, err := container.Docker{}.Output(ctx, "rm", "--force", name)
	return err
}

// readLine reads one line of in, or stops when ctx ends.
func readLine(ctx context.Context, in io.Reader) (string, error) {
	got := make(chan string, 1)
	failed := make(chan error, 1)
	go func() {
		line, err := bufio.NewReader(in).ReadString('\n')
		if err != nil && line == "" {
			failed <- err
			return
		}
		got <- line
	}()
	select {
	case line := <-got:
		return line, nil
	case err := <-failed:
		return "", err
	case <-ctx.Done():
		return "", errors.New("cancelled")
	}
}

func isTerminal(f *os.File) bool {
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

func repoConfigs(repos []*dispatch.Repo) []*config.Repo {
	cfgs := make([]*config.Repo, 0, len(repos))
	for _, r := range repos {
		cfgs = append(cfgs, r.Config())
	}
	return slices.Clip(cfgs)
}
