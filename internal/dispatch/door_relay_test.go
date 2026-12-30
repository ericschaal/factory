package dispatch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/container"
	"github.com/ericschaal/factory/internal/door"
)

// testDoorEnv makes the test binary a door on its stdin and stdout, the
// host process ServeDoor starts, over hostBacklog.
const testDoorEnv = "FACTORY_TEST_DOOR"

const hostBrief = `{"purpose":"read on the host"}`

type hostBacklog struct{}

func (hostBacklog) List(context.Context, string, string) ([]beads.Bead, error) { return nil, nil }
func (hostBacklog) Show(context.Context, string) (*beads.Bead, error) {
	return nil, errors.New("no bead")
}
func (hostBacklog) Comments(context.Context, string) ([]beads.Note, error) { return nil, nil }
func (hostBacklog) File(context.Context, []byte) (string, error)           { return "", nil }
func (hostBacklog) Brief(context.Context) ([]byte, error)                  { return []byte(hostBrief), nil }
func (hostBacklog) SetBrief(context.Context, []byte) (string, error)       { return "", nil }

// testDoorFailEnv names a file: the door fails at its start, once, making
// the file, as a door does on a brief GitHub error.
const testDoorFailEnv = "FACTORY_TEST_DOOR_FAIL_ONCE"

func serveTestDoor() {
	if marker := os.Getenv(testDoorFailEnv); marker != "" {
		if _, err := os.Stat(marker); err != nil {
			_ = os.WriteFile(marker, nil, 0o644)
			fmt.Fprintln(os.Stderr, "test door: failing at its start, once")
			os.Exit(1)
		}
	}
	s, err := door.Server(hostBacklog{}, nil, PlanSchema, BriefSchema)
	if err == nil {
		err = s.Run(context.Background(), &mcp.StdioTransport{})
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "test door:", err)
	}
}

// callThroughRelay has an MCP client, whose server command is client (the
// relay, where the session's container is), call a door tool that
// ServeDoor serves on the host for the container name; then a second
// client, as a session that connects again does. It checks that ServeDoor
// ends with its context.
func callThroughRelay(t *testing.T, name string, client func() *exec.Cmd) {
	t.Helper()
	t.Setenv(testDoorEnv, "1")
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	served := make(chan error, 1)
	go func() { served <- ServeDoor(ctx, name, []string{os.Args[0]}) }()
	for _, connection := range []string{"first", "second"} {
		session, err := mcp.NewClient(&mcp.Implementation{Name: "session", Version: "1"}, nil).Connect(ctx, &mcp.CommandTransport{Command: client()}, nil)
		if err != nil {
			t.Fatalf("%s connection through the relay: %v", connection, err)
		}
		res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "show_brief", Arguments: map[string]any{}})
		if err != nil {
			t.Fatalf("%s connection: calling a door tool through the relay: %v", connection, err)
		}
		var text string
		for _, c := range res.Content {
			if tc, ok := c.(*mcp.TextContent); ok {
				text += tc.Text
			}
		}
		if !strings.Contains(text, "read on the host") {
			t.Errorf("%s connection: show_brief through the relay = %q, want the host's brief", connection, text)
		}
		_ = session.Close()
	}
	cancel()
	select {
	case err := <-served:
		if err != nil {
			t.Errorf("ServeDoor = %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("ServeDoor did not end with its context")
	}
}

// relayDocker stands in for docker exec: it runs the command in a folder
// that stands in for the container's run volume.
const relayDocker = `#!/bin/sh
d=%s
[ "$1" = exec ] || exit 0
shift
[ "$1" = --interactive ] && shift
shift
exec sh -c "$(printf %%s "$3" | sed "s#/work#$d#g")"
`

// The host-side tool connection: the relay's two pipes carry an MCP
// session between a client beside them and the door ServeDoor runs, and a
// door that fails at its start is started again, so the session's first
// call is answered.
func TestServeDoorThroughTheRelay(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not on PATH")
	}
	for name, failOnce := range map[string]bool{"door starts": false, "door fails at its first start": true} {
		t.Run(name, func(t *testing.T) {
			name := container.AgentName("app.plan")
			listen, err := container.RelayListenArgs(name)
			if err != nil {
				t.Fatal(err)
			}
			volume, bin := t.TempDir(), t.TempDir()
			connect := filepath.Join(volume, strings.TrimPrefix(strings.Fields(strings.TrimPrefix(listen[len(listen)-1], "exec 3<>"))[0], container.WorkDir))
			connect = strings.TrimSuffix(connect, ";")
			if err := os.MkdirAll(filepath.Dir(connect), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := syscall.Mkfifo(connect, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(bin, "docker"), fmt.Appendf(nil, relayDocker, volume), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("DOCKER_HOST", "unix:///stand-in.sock")
			marker := filepath.Join(bin, "failed-once")
			if failOnce {
				t.Setenv(testDoorFailEnv, marker)
			}
			relay := container.RelayCmd()
			script := strings.ReplaceAll(relay[len(relay)-1], container.WorkDir, volume)
			callThroughRelay(t, name, func() *exec.Cmd { return exec.Command("sh", "-c", script) })
			if _, err := os.Stat(marker); failOnce && err != nil {
				t.Errorf("the door never failed, so nothing was restarted: %v", err)
			}
		})
	}
}

// End to end, with a real container: a client in it calls a door tool that
// is served on the host, with no port and no mount but the pipes.
func TestServeDoorIntoAContainer(t *testing.T) {
	if testing.Short() {
		t.Skip("docker test skipped under -short")
	}
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker not on PATH")
	}
	if err := exec.Command("docker", "info").Run(); err != nil {
		t.Skip("docker info fails: no daemon")
	}
	name := container.AgentName("itest.plan")
	const dir = "/work/.door" // where the session's seed step makes the control pipe
	out, err := exec.Command("docker", "run", "--detach", "--rm", "--init", "--name", name, "--network", "none", "alpine:3.22",
		"sh", "-c", "mkdir -p "+dir+" && mkfifo "+dir+"/connect && sleep 300").CombinedOutput()
	if err != nil {
		t.Skipf("no container to test in: %v\n%s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "--force", name).Run() })
	callThroughRelay(t, name, func() *exec.Cmd {
		return exec.Command("docker", append([]string{"exec", "--interactive", name}, container.RelayCmd()...)...)
	})
}
