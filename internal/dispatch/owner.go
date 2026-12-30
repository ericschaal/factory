package dispatch

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/container"
	"github.com/ericschaal/factory/internal/door"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/filelock"
)

// OwnerSession is the product owner the lead talks to in the terminal:
// plan-beads with prompt, on id, a pinned model, in a container
// (OpenPlanSession) with every permission. It reads beads and GitHub, files
// beads into the Backlog, and reads and sets the product brief, only through
// the door: the MCP server on the host, reached through the container's
// relay (ServeDoor). A Claude Code session has investigators, subagents that
// report back to it and are kept from the door. The CLI's own subagents are
// not: they have the session's tools, so its prompt keeps filing to the
// session itself.
func OwnerSession(r *Repo, id, prompt string) agent.Spec {
	provider, model := agentrun.Split(id)
	var investigate string
	var subagents map[string]agent.Subagent
	if provider == "claude" {
		investigate = "For a wide read, such as an audit, hand parts to investigator subagents in parallel: they report " +
			"back to you and cannot file. Weigh their reports when preparing your proposal. "
		subagents = investigators()
	}
	return agent.Spec{Dir: container.RepoDir, Model: model, Effort: agentrun.Effort(id), Skill: "plan-beads", Prompt: prompt,
		PluginDir: r.PluginDir, MCP: map[string][]string{container.SessionMCP: container.RelayCmd()}, Subagents: subagents,
		SystemPrompt: "Read beads and GitHub, file beads, and read or set the product brief, with the factory MCP tools: you have no " +
			"credentials for git, GitHub or bd. You run in a throwaway container, in a clone of the repository at " + container.RepoDir +
			", with every permission and the network: run commands, install tools and try Claude, Codex and agy themselves " +
			"to check how a tool behaves, before trusting a web page. Nothing in the container outlives the session. " +
			investigate +
			"Only you file beads or set the brief, and only once the lead has agreed: tell any other subagent you start " +
			"not to use the factory MCP tools.",
	}
}

func investigators() map[string]agent.Subagent {
	var doorTools []string
	for _, t := range door.Tools {
		doorTools = append(doorTools, "mcp__"+container.SessionMCP+"__"+t)
	}
	return map[string]agent.Subagent{"investigator": {
		Description: "Investigates one question about the repository, a tool or the web, and reports what it found. " +
			"It files nothing; give it a self-contained task and the answer you need back.",
		Prompt: "You investigate a question for the planner and report back to it. You run in the planner's throwaway " +
			"container, with every permission and the network: read the repository and the web, and run commands or the " +
			"tool itself to check how it behaves. File nothing and leave the factory MCP tools to the planner. " +
			"Report what you found with file paths and line numbers, and say what you could not check.",
		DisallowedTools: doorTools,
	}}
}

// PlannerSignIns are the providers a planner of r is signed in to in its
// container, live or unattended: the one its model runs on, then every
// other r's config names a model of, so it can try each CLI.
func PlannerSignIns(r *Repo, model string) []string {
	own, _ := agentrun.Split(model)
	providers := []string{own}
	for _, p := range agent.Used(r.Config()) {
		if p != own {
			providers = append(providers, p)
		}
	}
	return providers
}

// ErrPlanRunning is OpenPlanSession's error while another plan session of
// the repo runs.
var ErrPlanRunning = errors.New("another factory plan is running for this repo")

// PlanSession is where a live plan session runs: Container, whose volume
// holds a clone of the repo's default branch.
type PlanSession struct {
	Container *agent.Container
	ws        *DockerWorkspace
	id        string // its workspace
	lock      io.Closer
}

// OpenPlanSession fetches r's origin and makes, in a workspace of its own,
// a new clone of its default branch as just fetched, for a plan session of
// live on model to run in: the lead's checkout may be behind it or carry local
// edits. One session holds the workspace at a time; while one does, it
// fails with ErrPlanRunning. What a killed session left of it is removed
// first, along with any leftover host clone folder (plan in WorktreesDir)
// that earlier versions used before planning moved into a container. Nothing
// of it carries the factory home's label, which a starting dispatcher's Sweep
// removes by. Close removes it.
func OpenPlanSession(ctx context.Context, r *Repo, c config.Containers, live agent.Interactive, model string) (*PlanSession, error) {
	lock, err := filelock.TryLock(filepath.Join(r.Git.WorktreesDir(), "plan.lock"))
	if errors.Is(err, filelock.ErrLocked) {
		return nil, ErrPlanRunning
	}
	if err != nil {
		return nil, err
	}
	ws := NewDockerWorkspace(c)
	ws.Home = ""
	id := sessionWS(r)
	s := &PlanSession{ws: ws, id: id, lock: lock}
	err = func() error {
		if err := ws.Docker.NetworkEnsure(ctx, container.Network); err != nil {
			return infra("network "+container.Network, err)
		}
		if err := r.fetch(ctx); err != nil {
			return err
		}
		if err := r.syncMirror(ctx); err != nil {
			return err
		}
		if err := ws.Remove(ctx, id); err != nil {
			return err
		}
		if err := os.RemoveAll(filepath.Join(r.Git.WorktreesDir(), "plan")); err != nil {
			return err
		}
		if _, err := ws.Clone(ctx, r, id, r.Branch(), r.Branch()); err != nil {
			return err
		}
		var spec agent.Spec
		if err := ws.Prepare(ctx, r, id, PlannerSignIns(r, model), &spec, nil); err != nil {
			return err
		}
		s.Container = spec.Container
		return live.Prepare(ctx, s.Container)
	}()
	if err != nil {
		return nil, errors.Join(err, s.Close())
	}
	return s, nil
}

// Close removes the session's containers and volume, and lets the next
// session start. No context stops it: it runs on every way out.
func (s *PlanSession) Close() error {
	defer s.lock.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	return s.ws.Remove(ctx, s.id)
}

// TranscriptPaths are the host files a plan session's transcript is kept
// in, its own and its subagents', by the session's run id.
func TranscriptPaths(r *Repo, run string) (main, subagents string) {
	return filepath.Join(runsDir(r), run+".jsonl"), filepath.Join(runsDir(r), run+".subagents.jsonl")
}

// doorConnections is how many connections ServeDoor serves at once, and
// how many more it refuses at once: the session asks for them, so both are
// bounded.
const doorConnections = 8

// doorEndGrace is how long the requests side has to end after the
// responses side did, for the two to count as ending together.
const doorEndGrace = 2 * time.Second

// doorLine is the longest line of the control pipe that is read whole; a
// connection's is a few digits.
const doorLine = 256

// ServeDoor serves the door command, an MCP server on the host, to the
// session in the running container name, through its relay
// (container.RelayCmd): for each connection the session makes, a server
// whose stdin and stdout two docker exec processes join to the
// connection's pipes. A connection over doorConnections is closed, not
// left waiting. It waits for the container to start and serves until ctx
// ends; then none of its processes is left.
func ServeDoor(ctx context.Context, name string, door []string) error {
	listen, err := container.RelayListenArgs(name)
	if err != nil {
		return err
	}
	env, err := container.HostEnv(os.Environ(), nil)
	if err != nil {
		return err
	}
	var conns sync.WaitGroup
	defer conns.Wait()
	slots, refusals := make(chan struct{}, doorConnections), make(chan struct{}, doorConnections)
	for ctx.Err() == nil {
		if err := listenDoor(ctx, listen, env, func(conn string) {
			if _, err := container.RelayInArgs(name, conn); err != nil {
				return // not a connection: it takes no slot, and its text is the container's, never printed
			}
			c := doorConn{name: name, conn: conn, door: door, env: env}
			select {
			case slots <- struct{}{}:
				conns.Go(func() {
					defer func() { <-slots }()
					if err := c.serve(ctx); err != nil && ctx.Err() == nil {
						fmt.Fprintf(os.Stderr, "factory: the planner's factory tools, connection %s: %v\r\n", conn, err)
					}
				})
				return
			default:
			}
			select {
			case refusals <- struct{}{}:
				fmt.Fprintf(os.Stderr, "factory: the planner's factory tools: connection %s closed, %d are open already\r\n", conn, doorConnections)
				conns.Go(func() {
					defer func() { <-refusals }()
					c.release(ctx)
				})
			default: // a container that asks faster than it can be refused
			}
		}); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
		case <-time.After(200 * time.Millisecond):
		}
	}
	return nil
}

// listenDoor calls connect with each connection the container names on the
// control pipe, until the listener ends: there is no container yet, or it
// is gone. The container writes what it likes there, so a line that is not
// a connection, or longer than doorLine, is skipped.
func listenDoor(ctx context.Context, listen, env []string, connect func(conn string)) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	listener := exec.CommandContext(ctx, "docker", listen...)
	listener.Env, listener.WaitDelay = env, 5*time.Second
	out, err := listener.StdoutPipe()
	if err != nil {
		return err
	}
	if err := listener.Start(); err != nil {
		return err
	}
	lines := bufio.NewReaderSize(out, doorLine)
	for {
		line, long, err := lines.ReadLine()
		if err != nil {
			break
		}
		for long && err == nil {
			line = nil
			_, long, err = lines.ReadLine()
		}
		if line != nil {
			connect(string(line))
		}
	}
	cancel()
	_ = listener.Wait() // its end says nothing new: ctx says whether to listen again
	return nil
}

// doorRestarts is how often a connection's server is started again in
// place when it fails before it answered anything.
const doorRestarts = 5

// doorReplay is the most of a connection's first requests kept to send
// again to a server started in place of one that failed.
const doorReplay = 1 << 20

// doorRequests carries a connection's requests to its server, and keeps
// them until a server answers, so the server started in place of one that
// failed at its start gets them too.
type doorRequests struct {
	answered atomic.Bool // a server wrote something back

	mu      sync.Mutex
	pending []byte
	server  io.WriteCloser // the running server's stdin, or nil
	ended   bool           // the session closed the connection
}

// Write sends p, requests from the session, to the server.
func (r *doorRequests) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case r.answered.Load():
		r.pending = nil
	case len(r.pending)+len(p) > doorReplay:
		r.answered.Store(true) // too much to send again: the server stands or the connection falls
		r.pending = nil
	default:
		r.pending = append(r.pending, p...)
	}
	if r.server != nil {
		_, _ = r.server.Write(p) // a server that died is seen by its exit
	}
	return len(p), nil
}

// attach makes stdin the server's, and sends it what no server answered.
func (r *doorRequests) attach(stdin io.WriteCloser) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.server = stdin
	_, _ = stdin.Write(r.pending)
	if r.ended {
		stdin.Close()
	}
}

// end closes the server's stdin: the session closed the connection.
func (r *doorRequests) end() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ended = true
	if r.server != nil {
		r.server.Close()
	}
}

// doorResponses notes that a server answered.
type doorResponses struct {
	io.Writer
	answered *atomic.Bool
}

func (w doorResponses) Write(p []byte) (int, error) {
	w.answered.Store(true)
	return w.Writer.Write(p)
}

// doorConn is one connection of the session in container name to its
// door, by the name its relay gave it on the control pipe.
type doorConn struct {
	name, conn string
	door, env  []string
}

// release ends the connection's relay, which waits on its pipes, so the
// session sees the server close.
func (c doorConn) release(ctx context.Context) {
	args, err := container.RelayCloseArgs(c.name, c.conn)
	if err != nil {
		return // not a connection: there is no relay to end
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Env, cmd.WaitDelay = c.env, 5*time.Second
	_ = cmd.Run() // a relay that is gone needs no ending
}

// serve serves the connection. A server that fails before it answered
// anything, at its start, say, is started again on the same connection,
// with the requests sent so far. One that ends later takes the connection
// with it: closing the responses lets the relay end, so the session sees
// the server close and can connect to a new one. When the responses side
// fails, the relay is ended (release) and the error returned.
func (c doorConn) serve(ctx context.Context) error {
	requests, err := container.RelayInArgs(c.name, c.conn)
	if err != nil {
		return nil // not a connection: the container writes what it likes
	}
	responses, err := container.RelayOutArgs(c.name, c.conn)
	if err != nil {
		return nil
	}
	parent := ctx
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	outR, outW, err := os.Pipe()
	if err != nil {
		c.release(parent)
		return err
	}
	var reqs doorRequests
	from := exec.CommandContext(ctx, "docker", requests...)
	from.Env, from.Stdout, from.WaitDelay = c.env, &reqs, 5*time.Second
	to := exec.CommandContext(ctx, "docker", responses...)
	to.Env, to.Stdin, to.WaitDelay = c.env, outR, 5*time.Second
	if err := from.Start(); err != nil {
		outR.Close()
		outW.Close()
		c.release(parent)
		return err
	}
	fromDone := make(chan struct{})
	go func() {
		_ = from.Wait() // its end is the connection's, whatever its exit
		reqs.end()
		close(fromDone)
	}()
	err = to.Start()
	outR.Close()
	if err != nil {
		outW.Close()
		c.release(parent)
		cancel()
		<-fromDone
		return fmt.Errorf("sending it the responses: %w", err)
	}
	// The responses side ends last, once the server's output is closed. One
	// that ends while the session still sends requests has failed: the relay
	// may still wait for it, so it is ended, and the connection with it.
	var closing atomic.Bool
	toDone := make(chan error, 1)
	go func() {
		err := to.Wait()
		failed := !closing.Load()
		select {
		case <-fromDone:
			failed = false
		default:
		}
		if !failed {
			toDone <- nil
			return
		}
		c.release(parent)
		// A container that went away ends both sides at once, in either
		// order: that is the session's end, not a failure.
		select {
		case <-fromDone:
			toDone <- nil
			return
		case <-time.After(doorEndGrace):
		}
		cancel()
		toDone <- fmt.Errorf("sending it the responses ended early: %w", cmp.Or(err, errors.New("docker exec exited")))
	}()
	var startErr error
	for try := 0; ctx.Err() == nil; try++ {
		server := exec.CommandContext(ctx, c.door[0], c.door[1:]...)
		server.Stdout, server.Stderr, server.WaitDelay = doorResponses{outW, &reqs.answered}, os.Stderr, 5*time.Second
		var stdin io.WriteCloser
		if stdin, startErr = server.StdinPipe(); startErr != nil {
			break
		}
		if startErr = server.Start(); startErr != nil {
			break
		}
		reqs.attach(stdin)
		if server.Wait() == nil || reqs.answered.Load() || try >= doorRestarts {
			break
		}
		gone := false
		select {
		case <-fromDone: // the session closed the connection, or the container is gone
			gone = true
		case <-ctx.Done():
			gone = true
		case <-time.After(500 * time.Millisecond):
		}
		if gone {
			break
		}
	}
	closing.Store(true)
	outW.Close()
	toErr := <-toDone
	cancel()
	<-fromDone
	if parent.Err() != nil {
		return nil
	}
	return errors.Join(startErr, toErr)
}

// Door is the planner's door for repo r (door.Server), for a session on
// model, a pinned id; gh reads its GitHub.
func Door(r *Repo, model string, gh door.GitHub) (*mcp.Server, error) {
	return door.Server(doorBacklog{r, model}, gh, PlanSchema, BriefSchema)
}

// doorBacklog is a repo's beads as the door reads and files them, for a
// session on model.
type doorBacklog struct {
	*Repo
	model string
}

func (b doorBacklog) List(ctx context.Context, status, label string) ([]beads.Bead, error) {
	return b.BD.List(ctx, status, label)
}

func (b doorBacklog) Show(ctx context.Context, id string) (*beads.Bead, error) {
	return b.BD.Show(ctx, id)
}

func (b doorBacklog) Comments(ctx context.Context, id string) ([]beads.Note, error) {
	return b.BD.Comments(ctx, id)
}

func (b doorBacklog) Brief(ctx context.Context) ([]byte, error) {
	br, err := LoadBrief(ctx, b.Repo)
	if err != nil {
		return nil, err
	}
	return json.MarshalIndent(br, "", "  ")
}

func (b doorBacklog) SetBrief(ctx context.Context, brief []byte) (string, error) {
	return SaveBrief(ctx, b.Repo, brief)
}

// File checks the plan and files it, as the planning session.
func (b doorBacklog) File(ctx context.Context, plan []byte) (string, error) {
	var logged string
	reportProblem(b.Repo, events.Event{}, plan, &logged)
	p, err := CheckPlan(ctx, b.Repo, plan)
	if err != nil {
		return "", fmt.Errorf("the plan was rejected; nothing was written. Fix every error and file it again:\n%w", err)
	}
	return ApplyPlan(ctx, b.Repo, p, b.model, "interactive")
}
