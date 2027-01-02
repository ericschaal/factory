// Package tart runs isolated macOS workspaces using the Tart CLI.
package tart

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/ericschaal/factory/internal/container"
	"github.com/ericschaal/factory/internal/sh"
)

//go:embed Dockerfile
var dockerfile []byte

// NetworkImage also covers a helper that Docker pruned during a long run.
func NetworkImage(ctx context.Context, current string) (string, error) {
	if current != "" && (container.Docker{}).ImageExists(ctx, current) {
		return current, nil
	}
	return BuildNetwork(ctx)
}

// BuildNetwork builds only the factory's own Dockerfile. No repository gets
// to supply the process on the other end of the VM's network device.
func BuildNetwork(ctx context.Context) (string, error) {
	dir, err := os.MkdirTemp("", "factory-tart-net-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	file := filepath.Join(dir, "Dockerfile")
	if err := os.WriteFile(file, dockerfile, 0o600); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	// A new attestation would replace the digest that a running VM still
	// needs for sign-in writeback, even when the image did not change.
	d := container.Docker{Env: []string{"BUILDX_NO_DEFAULT_ATTESTATIONS=1"}}
	return d.Build(ctx, "factory-tart-net", file, dir, nil, "")
}

// Tart's --net-fd sends one frame per datagram. gvproxy's stdio transport
// prefixes each with its unsigned little-endian length. Only the proxy,
// inside the factory-runs firewall, interprets the frames.
func toProxy(dst io.Writer, src io.Reader) error {
	var b [2 + 65535]byte
	for {
		n, err := src.Read(b[2:])
		if err != nil {
			return err
		}
		binary.LittleEndian.PutUint16(b[:], uint16(n))
		if _, err := dst.Write(b[:n+2]); err != nil {
			return err
		}
	}
}

func toVM(dst io.Writer, src io.Reader) error {
	var b [65535]byte
	for {
		if _, err := io.ReadFull(src, b[:2]); err != nil {
			return err
		}
		n := binary.LittleEndian.Uint16(b[:2])
		if _, err := io.ReadFull(src, b[:n]); err != nil {
			return err
		}
		for {
			// Darwin reports a full datagram queue as ENOBUFS during
			// downloads. Backpressure the proxy until the VM drains it.
			_, err := dst.Write(b[:n])
			if err == nil {
				break
			}
			if !errors.Is(err, syscall.ENOBUFS) {
				return err
			}
			time.Sleep(time.Millisecond)
		}
	}
}

func socketPair() (*os.File, net.Conn, error) {
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_DGRAM, 0)
	if err != nil {
		return nil, nil, err
	}
	for _, fd := range fds {
		syscall.CloseOnExec(fd)
		// A full receive buffer otherwise drops replies during package installs.
		_ = syscall.SetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_RCVBUF, 1<<20)
		_ = syscall.SetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_SNDBUF, 1<<20)
	}
	guest := os.NewFile(uintptr(fds[0]), "tart")
	proxy := os.NewFile(uintptr(fds[1]), "gvproxy")
	defer proxy.Close()
	conn, err := net.FileConn(proxy)
	if err != nil {
		guest.Close()
		return nil, nil, err
	}
	return guest, conn, nil
}

const NetworkLabel = "factory.tart="

func networkArgs(name, image string) []string {
	// Docker can still be releasing the previous helper's name on a fast restart.
	return []string{"run", "--rm", "-i", "--label", NetworkLabel + name, "--network", container.Network,
		"--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--read-only",
		"--memory", "512m", "--pids-limit", "128", image}
}

// connect starts a VM with a single NIC and no host bridge. Both processes
// belong to the same lifetime: losing the proxy takes down the VM too.
func connect(ctx context.Context, vm *exec.Cmd, name, image string) (func() error, error) {
	env, err := container.HostEnv(os.Environ(), nil)
	if err != nil {
		return nil, err
	}
	fd, conn, err := socketPair()
	if err != nil {
		return nil, err
	}
	defer fd.Close()
	vm.ExtraFiles = []*os.File{fd}
	proxy := sh.Command(ctx, "docker", networkArgs(name, image)...)
	var diagnostic bytes.Buffer
	proxy.Env, proxy.Stderr = env, container.Diagnostics(&diagnostic)
	in, err := proxy.StdinPipe()
	if err != nil {
		conn.Close()
		return nil, err
	}
	out, err := proxy.StdoutPipe()
	if err != nil {
		in.Close()
		conn.Close()
		return nil, err
	}
	if err := proxy.Start(); err != nil {
		conn.Close()
		return nil, err
	}
	link := make(chan error, 2)
	go func() { link <- fmt.Errorf("guest to proxy: %w", toProxy(in, conn)) }()
	go func() { link <- fmt.Errorf("proxy to guest: %w", toVM(conn, out)) }()
	disconnect := func() {
		conn.Close()
		in.Close()
		out.Close()
		cleanup, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_, _ = (container.Docker{}).RemoveLabeled(cleanup, NetworkLabel+name)
		_ = proxy.Process.Kill()
		_ = proxy.Wait()
	}
	if err := vm.Start(); err != nil {
		disconnect()
		return nil, err
	}
	return func() (err error) {
		defer func() {
			disconnect()
			if err != nil && diagnostic.Len() > 0 {
				err = &sh.Error{Cmd: "Tart network", Code: -1, Stderr: diagnostic.String(), Err: err}
			}
		}()
		wait := make(chan error, 1)
		go func() { wait <- vm.Wait() }()
		select {
		case err := <-wait:
			return err
		case err := <-link:
			_ = vm.Process.Kill()
			return errors.Join(fmt.Errorf("lost Tart network: %w", err), <-wait)
		}
	}, nil
}
