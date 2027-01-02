package container

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/ericschaal/factory/internal/sh"
)

// Docker runs the docker CLI in HostEnv: against the context PinContext
// pinned, or else the current one.
type Docker struct {
	Bin string   // "" is docker on PATH
	Env []string // more KEY=value for the CLI, such as values a container is passed by name
}

// hostEnv are the variables of the dispatcher the docker CLI keeps: where to
// find docker and its context, config and certificates. The rest of the
// dispatcher's environment, its tokens among it, stays behind.
var hostEnv = []string{"PATH", "HOME", "DOCKER_HOST", "DOCKER_CONTEXT", "DOCKER_CONFIG", "DOCKER_CERT_PATH", "DOCKER_TLS_VERIFY"}

// pinned is the docker context PinContext pinned, nil before.
var pinned atomic.Pointer[string]

// PinContext resolves docker's current context with d and makes every later
// docker CLI environment (HostEnv) name it, so that the lead switching
// contexts meanwhile does not move the process's containers elsewhere. It
// returns the context, or "" when DOCKER_HOST is set: docker gives that
// precedence over any context, so nothing is pinned.
func PinContext(ctx context.Context, d Docker) (string, error) {
	if os.Getenv("DOCKER_HOST") != "" {
		return "", nil
	}
	out, err := d.Output(ctx, "context", "show")
	if err != nil {
		return "", err
	}
	name := strings.TrimSpace(string(out))
	if name == "" || strings.ContainsAny(name, "\n\x00") {
		return "", fmt.Errorf("docker context show printed %q, not a context", out)
	}
	pinned.Store(&name)
	return name, nil
}

// HostEnv is the docker CLI's environment: the variables of environ (in
// os.Environ's form) that docker needs, with DOCKER_CONTEXT the pinned
// context (PinContext) unless environ sets DOCKER_HOST, then extra. An extra
// variable that would change how docker runs is an error.
func HostEnv(environ, extra []string) ([]string, error) {
	pin := pinned.Load()
	if slices.ContainsFunc(environ, func(kv string) bool {
		host, ok := strings.CutPrefix(kv, "DOCKER_HOST=")
		return ok && host != ""
	}) {
		pin = nil
	}
	var env []string
	for _, kv := range environ {
		k, _, _ := strings.Cut(kv, "=")
		if slices.Contains(hostEnv, k) && (k != "DOCKER_CONTEXT" || pin == nil) {
			env = append(env, kv)
		}
	}
	if pin != nil {
		env = append(env, "DOCKER_CONTEXT="+*pin)
	}
	for _, kv := range extra {
		k, _, ok := strings.Cut(kv, "=")
		if !ok || !envRe.MatchString(k) {
			return nil, fmt.Errorf("env %q: want KEY=value", kv)
		}
		if slices.Contains(hostEnv, k) || strings.HasPrefix(k, "DOCKER_") {
			return nil, fmt.Errorf("env %s: the docker CLI's own", k)
		}
		env = append(env, kv)
	}
	return env, nil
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

// Diagnostics drains a long-running helper's stderr even past the memory cap.
func Diagnostics(w io.Writer) io.Writer { return &capWriter{w: w, left: MaxOutput} }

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

// run runs docker with args, stdin from in unless it is nil, at most limit
// bytes of stdout to w, bounded by ctx only: a build, a clone or a bundle can
// take longer than sh.Timeout.
func (d Docker) run(ctx context.Context, in io.Reader, w io.Writer, limit int64, args ...string) error {
	env, err := HostEnv(os.Environ(), d.Env)
	if err != nil {
		return err
	}
	return RunBounded(ctx, env, in, w, limit, d.bin(), args...)
}

// RunBounded streams a workspace command with the same limits on both
// runtimes. Neither the size of its bundle nor its diagnostics is trusted.
func RunBounded(ctx context.Context, env []string, in io.Reader, w io.Writer, limit int64, bin string, args ...string) error {
	cmd := sh.Command(ctx, bin, args...)
	cmd.Env, cmd.Stdin = env, in
	var errb bytes.Buffer
	out, stderr := &capWriter{w: w, left: limit}, &capWriter{w: &errb, left: MaxOutput}
	cmd.Stdout, cmd.Stderr = out, stderr
	err := cmd.Run()
	name := bin + " " + strings.Join(args, " ")
	if err != nil {
		code := -1
		if ee, ok := errors.AsType[*exec.ExitError](err); ok {
			code = ee.ExitCode()
		}
		return &sh.Error{Cmd: name, Code: code, Stderr: errb.String(), Err: err}
	}
	if out.over || stderr.over {
		return &sh.Error{Cmd: name, Code: -1, Stderr: errb.String(), Err: fmt.Errorf("output past its cap (%d bytes stdout, %d stderr)", limit, MaxOutput)}
	}
	return nil
}

// Run runs docker with args, discarding stdout, bounded by ctx only.
func (d Docker) Run(ctx context.Context, args ...string) error {
	return d.run(ctx, nil, io.Discard, MaxFile, args...)
}

// RunInput runs docker with args and in as its stdin, discarding stdout,
// bounded by ctx only.
func (d Docker) RunInput(ctx context.Context, in io.Reader, args ...string) error {
	return d.run(ctx, in, io.Discard, MaxFile, args...)
}

// Output runs docker with args and returns its stdout, up to MaxOutput,
// within sh.Timeout.
func (d Docker) Output(ctx context.Context, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, sh.Timeout)
	defer cancel()
	var b bytes.Buffer
	err := d.run(ctx, nil, &b, MaxOutput, args...)
	return b.Bytes(), err
}

// OutputFile runs docker with args and writes its stdout, up to MaxFile, to
// file, which it creates and which must not exist: a path someone else made
// could be a link. On failure the file is removed. It is bounded by ctx only.
func (d Docker) OutputFile(ctx context.Context, file string, args ...string) error {
	return WriteOutput(file, func(f io.Writer) error {
		return d.run(ctx, nil, f, MaxFile, args...)
	})
}

func WriteOutput(file string, write func(io.Writer) error) error {
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	err = write(f)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(file)
	}
	return err
}

// Build returns the image ID reported by the build. Reading the tag after
// the build would risk getting an image another build tagged in the meantime.
func (d Docker) Build(ctx context.Context, tag, dockerfile, contextDir string, buildArgs map[string]string, target string) (string, error) {
	args, err := BuildArgs(tag, dockerfile, contextDir, buildArgs, target)
	if err != nil {
		return "", err
	}
	var out bytes.Buffer
	if err := d.run(ctx, nil, &out, MaxOutput, args...); err != nil {
		return "", err
	}
	id := strings.TrimPrefix(strings.TrimSpace(out.String()), "sha256:")
	if _, err := hex.DecodeString(id); err != nil || len(id) != 64 {
		return "", fmt.Errorf("docker build of %s did not return an image ID", tag)
	}
	return "sha256:" + id, nil
}

// ImageExists reports whether the image is present locally.
func (d Docker) ImageExists(ctx context.Context, image string) bool {
	_, err := d.Output(ctx, "image", "inspect", "--format", "{{.Id}}", image)
	return err == nil
}

// PruneBuildCache removes the build cache no build has used for keep, so
// what recent builds used stays and the next build is not cold. It is bounded
// by ctx only.
func (d Docker) PruneBuildCache(ctx context.Context, keep time.Duration) error {
	if keep <= 0 {
		return fmt.Errorf("build cache keep %s: want a positive age", keep)
	}
	return d.Run(ctx, "builder", "prune", "--force", "--filter", "until="+keep.String())
}

// PruneDanglingImages removes the untagged images no container uses: those a
// rebuild took the tag from. Tagged images stay. It is bounded by ctx only.
func (d Docker) PruneDanglingImages(ctx context.Context) error {
	return d.Run(ctx, "image", "prune", "--force")
}

// VolumeExists reports whether the named volume exists. A container that
// mounts a missing one gets it made, empty, so callers check first.
func (d Docker) VolumeExists(ctx context.Context, name string) (bool, error) {
	_, err := d.Output(ctx, "volume", "inspect", "--format", "{{.Name}}", name)
	if err != nil && strings.Contains(strings.ToLower(err.Error()), "no such volume") {
		return false, nil
	}
	return err == nil, err
}

// VolumeCreate creates a named volume labelled with the factory home home,
// unless it is ""; one that exists is kept, with its labels.
func (d Docker) VolumeCreate(ctx context.Context, name, home string) error {
	labels, err := homeArgs(home)
	if err != nil {
		return err
	}
	_, err = d.Output(ctx, append(append([]string{"volume", "create"}, labels...), name)...)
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

// Volumes lists the named volumes whose names start with prefix, each with
// the factory home that labels it, "" for none.
func (d Docker) Volumes(ctx context.Context, prefix string) (map[string]string, error) {
	out, err := d.Output(ctx, "volume", "ls", "--format", `{{.Name}}\t{{.Label "`+HomeLabel+`"}}`)
	if err != nil {
		return nil, err
	}
	vs := map[string]string{}
	for _, line := range strings.Split(string(out), "\n") {
		name, home, _ := strings.Cut(line, "\t")
		if name != "" && strings.HasPrefix(name, prefix) {
			vs[name] = home
		}
	}
	return vs, nil
}

// RemoveLabeled removes every container, running or not, labelled with
// label, a key (any value) or key=value, and returns their names: the
// containers a dispatcher that stopped without cleaning up left behind.
func (d Docker) RemoveLabeled(ctx context.Context, label string) ([]string, error) {
	if err := checkWord("label", label); err != nil {
		return nil, err
	}
	out, err := d.Output(ctx, "ps", "--all", "--filter", "label="+label, "--format", "{{.Names}}")
	if err != nil {
		return nil, err
	}
	names := strings.Fields(string(out))
	for _, n := range names {
		if err := d.Remove(ctx, n); err != nil {
			return nil, err
		}
	}
	return names, nil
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
