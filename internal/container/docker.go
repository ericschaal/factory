package container

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"

	"github.com/ericschaal/factory/internal/sh"
)

// Docker runs the docker CLI, against its current context.
type Docker struct {
	Bin string // "" is docker on PATH
}

func (d Docker) bin() string {
	if d.Bin == "" {
		return "docker"
	}
	return d.Bin
}

// Output caps: what a container prints is the run's to choose, so past these
// the command is an error rather than memory or disk the host gives away.
const (
	MaxOutput = 1 << 20 // stdout returned by Output, and stderr of any command
	MaxFile   = 2 << 30 // stdout written by OutputFile: a bundle
)

// capWriter writes at most left bytes to w and swallows the rest, so the
// command never blocks on a full pipe; over records that it did.
type capWriter struct {
	w    io.Writer
	left int64
	over bool
}

func (c *capWriter) Write(p []byte) (int, error) {
	n := len(p)
	if int64(n) > c.left {
		p, c.over = p[:c.left], true
	}
	c.left -= int64(len(p))
	if len(p) > 0 {
		if _, err := c.w.Write(p); err != nil {
			return 0, err
		}
	}
	return n, nil
}

// run runs docker with args, at most max bytes of stdout to w, bounded by
// ctx only: a build, a clone or a bundle can take longer than sh.Timeout.
func (d Docker) run(ctx context.Context, w io.Writer, max int64, args ...string) error {
	cmd := sh.Command(ctx, d.bin(), args...)
	var errb bytes.Buffer
	out, stderr := &capWriter{w: w, left: max}, &capWriter{w: &errb, left: MaxOutput}
	cmd.Stdout, cmd.Stderr = out, stderr
	err := cmd.Run()
	name := d.bin() + " " + strings.Join(args, " ")
	if err != nil {
		code := -1
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		}
		return &sh.Error{Cmd: name, Code: code, Stderr: errb.String(), Err: err}
	}
	if out.over || stderr.over {
		return &sh.Error{Cmd: name, Code: -1, Stderr: errb.String(), Err: fmt.Errorf("output past its cap (%d bytes stdout, %d stderr)", max, MaxOutput)}
	}
	return nil
}

// Run runs docker with args, discarding stdout, bounded by ctx only.
func (d Docker) Run(ctx context.Context, args ...string) error {
	return d.run(ctx, io.Discard, MaxFile, args...)
}

// Output runs docker with args and returns its stdout, up to MaxOutput,
// within sh.Timeout.
func (d Docker) Output(ctx context.Context, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, sh.Timeout)
	defer cancel()
	var b bytes.Buffer
	err := d.run(ctx, &b, MaxOutput, args...)
	return b.Bytes(), err
}

// OutputFile runs docker with args and writes its stdout, up to MaxFile, to
// file, which it creates and which must not exist: a path someone else made
// could be a link. On failure the file is removed. It is bounded by ctx only.
func (d Docker) OutputFile(ctx context.Context, file string, args ...string) error {
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	err = d.run(ctx, f, MaxFile, args...)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(file)
	}
	return err
}

// Build builds an image (see BuildArgs).
func (d Docker) Build(ctx context.Context, tag, dockerfile, contextDir string, buildArgs map[string]string, target string) error {
	args, err := BuildArgs(tag, dockerfile, contextDir, buildArgs, target)
	if err != nil {
		return err
	}
	return d.Run(ctx, args...)
}

// ImageExists reports whether the image is present locally.
func (d Docker) ImageExists(ctx context.Context, image string) bool {
	_, err := d.Output(ctx, "image", "inspect", "--format", "{{.Id}}", image)
	return err == nil
}

// VolumeCreate creates a named volume; one that exists is kept.
func (d Docker) VolumeCreate(ctx context.Context, name string) error {
	_, err := d.Output(ctx, "volume", "create", name)
	return err
}

// VolumeRemove removes a named volume; one already gone is not an error.
func (d Docker) VolumeRemove(ctx context.Context, name string) error {
	_, err := d.Output(ctx, "volume", "rm", "--force", name)
	if err != nil && strings.Contains(strings.ToLower(err.Error()), "no such volume") {
		return nil
	}
	return err
}

// Remove removes a container, stopping it first; one already gone is not an
// error.
func (d Docker) Remove(ctx context.Context, name string) error {
	_, err := d.Output(ctx, "rm", "--force", name)
	if err != nil && strings.Contains(strings.ToLower(err.Error()), "no such container") {
		return nil
	}
	return err
}

// iccOption turns off traffic between containers on a bridge network.
const iccOption = "com.docker.network.bridge.enable_icc"

// NetworkEnsure creates the bridge network name, with no traffic between its
// containers, unless it exists; an existing one that allows that traffic is
// an error, since runs would reach each other.
func (d Docker) NetworkEnsure(ctx context.Context, name string) error {
	out, err := d.Output(ctx, "network", "ls", "--quiet", "--filter", "name=^"+name+"$")
	if err != nil {
		return err
	}
	if len(bytes.TrimSpace(out)) == 0 {
		_, err := d.Output(ctx, "network", "create", "--driver", "bridge", "--opt", iccOption+"=false", name)
		return err
	}
	icc, err := d.Output(ctx, "network", "inspect", "--format", `{{index .Options "`+iccOption+`"}}`, name)
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(icc)) != "false" {
		return fmt.Errorf("network %s lets its containers reach each other; remove it (docker network rm %s) and run again", name, name)
	}
	return nil
}

// NetworkGateway returns the gateway address of the network: the host side
// of its bridge.
func (d Docker) NetworkGateway(ctx context.Context, name string) (string, error) {
	out, err := d.Output(ctx, "network", "inspect", "--format", "{{range .IPAM.Config}}{{.Gateway}} {{end}}", name)
	if err != nil {
		return "", err
	}
	for _, f := range strings.Fields(string(out)) {
		if ip := net.ParseIP(f); ip != nil && ip.To4() != nil {
			return f, nil
		}
	}
	return "", fmt.Errorf("network %s has no IPv4 gateway", name)
}
