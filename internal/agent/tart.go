package agent

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"time"

	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/container"
	"github.com/ericschaal/factory/internal/tart"
)

func workspaceNote(s Spec) string {
	if s.Container == nil || s.Container.VM == nil {
		return ContainerNote
	}
	return "You run in a private macOS VM" + cloneNote +
		" For iOS, use xcrun simctl bootstatus <UDID> -b, axe describe-ui, tap and type with --udid, and xcrun simctl io <UDID> screenshot." +
		" For Android, if android-boot is installed, run it in the background. Software emulation can take several minutes to boot. Wait for adb shell getprop sys.boot_completed to print 1, then use adb shell input and adb exec-out screencap -p." +
		" For UI changes, launch the app, inspect the screenshots with your image viewer and correct problems before reporting what you verified."
}

func (c *Container) plugin(ctx context.Context, dir string) error {
	if dir == "" {
		return errors.New("no factory plugin for the guest")
	}
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	if err := tw.AddFS(os.DirFS(dir)); err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return err
	}
	const unpack = `set -eu
rm -rf /factory/plugin
mkdir -p /factory/plugin "$HOME/.agents"
tar -C /factory/plugin -xf -
ln -sfn /factory/plugin/skills "$HOME/.agents/skills"
ln -sfn /factory/plugin/shared "$HOME/.agents/shared"`
	return c.VM.Exec(ctx, &b, io.Discard, container.MaxOutput, "sh", "-c", unpack)
}

func (c *Container) seedVM(ctx context.Context, provider string) error {
	var volume, write string
	switch provider {
	case "codex":
		volume, write = c.CodexAuth, container.GuestCodexSeed
	case "claude":
		volume, write = c.ClaudeAuth, `set -eu
umask 077
mkdir -p /factory/claude-auth
cat > /factory/claude-auth/token`
	case "agy":
		volume, write = c.AgyAuth, `set -eu
umask 077
mkdir -p "$HOME/.gemini"
tar -C "$HOME/.gemini" -xzf -`
	}
	args, err := container.AuthTransferArgs(c.VM.Network, volume, provider, false)
	if err != nil {
		return err
	}
	d := container.Docker{}
	ok, err := d.VolumeExists(ctx, volume)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("missing %s sign-in: run factory login %s", provider, provider)
	}
	secret, err := d.Output(ctx, args...)
	if err != nil || len(secret) == 0 {
		return fmt.Errorf("cannot read %s sign-in: run factory login %s", provider, provider)
	}
	defer clear(secret)
	if err := c.VM.Exec(ctx, bytes.NewReader(secret), io.Discard, container.MaxOutput, "sh", "-c", write); err != nil {
		return fmt.Errorf("cannot deliver %s sign-in to the guest", provider)
	}
	return nil
}

func (c *Container) saveVMAuth(ctx context.Context) error {
	image, err := tart.NetworkImage(ctx, c.VM.Network)
	if err != nil {
		return err
	}
	args, err := container.AuthTransferArgs(image, c.CodexAuth, "codex", true)
	if err != nil {
		return err
	}
	const file = container.GuestCodexHome + "/auth.json"
	secret, err := c.VM.Output(ctx, "sh", "-ec", `test -f "$1" && test ! -L "$1" && cat "$1"`, "sh", file)
	if err != nil {
		return errors.New("cannot read the guest's Codex sign-in")
	}
	defer clear(secret)
	if err := (container.Docker{}).RunInput(ctx, bytes.NewReader(secret), args...); err != nil {
		return errors.New("cannot save the guest's Codex sign-in")
	}
	_, err = c.VM.Output(ctx, "rm", "-f", file)
	return err
}

func startVM(ctx context.Context, provider string, s Spec, cmd, vars []string, parse func(string, *agentrun.Result, time.Time)) (*proc, error) {
	ctx, cancel := context.WithTimeout(ctx, stepDeadline)
	defer cancel()
	c := s.Container
	if err := c.check(ctx); err != nil {
		return nil, err
	}
	if err := c.plugin(ctx, s.PluginDir); err != nil {
		return nil, err
	}
	if err := c.deliver(ctx); err != nil {
		return nil, err
	}
	if err := c.seedVM(ctx, provider); err != nil {
		return nil, err
	}
	if resumesReview(s) {
		cmd = container.ResumeAfterReview(cmd...)
	}
	if provider == "codex" {
		vars = []string{"CODEX_HOME=" + container.GuestCodexHome}
	}
	cmd = slices.Concat(vars, s.Env, []string{"sh", "-c", `cd /work/repo && exec "$@"`, "sh"}, cmd)
	s.Dir = ""
	return start("tart", c.VM.Args(false, cmd...), s, tart.Env(), parse, "")
}
