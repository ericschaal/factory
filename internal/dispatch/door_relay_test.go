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

func serveTestDoor() {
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
// ServeDoor serves on the host for the container name, and checks that
// ServeDoor ends with its context.
func callThroughRelay(t *testing.T, name string, client *exec.Cmd) {
	t.Helper()
	t.Setenv(testDoorEnv, "1")
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	served := make(chan error, 1)
	go func() { served <- ServeDoor(ctx, name, []string{os.Args[0]}) }()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "session", Version: "1"}, nil).Connect(ctx, &mcp.CommandTransport{Command: client}, nil)
	if err != nil {
		t.Fatalf("connecting through the relay: %v", err)
	}
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "show_brief", Arguments: map[string]any{}})
	if err != nil {
		t.Fatalf("calling a door tool through the relay: %v", err)
	}
	var text string
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			text += tc.Text
		}
	}
	if !strings.Contains(text, "read on the host") {
		t.Errorf("show_brief through the relay = %q, want the host's brief", text)
	}
	_ = session.Close()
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
if [ "$1" = cat ]; then exec cat "$d${2#/work}"; fi
exec sh -c "$(printf %%s "$3" | sed "s#/work#$d#g")"
`

// The host-side tool connection: the relay's two pipes carry an MCP
// session between a client beside them and the door ServeDoor runs.
func TestServeDoorThroughTheRelay(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not on PATH")
	}
	name := container.AgentName("app.plan")
	requests, err := container.RelayRequestsArgs(name)
	if err != nil {
		t.Fatal(err)
	}
	responses, err := container.RelayResponsesArgs(name)
	if err != nil {
		t.Fatal(err)
	}
	volume, bin := t.TempDir(), t.TempDir()
	in := filepath.Join(volume, strings.TrimPrefix(requests[len(requests)-1], container.WorkDir))
	out := filepath.Join(filepath.Dir(in), "responses")
	if !strings.HasSuffix(responses[len(responses)-1], "/responses") {
		t.Fatalf("responses pipe in %q", responses)
	}
	if err := os.MkdirAll(filepath.Dir(in), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{in, out} {
		if err := syscall.Mkfifo(p, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(bin, "docker"), fmt.Appendf(nil, relayDocker, volume), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("DOCKER_HOST", "unix:///stand-in.sock")
	relay := container.RelayCmd()
	script := strings.ReplaceAll(relay[len(relay)-1], container.WorkDir, volume)
	callThroughRelay(t, name, exec.Command("sh", "-c", script))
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
	requests, err := container.RelayRequestsArgs(name)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(requests[len(requests)-1])
	out, err := exec.Command("docker", "run", "--detach", "--rm", "--init", "--name", name, "--network", "none", "alpine:3.22",
		"sh", "-c", "mkdir -p "+dir+" && mkfifo "+dir+"/requests "+dir+"/responses && sleep 300").CombinedOutput()
	if err != nil {
		t.Skipf("no container to test in: %v\n%s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "--force", name).Run() })
	callThroughRelay(t, name, exec.Command("docker", append([]string{"exec", "--interactive", name}, container.RelayCmd()...)...))
}
