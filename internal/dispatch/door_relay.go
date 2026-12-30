package dispatch

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ericschaal/factory/internal/container"
)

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
