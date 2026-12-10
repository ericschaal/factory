package dispatch

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads"
)

type httpBeads struct {
	*beads.Client
	actor   string
	address string
	client  *http.Client
}

func startBDServer(t *testing.T, repo string) *httpBeads {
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

	server := &httpBeads{
		Client: &beads.Client{Dir: repo},
		client: &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{}},
	}
	t.Cleanup(func() {
		defer cancel()
		server.client.CloseIdleConnections()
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
	server.actor = fixtureBDActor(t.Context(), repo)
	return server
}

func fixtureBDActor(ctx context.Context, repo string) string {
	for _, key := range []string{"BEADS_ACTOR", "BD_ACTOR"} {
		if actor := os.Getenv(key); actor != "" {
			return actor
		}
	}
	cmd := exec.CommandContext(ctx, "git", "config", "user.name")
	cmd.Dir = repo
	if out, err := cmd.Output(); err == nil && strings.TrimSpace(string(out)) != "" {
		return strings.TrimSpace(string(out))
	}
	if actor := os.Getenv("USER"); actor != "" {
		return actor
	}
	return "unknown"
}

func (s *httpBeads) request(ctx context.Context, method, path string, body, result any) error {
	var payload io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		payload = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, s.address+path, payload)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		return err
	}
	switch res.StatusCode {
	case http.StatusOK:
		if result == nil {
			return nil
		}
		return json.Unmarshal(data, result)
	case http.StatusNotFound:
		return beads.ErrNotFound
	case http.StatusConflict:
		var problem struct {
			Code string `json:"code"`
		}
		if json.Unmarshal(data, &problem) == nil && problem.Code == "precondition_failed" {
			return fmt.Errorf("bd serve %s: %w", path, beads.ErrGuard)
		}
	}
	return fmt.Errorf("bd serve %s %s: %s: %s", method, path, res.Status, data)
}

func (s *httpBeads) Show(ctx context.Context, id string) (*beads.Bead, error) {
	var bead beads.Bead
	if err := s.request(ctx, http.MethodGet, "/v0/beads/issues/"+url.PathEscape(id), nil, &bead); err != nil {
		return nil, err
	}
	return &bead, nil
}

func (s *httpBeads) List(ctx context.Context, status, label string) ([]beads.Bead, error) {
	return s.list(ctx, status, label, true)
}

func (s *httpBeads) ListFull(ctx context.Context, status, label string) ([]beads.Bead, error) {
	return s.list(ctx, status, label, false)
}

func (s *httpBeads) list(ctx context.Context, status, label string, brief bool) ([]beads.Bead, error) {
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
	if err := s.request(ctx, http.MethodGet, "/v0/beads/issues?"+query.Encode(), nil, &page); err != nil {
		return nil, err
	}
	if page.HasMore {
		return nil, errors.New("bd serve returned a partial page for an unlimited list")
	}
	return page.Items, nil
}

func (s *httpBeads) Comments(ctx context.Context, id string) ([]beads.Note, error) {
	var issue struct {
		Comments []beads.Note `json:"comments"`
	}
	path := "/v0/beads/issues/" + url.PathEscape(id) + "?include_comments=true"
	err := s.request(ctx, http.MethodGet, path, nil, &issue)
	return issue.Comments, err
}

func (s *httpBeads) Comment(ctx context.Context, id, actor, text string) error {
	if actor == "" {
		actor = s.actor
	}
	return s.request(ctx, http.MethodPost, "/v0/beads/issues/"+url.PathEscape(id)+"/comments",
		map[string]string{"author": actor, "text": text}, nil)
}

func (s *httpBeads) Update(ctx context.Context, id, actor string, u beads.Update) error {
	if u.IfStatus == "" && u.IfAssignee == nil {
		return s.Client.Update(ctx, id, actor, u)
	}
	patch := make(map[string]any)
	if u.Status != "" {
		patch["status"] = u.Status
	}
	if u.Assignee != nil {
		patch["assignee"] = *u.Assignee
	}
	if len(u.Add) > 0 {
		patch["add_labels"] = u.Add
	}
	if len(u.Remove) > 0 {
		patch["remove_labels"] = u.Remove
	}
	if u.Text != nil {
		patch["title"] = u.Text.Title
		patch["description"] = u.Text.Description
		patch["acceptance_criteria"] = u.Text.Acceptance
		patch["design"] = u.Text.Design
		patch["priority"] = u.Text.Priority
	}
	if u.Priority != nil {
		patch["priority"] = *u.Priority
	}
	if u.State != nil {
		patch["metadata"] = map[string]any{"merge": map[string]any{beads.MetaKey: u.State}}
	}
	if len(patch) == 0 {
		return s.Client.Update(ctx, id, actor, u)
	}

	if actor == "" {
		actor = s.actor
	}
	body := struct {
		Actor            string         `json:"actor"`
		Patch            map[string]any `json:"patch"`
		ExpectedStatus   string         `json:"expected_status,omitempty"`
		ExpectedAssignee *string        `json:"expected_assignee,omitempty"`
	}{actor, patch, u.IfStatus, u.IfAssignee}
	return s.request(ctx, http.MethodPatch, "/v0/beads/issues/"+url.PathEscape(id), body, nil)
}

func (h *harness) useBDWrapper(path string) {
	cli := &beads.Client{Dir: h.repo, Bin: path}
	h.bd = cli
	h.r.BD = cli
}

func TestBDReadServerMatchesCLI(t *testing.T) {
	for _, tool := range []string{"git", "bd", "dolt"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " not installed")
		}
	}
	t.Parallel()
	repo := t.TempDir()
	run(t, repo, "git", "init", "-q")
	initBeads(t, repo)
	server := startBDServer(t, repo)
	cli := &beads.Client{Dir: repo}

	first, err := cli.File(t.Context(), "eric", beads.Spec{
		Title: "First", Description: "Full planning text", Type: "task", Labels: []string{"parity"}, Priority: 0,
	})
	if err != nil {
		t.Fatal(err)
	}
	second, err := cli.File(t.Context(), "eric", beads.Spec{Title: "Second", Type: "task", Priority: 2})
	if err != nil {
		t.Fatal(err)
	}
	if err := cli.Update(t.Context(), first, "eric", beads.Update{
		IfStatus: beads.StatusOpen, IfAssignee: beads.Ptr(""),
		Status: beads.StatusBlocked, State: map[string]string{"parity": "guarded CLI write"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := cli.Close(t.Context(), second, "eric", "parity probe"); err != nil {
		t.Fatal(err)
	}

	got, err := server.Show(t.Context(), first)
	if err != nil {
		t.Fatal(err)
	}
	want, err := cli.Show(t.Context(), first)
	if err != nil {
		t.Fatal(err)
	}
	assertBDReadMatch(t, got, want)

	t.Run("guarded update", func(t *testing.T) {
		stale := beads.Update{IfStatus: beads.StatusOpen, Add: []string{"stale"}}
		if err := server.Update(t.Context(), first, "eric", stale); !errors.Is(err, beads.ErrGuard) {
			t.Fatalf("stale HTTP update: %v", err)
		}
		unchanged, err := cli.Show(t.Context(), first)
		if err != nil {
			t.Fatal(err)
		}
		assertBDReadMatch(t, unchanged, want)

		priority := 1
		update := beads.Update{
			IfStatus: beads.StatusBlocked, IfAssignee: beads.Ptr(""),
			Status: beads.StatusInProgress, Assignee: beads.Ptr("worker"),
			Add: []string{"applied"}, Remove: []string{"parity"}, Priority: &priority,
			Text:  &beads.Text{Title: "Revised", Description: "New text", Design: "New design", Acceptance: "New criteria"},
			State: map[string]string{"parity": "guarded HTTP write"},
		}
		if err := server.Update(t.Context(), first, "eric", update); err != nil {
			t.Fatal(err)
		}
		changed, err := cli.Show(t.Context(), first)
		if err != nil {
			t.Fatal(err)
		}
		if changed.Status != beads.StatusInProgress || changed.Assignee != "worker" ||
			changed.Priority != 1 || changed.Title != "Revised" || changed.Description != "New text" ||
			changed.Design != "New design" || changed.AcceptanceCriteria != "New criteria" ||
			!changed.Has("applied") || changed.Has("parity") ||
			!bytes.Contains(changed.Metadata[beads.MetaKey], []byte("guarded HTTP write")) {
			t.Fatalf("CLI read after HTTP update: %+v", changed)
		}
	})

	t.Run("comments", func(t *testing.T) {
		if err := cli.Comment(t.Context(), first, "cli-author", "from CLI\nsecond line"); err != nil {
			t.Fatal(err)
		}
		if err := server.Comment(t.Context(), first, "", "from HTTP\nsecond line"); err != nil {
			t.Fatal(err)
		}
		got, err := server.Comments(t.Context(), first)
		if err != nil {
			t.Fatal(err)
		}
		want, err := cli.Comments(t.Context(), first)
		if err != nil {
			t.Fatal(err)
		}
		assertBDReadMatch(t, got, want)
		if len(want) != 2 || !slices.ContainsFunc(want, func(n beads.Note) bool {
			return n.Author == server.actor && n.Text == "from HTTP\nsecond line"
		}) {
			t.Fatalf("CLI read after HTTP comment: %+v", want)
		}
	})

	for _, tc := range []struct {
		name, status, label string
		server, cli         func(context.Context, string, string) ([]beads.Bead, error)
	}{
		{"brief default", "", "", server.List, cli.List},
		{"full filtered", "open,in_progress", "applied", server.ListFull, cli.ListFull},
		{"full all", beads.StatusAll, "", server.ListFull, cli.ListFull},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.server(t.Context(), tc.status, tc.label)
			if err != nil {
				t.Fatal(err)
			}
			want, err := tc.cli(t.Context(), tc.status, tc.label)
			if err != nil {
				t.Fatal(err)
			}
			assertBDReadMatch(t, got, want)
		})
	}
}

func assertBDReadMatch(t *testing.T, got, want any) {
	t.Helper()
	gotJSON, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	wantJSON, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotJSON, wantJSON) {
		t.Errorf("HTTP: %s\n CLI: %s", gotJSON, wantJSON)
	}
}
