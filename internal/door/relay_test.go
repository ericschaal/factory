package door

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/container"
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

func TestMain(m *testing.M) {
	if os.Getenv(testDoorEnv) != "" {
		serveTestDoor()
		return
	}
	m.Run()
}

func serveTestDoor() {
	if marker := os.Getenv(testDoorFailEnv); marker != "" {
		if _, err := os.Stat(marker); err != nil {
			_ = os.WriteFile(marker, nil, 0o644)
			fmt.Fprintln(os.Stderr, "test door: failing at its start, once")
			os.Exit(1)
		}
	}
	s, err := Server(hostBacklog{}, nil, testPlanSchema, testBriefSchema)
	if err == nil {
		err = s.Run(context.Background(), &mcp.StdioTransport{})
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "test door:", err)
	}
}

// serveTestDoorTo runs ServeDoor for the container name with the test door,
// and returns what stops it and checks that it ends with its context.
func serveTestDoorTo(t *testing.T, name string) (ctx context.Context, stop func()) {
	t.Helper()
	t.Setenv(testDoorEnv, "1")
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	served := make(chan error, 1)
	go func() { served <- ServeDoor(ctx, name, []string{os.Args[0]}) }()
	return ctx, func() {
		t.Helper()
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
}

// callDoor has an MCP client, whose server command is client (the relay,
// where the session's container is), call a door tool, and returns its
// session, still open. It gives up after wait: a connection that is not
// served must be closed, not left waiting.
func callDoor(ctx context.Context, client *exec.Cmd, wait time.Duration) (*mcp.ClientSession, error) {
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "session", Version: "1"}, nil).Connect(ctx, &mcp.CommandTransport{Command: client}, nil)
	if err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("no answer and no close in %s: %w", wait, err)
		}
		return nil, err
	}
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "show_brief", Arguments: map[string]any{}})
	if err != nil {
		_ = session.Close()
		return nil, err
	}
	var text string
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			text += tc.Text
		}
	}
	if !strings.Contains(text, "read on the host") {
		_ = session.Close()
		return nil, fmt.Errorf("show_brief through the relay = %q, want the host's brief", text)
	}
	return session, nil
}

// callThroughRelay has a client call a door tool that ServeDoor serves on
// the host for the container name; then a second client, as a session that
// connects again does.
func callThroughRelay(t *testing.T, name string, client func() *exec.Cmd) {
	t.Helper()
	ctx, stop := serveTestDoorTo(t, name)
	defer stop()
	for _, connection := range []string{"first", "second"} {
		session, err := callDoor(ctx, client(), 30*time.Second)
		if err != nil {
			t.Fatalf("%s connection: %v", connection, err)
		}
		_ = session.Close()
	}
}

// relayDocker stands in for docker exec: it runs the command in a folder
// that stands in for the container's run volume. With fail-out in that
// folder, the first exec that sends a connection its responses fails. It
// lists the pids of the execs of connections in exec-pids there.
const relayDocker = `#!/bin/sh
d=%s
[ "$1" = exec ] || exit 0
shift
[ "$1" = --interactive ] && shift
shift
case "$3" in *"exec cat > "*)
  if [ -f "$d/fail-out" ] && [ ! -f "$d/failed-out" ]; then touch "$d/failed-out"; exit 1; fi ;;
esac
case "$3" in *"exec cat"*/c.*) echo $$ >> "$d/exec-pids" ;; esac
exec sh -c "$(printf %%s "$3" | sed "s#/work#$d#g")"
`

// standInRelay makes a folder that stands in for the session's run volume,
// with the relay's control pipe, and a stand-in docker on PATH that runs
// docker exec there. It returns the container's name, the folder, the
// control pipe and the relay command a client in the container would run.
func standInRelay(t *testing.T) (name, volume, connect string, client func() *exec.Cmd) {
	t.Helper()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not on PATH")
	}
	name = container.AgentName("app.plan")
	listen, err := container.RelayListenArgs(name)
	if err != nil {
		t.Fatal(err)
	}
	volume, bin := t.TempDir(), t.TempDir()
	pipe := strings.TrimSuffix(strings.Fields(strings.TrimPrefix(listen[len(listen)-1], "exec 3<>"))[0], ";")
	connect = filepath.Join(volume, strings.TrimPrefix(pipe, container.WorkDir))
	if err := os.MkdirAll(filepath.Dir(connect), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(connect, 0o600); err != nil {
		t.Fatal(err)
	}
	// A stand-in exec that is killed while it closes a connection leaves its
	// writer waiting on a pipe for good, where a container would take it
	// along: end what still runs on the volume.
	t.Cleanup(func() {
		procs, _ := filepath.Glob("/proc/[0-9]*/cmdline")
		for _, proc := range procs {
			pid, err := strconv.Atoi(filepath.Base(filepath.Dir(proc)))
			if b, _ := os.ReadFile(proc); err == nil && pid != os.Getpid() && strings.Contains(string(b), volume) {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})
	if err := os.WriteFile(filepath.Join(bin, "docker"), fmt.Appendf(nil, relayDocker, volume), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("DOCKER_HOST", "unix:///stand-in.sock")
	relay := container.RelayCmd()
	script := strings.ReplaceAll(relay[len(relay)-1], container.WorkDir, volume)
	return name, volume, connect, func() *exec.Cmd { return exec.Command("sh", "-c", script) }
}

// The host-side tool connection: the relay's pipes carry an MCP session
// between a client beside them and the door ServeDoor runs, and a door that
// fails at its start is started again, so the session's first call is
// answered.
func TestServeDoorThroughTheRelay(t *testing.T) {
	for name, failOnce := range map[string]bool{"door starts": false, "door fails at its first start": true} {
		t.Run(name, func(t *testing.T) {
			name, volume, _, client := standInRelay(t)
			marker := filepath.Join(volume, "door-failed-once")
			if failOnce {
				t.Setenv(testDoorFailEnv, marker)
			}
			callThroughRelay(t, name, client)
			if _, err := os.Stat(marker); failOnce && err != nil {
				t.Errorf("the door never failed, so nothing was restarted: %v", err)
			}
		})
	}
}

// A connection whose responses side fails is closed, not left waiting, and
// the next one works.
func TestServeDoorClosesAConnectionItCannotAnswer(t *testing.T) {
	name, volume, _, client := standInRelay(t)
	if err := os.WriteFile(filepath.Join(volume, "fail-out"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, stop := serveTestDoorTo(t, name)
	defer stop()
	session, err := callDoor(ctx, client(), 20*time.Second)
	if err == nil {
		_ = session.Close()
		t.Fatal("the connection was answered: the stand-in's responses exec did not fail")
	}
	if strings.Contains(err.Error(), "no answer and no close") {
		t.Fatalf("first connection: %v", err)
	}
	session, err = callDoor(ctx, client(), 30*time.Second)
	if err != nil {
		t.Fatalf("the connection after a failed one: %v", err)
	}
	_ = session.Close()
}

// The container writes what it likes on the control pipe: a line too long
// to be a connection is skipped, and the next connection is served.
func TestServeDoorSkipsAnOverlongLine(t *testing.T) {
	name, _, connect, client := standInRelay(t)
	ctx, stop := serveTestDoorTo(t, name)
	defer stop()
	wrote := make(chan error, 1)
	go func() {
		f, err := os.OpenFile(connect, os.O_WRONLY, 0)
		if err != nil {
			wrote <- err
			return
		}
		defer f.Close()
		_, err = f.WriteString(strings.Repeat("9", 100<<10) + "\n")
		wrote <- err
	}()
	select {
	case err := <-wrote:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("nothing read the control pipe")
	}
	session, err := callDoor(ctx, client(), 30*time.Second)
	if err != nil {
		t.Fatalf("the connection after an overlong line: %v", err)
	}
	_ = session.Close()
}

// A connection over the limit is closed, not left waiting, and one is
// served again once a slot is free.
func TestServeDoorClosesAConnectionOverTheLimit(t *testing.T) {
	name, _, _, client := standInRelay(t)
	ctx, stop := serveTestDoorTo(t, name)
	defer stop()
	var open []*mcp.ClientSession
	defer func() {
		for _, s := range open {
			_ = s.Close()
		}
	}()
	for i := range doorConnections {
		session, err := callDoor(ctx, client(), 30*time.Second)
		if err != nil {
			t.Fatalf("connection %d: %v", i+1, err)
		}
		open = append(open, session)
	}
	session, err := callDoor(ctx, client(), 20*time.Second)
	if err == nil {
		_ = session.Close()
		t.Fatalf("connection %d was served", doorConnections+1)
	}
	if strings.Contains(err.Error(), "no answer and no close") {
		t.Fatalf("connection %d: %v", doorConnections+1, err)
	}
	_ = open[0].Close()
	open = open[1:]
	// The slot frees once the closed connection's processes have ended.
	deadline := time.Now().Add(30 * time.Second)
	for {
		session, err := callDoor(ctx, client(), 20*time.Second)
		if err == nil {
			open = append(open, session)
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no connection served after a slot was freed: %v", err)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// captureStderr gives ServeDoor's lines on the lead's terminal: it swaps
// os.Stderr until the test ends, and returns what reads everything written
// to it so far.
func captureStderr(t *testing.T) (read func() string) {
	t.Helper()
	file, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = file
	t.Cleanup(func() {
		os.Stderr = old
		file.Close()
	})
	return func() string {
		b, err := os.ReadFile(file.Name())
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
}

// A control-pipe line that is not a connection takes no slot and none of
// its text reaches the lead's terminal, even with every slot taken, when a
// real connection over the limit is named there.
func TestServeDoorIgnoresALineThatIsNoConnection(t *testing.T) {
	name, _, connect, client := standInRelay(t)
	printed := captureStderr(t)
	ctx, stop := serveTestDoorTo(t, name)
	defer stop()
	var open []*mcp.ClientSession
	defer func() {
		for _, s := range open {
			_ = s.Close()
		}
	}()
	for i := range doorConnections {
		session, err := callDoor(ctx, client(), 30*time.Second)
		if err != nil {
			t.Fatalf("connection %d: %v", i+1, err)
		}
		open = append(open, session)
	}
	f, err := os.OpenFile(connect, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 * doorConnections {
		if _, err := f.WriteString("\x1b[2J\x1b]0;pwn\ahello\n"); err != nil {
			t.Fatal(err)
		}
	}
	f.Close()
	// A real connection after them is refused with a line, so the junk
	// before it has been read by then.
	if session, err := callDoor(ctx, client(), 20*time.Second); err == nil {
		_ = session.Close()
		t.Fatalf("connection %d was served", doorConnections+1)
	} else if strings.Contains(err.Error(), "no answer and no close") {
		t.Fatalf("the junk lines took the refusals: connection %d: %v", doorConnections+1, err)
	}
	got := printed()
	if strings.Contains(got, "pwn") || strings.Contains(got, "\x1b") {
		t.Errorf("the container's text reached the terminal: %q", got)
	}
	if n := strings.Count(got, "are open already"); n != 1 {
		t.Errorf("%d refusals printed, want the real connection's alone: %q", n, got)
	}
}

// A container that goes away ends both sides of a connection at once: that
// is the session's end, and no error is printed for it.
func TestServeDoorSaysNothingWhenTheContainerGoes(t *testing.T) {
	name, volume, _, client := standInRelay(t)
	printed := captureStderr(t)
	ctx, stop := serveTestDoorTo(t, name)
	defer stop()
	pids := filepath.Join(volume, "exec-pids")
	for range 8 {
		_ = os.Remove(pids)
		session, err := callDoor(ctx, client(), 30*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(pids)
		if err != nil || len(strings.Fields(string(b))) != 2 {
			t.Fatalf("the connection's execs: %q, %v; want its two", b, err)
		}
		for _, field := range strings.Fields(string(b)) {
			pid, err := strconv.Atoi(field)
			if err != nil {
				t.Fatal(err)
			}
			// ServeDoor ends a connection's other side once one is gone.
			if err := syscall.Kill(pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
				t.Fatalf("ending exec %d: %v", pid, err)
			}
		}
		_ = session.Close()
		time.Sleep(doorEndGrace / 4)
	}
	time.Sleep(doorEndGrace)
	if got := printed(); strings.Contains(got, "ended early") || strings.Contains(got, "factory tools") {
		t.Errorf("an error was printed for a container that went away: %q", got)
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
	// The listener must not open the control pipe before the container's
	// shell has made it: that would leave a regular file in its place.
	for made := time.Now().Add(30 * time.Second); ; {
		if exec.Command("docker", "exec", name, "test", "-p", dir+"/connect").Run() == nil {
			break
		}
		if time.Now().After(made) {
			t.Fatalf("the container made no control pipe at %s/connect", dir)
		}
		time.Sleep(100 * time.Millisecond)
	}
	ctx, stop := serveTestDoorTo(t, name)
	defer stop()
	relay := container.RelayCmd()
	answer, err := runShellClient(ctx, append([]string{"docker", "exec", name}, shellClient(relay[len(relay)-1])...), nil)
	if err != nil || !strings.Contains(string(answer), "read on the host") {
		t.Fatalf("the client in the container got %q, %v; want the host's brief", answer, err)
	}
}

// shellClientScript is a small MCP client for a container with nothing but
// sh: it starts the relay ($1) as its server, initializes, calls the door's
// show_brief and prints the answer.
const shellClientScript = `set -eu
t=$(mktemp -d)
mkfifo "$t/in" "$t/out"
sh -c "$1" < "$t/in" > "$t/out" &
exec 3> "$t/in" 4< "$t/out"
say() { printf '%s\n' "$1" >&3; }
say '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"session","version":"1"}}}'
while IFS= read -r line <&4; do case "$line" in *'"id":1'*) break ;; esac; done
say '{"jsonrpc":"2.0","method":"notifications/initialized"}'
say '{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"show_brief","arguments":{}}}'
while IFS= read -r line <&4; do case "$line" in *'"id":2'*) printf '%s\n' "$line"; break ;; esac; done
exec 3>&-
rm -rf "$t"`

// shellClient is the command of shellClientScript with relay as its server.
func shellClient(relay string) []string {
	return []string{"sh", "-c", shellClientScript, "sh", relay}
}

// runShellClient runs argv, a shell client or the docker CLI that starts
// one, and returns what it printed. When ctx ends it kills the client's
// whole process group and stops waiting for its output: a relay nobody
// serves stays blocked on its pipes with the output open.
func runShellClient(ctx context.Context, argv, env []string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = append(os.Environ(), env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	return cmd.CombinedOutput()
}

// The client TestServeDoorIntoAContainer runs in its container, here
// beside the stand-in's pipes: it is answered by the door on the host.
func TestShellClientThroughTheRelay(t *testing.T) {
	name, volume, _, _ := standInRelay(t)
	ctx, stop := serveTestDoorTo(t, name)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	relay := container.RelayCmd()
	argv := shellClient(strings.ReplaceAll(relay[len(relay)-1], container.WorkDir, volume))
	answer, err := runShellClient(ctx, argv, []string{"TMPDIR=" + t.TempDir()})
	if err != nil || !strings.Contains(string(answer), "read on the host") {
		t.Fatalf("the shell client got %q, %v; want the host's brief", answer, err)
	}
}
