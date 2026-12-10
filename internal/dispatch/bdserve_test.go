package dispatch

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads"
)

type bdReadServer struct {
	address string
	client  *http.Client
	reads   atomic.Int64
}

func startBDReadServer(t *testing.T, repo string) *bdReadServer {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, "bd", "serve", "--addr", "127.0.0.1:0")
	cmd.Dir = repo
	log := &lockedBuffer{}
	cmd.Stderr = log
	output, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}

	server := &bdReadServer{
		client: &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{}},
	}
	t.Cleanup(func() {
		defer cancel()
		server.client.CloseIdleConnections()
		t.Logf("bd serve reads: %d", server.reads.Load())
		_ = cmd.Process.Signal(os.Interrupt)
		wait := make(chan error, 1)
		go func() { wait <- cmd.Wait() }()
		select {
		case err := <-wait:
			if err != nil {
				t.Errorf("stop bd serve: %v\n%s", err, log.String())
			}
		case <-time.After(5 * time.Second):
			cancel()
			t.Errorf("timed out stopping bd serve (%v)\n%s", <-wait, log.String())
		}
	})

	address := make(chan string, 1)
	go func() {
		defer close(address)
		scanner := bufio.NewScanner(output)
		for scanner.Scan() {
			if addr, ok := strings.CutPrefix(scanner.Text(), "bd serve: listening on "); ok {
				address <- addr
				return
			}
		}
	}()
	select {
	case server.address = <-address:
		if server.address == "" {
			t.Fatalf("bd serve exited before listening\n%s", log.String())
		}
	case <-time.After(30 * time.Second):
		t.Fatalf("timed out starting bd serve\n%s", log.String())
	}
	return server
}

func (s *bdReadServer) get(ctx context.Context, path string, result any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.address+path, nil)
	if err != nil {
		return err
	}
	res, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound {
		return beads.ErrNotFound
	}
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("bd serve %s: %s", path, res.Status)
	}
	if err := json.NewDecoder(res.Body).Decode(result); err != nil {
		return err
	}
	s.reads.Add(1)
	return nil
}

func (s *bdReadServer) Show(ctx context.Context, id string) (*beads.Bead, error) {
	var bead beads.Bead
	if err := s.get(ctx, "/v0/beads/issues/"+url.PathEscape(id), &bead); err != nil {
		return nil, err
	}
	return &bead, nil
}

func (s *bdReadServer) List(ctx context.Context, status, label string) ([]beads.Bead, error) {
	return s.list(ctx, status, label, true)
}

func (s *bdReadServer) ListFull(ctx context.Context, status, label string) ([]beads.Bead, error) {
	return s.list(ctx, status, label, false)
}

func (s *bdReadServer) list(ctx context.Context, status, label string, brief bool) ([]beads.Bead, error) {
	query := url.Values{"limit": {"0"}, "sort": {"priority"}}
	if status != "" {
		query.Set("status", status)
	}
	if label != "" {
		query.Set("label", label)
	}
	if brief {
		query.Set("brief", "true")
	}
	var page struct {
		Items   []beads.Bead `json:"items"`
		HasMore bool         `json:"has_more"`
	}
	if err := s.get(ctx, "/v0/beads/issues?"+query.Encode(), &page); err != nil {
		return nil, err
	}
	if page.HasMore {
		return nil, fmt.Errorf("bd serve returned a partial page for an unlimited list")
	}
	return page.Items, nil
}
