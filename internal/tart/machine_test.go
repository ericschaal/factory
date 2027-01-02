package tart

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"
)

func TestIsolatedBoot(t *testing.T) {
	for _, tt := range []struct {
		name, mirror string
		ok           bool
	}{
		{"factory-ws-id", "/a mirror", true},
		{"factory-ios-27", "", true},
		{"--version", "/mirror", false},
		{"registry.example/remote:latest", "/mirror", false},
		{"vm", "relative", false},
		{"vm", "/mirror:rw", false},
		{"vm", "/mirror,/Users", false},
	} {
		args, err := runArgs(tt.name, tt.mirror)
		if (err == nil) != tt.ok {
			t.Errorf("%s %q: %v", tt.name, tt.mirror, err)
		}
		if !tt.ok {
			continue
		}
		want := []string{"run", "--no-graphics", "--no-clipboard", "--no-usb-accessories", "--no-audio", "--net-fd=3"}
		if tt.mirror != "" {
			want = append(want, "--dir=mirror:"+tt.mirror+":ro")
		}
		if !slices.Equal(args, append(want, tt.name)) {
			t.Errorf("boot: %q", args)
		}
	}
	t.Setenv("GH_TOKEN", "host-secret")
	t.Setenv("SSH_AUTH_SOCK", "host-secret")
	if strings.Contains(strings.Join(Env(), " "), "host-secret") || !slices.Contains(Env(), "TART_NO_AUTO_PRUNE=true") {
		t.Fatal("unsafe host environment")
	}
	cmd := []string{"sh", "-c", "echo \"$1\"", "sh", "a b ; $(touch /tmp/bad)"}
	args := (&Machine{Name: "guest"}).Args(true, cmd...)
	if !slices.Equal(args[:3], []string{"exec", "-i", "guest"}) || !slices.Equal(args[len(args)-len(cmd):], cmd) {
		t.Fatalf("guest command: %q", args)
	}
	a := strings.Join(networkArgs("workspace", "sha256:abc"), " ")
	if strings.Contains(a, "--name") || !strings.Contains(a, "--label factory.tart=workspace") {
		t.Fatalf("restarts need independent Docker names and a stable cleanup label: %s", a)
	}
	if !strings.Contains(a, "--network factory-runs") || !strings.Contains(a, "--cap-drop ALL") || strings.Contains(a, "--mount") {
		t.Fatal(a)
	}
}

type datagrams [][]byte

func (d *datagrams) Read(p []byte) (int, error) {
	if len(*d) == 0 {
		return 0, io.EOF
	}
	b := (*d)[0]
	*d = (*d)[1:]
	return copy(p, b), nil
}

func (d *datagrams) Write(p []byte) (int, error) {
	*d = append(*d, bytes.Clone(p))
	return len(p), nil
}

type busySocket struct {
	datagrams
	full bool
}

func (s *busySocket) Write(p []byte) (int, error) {
	if s.full {
		s.full = false
		return 0, syscall.ENOBUFS
	}
	return s.datagrams.Write(p)
}

func TestProxyBackpressure(t *testing.T) {
	socket := &busySocket{full: true}
	if err := toVM(socket, strings.NewReader("\x03\x00abc\x01\x00d")); !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
	if !slices.EqualFunc(socket.datagrams, datagrams{[]byte("abc"), []byte("d")}, bytes.Equal) {
		t.Fatalf("dropped or duplicated a datagram: %q", socket.datagrams)
	}
}

func TestProxyFrames(t *testing.T) {
	want := datagrams{[]byte("ab"), bytes.Repeat([]byte{0xff}, 65535), []byte("last")}
	in := want
	var wire bytes.Buffer
	if err := toProxy(&wire, &in); !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
	if binary.LittleEndian.Uint16(wire.Bytes()) != 2 {
		t.Fatal("wrong byte order")
	}
	var got datagrams
	if err := toVM(&got, iotest.OneByteReader(&wire)); !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
	if !slices.EqualFunc(got, want, bytes.Equal) {
		t.Fatal("lost frame boundary or data")
	}
	for _, s := range []string{"\x01", "\x02\x00a"} {
		if err := toVM(io.Discard, strings.NewReader(s)); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("truncated packet: %v", err)
		}
	}
}
