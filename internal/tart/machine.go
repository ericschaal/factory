package tart

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/container"
	"github.com/ericschaal/factory/internal/sh"
)

// A Machine owns both the foreground tart run and its isolated NIC.
type Machine struct {
	Name    string
	Network string
	cancel  context.CancelFunc
	done    chan struct{}
	err     error
}

var localName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)

func runArgs(name, mirror string) ([]string, error) {
	if !localName.MatchString(name) {
		return nil, fmt.Errorf("invalid VM name %q", name)
	}
	args := []string{"run", "--no-graphics", "--no-clipboard", "--no-usb-accessories", "--no-audio", "--net-fd=3"}
	if mirror != "" {
		if !filepath.IsAbs(mirror) || strings.ContainsAny(mirror, ":,\n\r") {
			return nil, fmt.Errorf("invalid mirror path %q", mirror)
		}
		args = append(args, "--dir=mirror:"+mirror+":ro")
	}
	return append(args, name), nil
}

// Env excludes the host's provider and GitHub credentials. A clone must
// never prune the user's unrelated VMs to reclaim disk space.
func Env() []string {
	return []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "TART_NO_AUTO_PRUNE=true"}
}

func Command(ctx context.Context, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	var b bytes.Buffer
	err := container.RunBounded(ctx, Env(), nil, &b, container.MaxOutput, "tart", args...)
	return b.Bytes(), err
}

// Boot returns once the guest agent can execute commands as the logged-in
// user. Stop releases the running slot without discarding the disk.
func Boot(ctx context.Context, name, mirror, network string) (*Machine, error) {
	args, err := runArgs(name, mirror)
	if err != nil {
		return nil, err
	}
	life, cancel := context.WithCancel(context.WithoutCancel(ctx))
	m := &Machine{Name: name, Network: network, cancel: cancel, done: make(chan struct{})}
	vm := sh.Command(life, "tart", args...)
	vm.Env, vm.Stderr, vm.Stdout = Env(), os.Stderr, os.Stderr
	wait, err := connect(life, vm, name, network)
	if err != nil {
		cancel()
		return nil, err
	}
	go func() {
		defer close(m.done)
		defer cancel()
		m.err = wait()
	}()
	if err := m.ready(ctx); err != nil {
		_ = m.Stop()
		return nil, err
	}
	return m, nil
}

func (m *Machine) ready(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	var last error
	for {
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for %s guest agent: %w", m.Name, errors.Join(ctx.Err(), last))
		case <-m.done:
			return errors.Join(fmt.Errorf("VM %s stopped during startup", m.Name), m.err)
		case <-tick.C:
			probe, stop := context.WithTimeout(ctx, 4*time.Second)
			_, last = m.Output(probe, "/usr/bin/true")
			stop()
			if last == nil {
				return nil
			}
		}
	}
}

func (m *Machine) Stop() error {
	defer m.cancel()
	select {
	case <-m.done:
		return m.err
	default:
	}
	// A forced power-off can otherwise lose the last writes to a kept disk.
	flush, done := context.WithTimeout(context.Background(), 10*time.Second)
	_, syncErr := m.Output(flush, "/bin/sync")
	done()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	_, err := Command(ctx, "stop", m.Name, "--timeout", "30")
	select {
	case <-m.done:
		return errors.Join(syncErr, err, m.err)
	case <-ctx.Done():
		m.cancel()
		<-m.done
		return errors.Join(syncErr, err, ctx.Err(), m.err)
	}
}

const guestPath = "/Users/admin/.local/bin:/Users/admin/.rbenv/shims:/opt/homebrew/bin:/opt/homebrew/sbin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"

func (m *Machine) Args(input bool, command ...string) []string {
	args := []string{"exec"}
	if input {
		args = append(args, "-i")
	}
	// tart exec starts a non-login shell. SDK paths belong to the image.
	args = append(args, m.Name, "/usr/bin/env", "PATH="+guestPath, "LANG=en_US.UTF-8", "DISABLE_AUTOUPDATER=1", "AGY_CLI_DISABLE_AUTO_UPDATE=1",
		"/bin/bash", "-ec", `if [ -f /factory/environment ]; then . /factory/environment; fi
if [ -f "$HOME/.local/factory-env" ]; then . "$HOME/.local/factory-env"; fi
exec /usr/bin/env "$@"`, "bash")
	return append(args, command...)
}

func (m *Machine) Exec(ctx context.Context, stdin io.Reader, stdout io.Writer, limit int64, cmd ...string) error {
	return container.RunBounded(ctx, Env(), stdin, stdout, limit, "tart", m.Args(stdin != nil, cmd...)...)
}

func (m *Machine) Output(ctx context.Context, cmd ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, sh.Timeout)
	defer cancel()
	var b bytes.Buffer
	err := m.Exec(ctx, nil, &b, container.MaxOutput, cmd...)
	return b.Bytes(), err
}
