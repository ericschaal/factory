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
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/sh"
)

type httpBeads struct {
	*beads.Client
	address string
	client  *http.Client
}

func startBDServer(t *testing.T, repo string) *httpBeads {
	t.Helper()
	server, err := launchBDServer(t, func() *exec.Cmd {
		cmd := exec.Command("bd", "serve", "--addr", "127.0.0.1:0")
		cmd.Dir = repo
		cmd.Env = append(cmd.Environ(), "BEADS_SERVE_TOKEN_FILE=")
		return cmd
	})
	if err != nil {
		t.Fatal(err)
	}
	return server
}

func launchBDServer(t *testing.T, newCmd func() *exec.Cmd) (*httpBeads, error) {
	t.Helper()
	server, err := tryBDServer(t, newCmd())
	if errors.Is(err, errBDServeExited) && strings.Contains(err.Error(), "timeout waiting for proxy to become ready") {
		return tryBDServer(t, newCmd())
	}
	return server, err
}

func tryBDServer(t *testing.T, cmd *exec.Cmd) (*httpBeads, error) {
	t.Helper()
	var log bytes.Buffer
	cmd.Stderr = &log
	cmd.WaitDelay = sh.WaitDelay
	output, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}

	address, err := bdServeAddress(output)
	if err != nil {
		_ = cmd.Process.Kill()
		err = errors.Join(err, cmd.Wait())
		return nil, fmt.Errorf("%w\n%s", err, log.String())
	}

	server := &httpBeads{
		Client:  &beads.Client{Dir: cmd.Dir},
		address: address,
		client:  &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{}},
	}
	t.Cleanup(func() {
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
			_ = cmd.Process.Kill()
			t.Errorf("timed out stopping bd serve (%v)\n%s", <-wait, log.String())
		}
	})
	return server, nil
}

var errBDServeExited = errors.New("bd serve exited before listening")

func bdServeAddress(output io.ReadCloser) (string, error) {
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
	case addr := <-address:
		if addr == "" {
			return "", errBDServeExited
		}
		return addr, nil
	case <-time.After(30 * time.Second):
		_ = output.Close()
		<-address
		return "", errors.New("timed out starting bd serve")
	}
}

func TestStartBDServer(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not installed")
	}
	const (
		proxyTimeout = "echo 'timeout waiting for proxy to become ready on 127.0.0.1:1234' >&2; exit 1"
		listen       = `trap 'exit 0' INT
echo 'bd serve: listening on http://127.0.0.1:4321'
read -r line`
	)
	for _, tc := range []struct {
		name    string
		scripts []string
		wantErr string
	}{
		{
			name:    "proxy timeout then success",
			scripts: []string{proxyTimeout, listen},
		},
		{
			name:    "permanent error",
			scripts: []string{"echo 'permission denied' >&2; exit 1"},
			wantErr: "permission denied",
		},
		{
			name:    "second proxy timeout",
			scripts: []string{proxyTimeout, "echo 'second attempt' >&2; " + proxyTimeout},
			wantErr: "second attempt\ntimeout waiting for proxy to become ready",
		},
		{
			name:    "stdout closed while still running",
			scripts: []string{"exec >&-; read -r line"},
			wantErr: "bd serve exited before listening",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var cmd *exec.Cmd
			attempts := 0
			server, err := launchBDServer(t, func() *exec.Cmd {
				if cmd != nil && cmd.ProcessState == nil {
					t.Fatal("previous attempt was not reaped before retry")
				}
				if attempts >= len(tc.scripts) {
					t.Fatal("unexpected startup attempt")
				}
				cmd = exec.Command("sh", "-c", tc.scripts[attempts])
				attempts++
				// Keep read blocked until the server is stopped.
				if _, err := cmd.StdinPipe(); err != nil {
					t.Fatal(err)
				}
				return cmd
			})
			if attempts != len(tc.scripts) {
				t.Fatalf("got %d attempts, want %d: %v", attempts, len(tc.scripts), err)
			}
			if tc.wantErr != "" {
				if server != nil || err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("got server %v, error %v, want failure containing %q", server, err, tc.wantErr)
				}
				if cmd.ProcessState == nil {
					t.Fatal("failed attempt was not reaped before return")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if server.address != "http://127.0.0.1:4321" {
				t.Fatalf("got address %q, want second server", server.address)
			}
		})
	}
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

func issuePath(id string) string {
	return "/v0/beads/issues/" + url.PathEscape(id)
}

func fixtureWriteActor(actor string) string {
	if actor == "" {
		return fixtureActor
	}
	return actor
}

func (s *httpBeads) Show(ctx context.Context, id string) (*beads.Bead, error) {
	var bead beads.Bead
	if err := s.request(ctx, http.MethodGet, issuePath(id), nil, &bead); err != nil {
		return nil, err
	}
	return &bead, nil
}

func (s *httpBeads) ListByIDs(ctx context.Context, ids ...string) ([]beads.Bead, error) {
	var result struct {
		Issues []beads.Bead `json:"issues"`
	}
	err := s.request(ctx, http.MethodPost, "/v0/beads/issues:batchGet", map[string][]string{"ids": ids}, &result)
	return result.Issues, err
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
	return s.issuePage(ctx, "/v0/beads/issues", query)
}

func (s *httpBeads) issuePage(ctx context.Context, path string, query url.Values) ([]beads.Bead, error) {
	var page struct {
		Items   []beads.Bead `json:"items"`
		HasMore bool         `json:"has_more"`
	}
	if err := s.request(ctx, http.MethodGet, path+"?"+query.Encode(), nil, &page); err != nil {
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
	path := issuePath(id) + "?include_comments=true"
	err := s.request(ctx, http.MethodGet, path, nil, &issue)
	return issue.Comments, err
}

func (s *httpBeads) Comment(ctx context.Context, id, actor, text string) error {
	return s.request(ctx, http.MethodPost, issuePath(id)+"/comments",
		map[string]string{"author": fixtureWriteActor(actor), "text": text}, nil)
}

func (s *httpBeads) Update(ctx context.Context, id, actor string, u beads.Update) error {
	// The HTTP fixture's patch can guard status and assignee only. Exercise
	// the production revision check whenever the caller supplied one.
	if u.IfRevision != "" {
		return s.Client.Update(ctx, id, actor, u)
	}
	patch := make(map[string]any)
	if u.Status != "" {
		patch["status"] = u.Status
	}
	if u.Assignee != nil {
		patch["assignee"] = *u.Assignee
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
	if len(u.Add) > 0 {
		patch["add_labels"] = u.Add
	}
	if len(u.Remove) > 0 {
		patch["remove_labels"] = u.Remove
	}
	if len(patch) == 0 {
		return s.Client.Update(ctx, id, actor, u)
	}

	body := struct {
		Actor            string         `json:"actor"`
		Patch            map[string]any `json:"patch"`
		ExpectedStatus   string         `json:"expected_status,omitempty"`
		ExpectedAssignee *string        `json:"expected_assignee,omitempty"`
	}{fixtureWriteActor(actor), patch, u.IfStatus, u.IfAssignee}
	return s.request(ctx, http.MethodPatch, issuePath(id), body, nil)
}

func (s *httpBeads) Create(ctx context.Context, actor, title, typ, priority, description string, deps []string) (string, error) {
	var explicitPriority *int
	if p, err := strconv.Atoi(strings.TrimPrefix(strings.ToUpper(priority), "P")); err == nil {
		explicitPriority = &p
	}
	return s.create(ctx, actor, beads.Spec{Title: title, Type: typ, Description: description, Deps: deps}, explicitPriority)
}

// bd serve attributes the create operation without setting the bead's
// CreatedBy field. Dispatcher filing uses the embedded CLI client's File.
func (s *httpBeads) createFixture(ctx context.Context, spec beads.Spec) (string, error) {
	return s.create(ctx, "eric", spec, &spec.Priority)
}

func (s *httpBeads) create(ctx context.Context, actor string, spec beads.Spec, priority *int) (string, error) {
	type dependency struct {
		Target string `json:"target_id"`
		Type   string `json:"type"`
	}
	var deps []dependency
	for _, value := range spec.Deps {
		typ, target, typed := strings.Cut(value, ":")
		if !typed || typ == "external" {
			typ, target = "blocks", value
		}
		deps = append(deps, dependency{Target: target, Type: typ})
	}
	body := struct {
		Actor         string       `json:"actor"`
		Title         string       `json:"title"`
		Type          string       `json:"issue_type,omitempty"`
		Description   string       `json:"description,omitempty"`
		Design        string       `json:"design,omitempty"`
		Acceptance    string       `json:"acceptance_criteria,omitempty"`
		Status        string       `json:"status,omitempty"`
		Priority      *int         `json:"priority,omitempty"`
		Labels        []string     `json:"labels,omitempty"`
		Parent        string       `json:"parent_id,omitempty"`
		InheritLabels bool         `json:"inherit_labels_from_parent,omitempty"`
		Dependencies  []dependency `json:"dependencies,omitempty"`
	}{
		Actor: fixtureWriteActor(actor), Title: spec.Title, Type: spec.Type,
		Description: spec.Description, Design: spec.Design, Acceptance: spec.Acceptance,
		Status: spec.Status, Priority: priority, Labels: spec.Labels, Parent: spec.Parent,
		InheritLabels: spec.Parent != "", Dependencies: deps,
	}
	var issue struct {
		ID string `json:"id"`
	}
	if err := s.request(ctx, http.MethodPost, "/v0/beads/issues", body, &issue); err != nil {
		return "", err
	}
	if issue.ID == "" {
		return "", errors.New("bd serve returned an issue without an ID")
	}
	return issue.ID, nil
}

func (s *httpBeads) Claim(ctx context.Context, id, actor string) error {
	return s.request(ctx, http.MethodPost, issuePath(id)+":claim",
		map[string]string{"actor": fixtureWriteActor(actor)}, nil)
}

func (s *httpBeads) Ready(ctx context.Context, anyLabel []string) ([]beads.Bead, error) {
	return s.issuePage(ctx, "/v0/beads/ready",
		url.Values{"limit": {"0"}, "sort": {"priority"}, "brief": {"true"}, "label_any": anyLabel})
}

func (s *httpBeads) Children(ctx context.Context, id string) ([]beads.Bead, error) {
	return s.issuePage(ctx, "/v0/beads/issues",
		url.Values{"limit": {"0"}, "sort": {"priority"}, "brief": {"true"}, "parent": {id}, "all": {"true"}})
}

func (s *httpBeads) Deps(ctx context.Context, id string) ([]beads.Dep, error) {
	var related struct {
		Items []beads.Dep `json:"items"`
	}
	err := s.request(ctx, http.MethodGet, issuePath(id)+"/related?direction=out", nil, &related)
	return related.Items, err
}

func (s *httpBeads) Blocks(ctx context.Context, id string) ([]beads.Bead, error) {
	query := url.Values{"direction": {"in"}, "type": {"blocks"}}
	var related struct {
		Items []beads.Bead `json:"items"`
	}
	err := s.request(ctx, http.MethodGet, issuePath(id)+"/related?"+query.Encode(), nil, &related)
	return related.Items, err
}

func (h *harness) useBDWrapper(path string) {
	h.setBD(&beads.Client{Dir: h.repo, Bin: path})
}

// setBD swaps the repo's bd for bd once no refinement round is going: a
// round reads it from its own goroutine.
func (h *harness) setBD(bd beadStore) {
	h.waitRefine()
	h.r.BD = bd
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

	first, err := cli.File(t.Context(), "eric", beads.Spec{Source: beadtype.Planned,
		Title: "First", Description: "Full planning text", Type: "task", Labels: []string{"parity"}, Priority: 0,
	})
	if err != nil {
		t.Fatal(err)
	}
	second, err := cli.File(t.Context(), "eric", beads.Spec{Source: beadtype.Planned, Title: "Second", Type: "task", Priority: 2})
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
		stale := beads.Update{IfStatus: beads.StatusOpen, Add: []string{"stale"}, Remove: []string{"parity"}}
		for _, update := range []func(context.Context, string, string, beads.Update) error{cli.Update, server.Update} {
			if err := update(t.Context(), first, "eric", stale); !errors.Is(err, beads.ErrGuard) {
				t.Fatalf("stale labels-only update: %v", err)
			}
			unchanged, err := cli.Show(t.Context(), first)
			if err != nil {
				t.Fatal(err)
			}
			assertBDReadMatch(t, unchanged, want)
		}

		labelsOnly := beads.Update{IfStatus: beads.StatusBlocked, Add: []string{"rated"}}
		if err := server.Update(t.Context(), first, "eric", labelsOnly); err != nil {
			t.Fatal(err)
		}
		rated, err := cli.Show(t.Context(), first)
		if err != nil {
			t.Fatal(err)
		}
		if rated.Status != beads.StatusBlocked || !rated.Has("rated") {
			t.Fatalf("CLI read after HTTP labels-only update: %+v", rated)
		}

		assigneeGuard := beads.Update{IfAssignee: beads.Ptr("worker"), Add: []string{"assigned-rating"}}
		if err := cli.Update(t.Context(), first, "eric", assigneeGuard); !errors.Is(err, beads.ErrGuard) {
			t.Fatalf("stale assignee on a labels-only update: %v", err)
		}
		stillRated, err := cli.Show(t.Context(), first)
		if err != nil {
			t.Fatal(err)
		}
		assertBDReadMatch(t, stillRated, rated)
		assigneeGuard.IfAssignee = beads.Ptr("")
		if err := cli.Update(t.Context(), first, "eric", assigneeGuard); err != nil {
			t.Fatal(err)
		}
		assignedRating, err := cli.Show(t.Context(), first)
		if err != nil {
			t.Fatal(err)
		}
		if assignedRating.Assignee != "" || assignedRating.Status != beads.StatusBlocked || !assignedRating.Has("assigned-rating") {
			t.Fatalf("CLI read after assignee-guarded labels-only update: %+v", assignedRating)
		}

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
		old := beads.Update{IfRevision: assignedRating.Revision, State: map[string]string{"parity": "stale"}}
		if err := server.Update(t.Context(), first, "worker", old); !errors.Is(err, beads.ErrGuard) {
			t.Fatalf("stale revision: %v, want the fixture to reject the write", err)
		}
	})

	t.Run("creation and dependencies", func(t *testing.T) {
		parent, err := server.createFixture(t.Context(), beads.Spec{Title: "Parent", Type: "epic", Priority: 2})
		if err != nil {
			t.Fatal(err)
		}
		child, err := server.createFixture(t.Context(), beads.Spec{
			Title: "Child", Type: "task", Parent: parent, Priority: 0,
			Labels: []string{"fixture"}, Acceptance: "- [ ] complete",
			Deps: []string{first, "discovered-from:" + second},
		})
		if err != nil {
			t.Fatal(err)
		}
		created, err := cli.Show(t.Context(), child)
		if err != nil {
			t.Fatal(err)
		}
		if created.Parent != parent || created.Priority != 0 || !created.Has("fixture") ||
			created.AcceptanceCriteria != "- [ ] complete" {
			t.Fatalf("CLI read after HTTP create: %+v", created)
		}
		const external = "external:review:target"
		run(t, repo, "bd", "--actor", "eric", "dep", "add", child, external, "--type", "blocks")
		gotDeps, err := server.Deps(t.Context(), child)
		if err != nil {
			t.Fatal(err)
		}
		wantDeps, err := cli.Deps(t.Context(), child)
		if err != nil {
			t.Fatal(err)
		}
		assertBDReadMatch(t, gotDeps, wantDeps)
		if len(wantDeps) == 0 || slices.ContainsFunc(wantDeps, func(dep beads.Dep) bool {
			return dep.DependsOn == external
		}) {
			t.Fatalf("want resolved neighbors with the external edge omitted, got %+v", wantDeps)
		}
		blocked, err := server.Blocks(t.Context(), first)
		if err != nil || len(blocked) != 1 || blocked[0].ID != child {
			t.Fatalf("HTTP blocking dependents = %+v, %v", blocked, err)
		}
		children, err := server.Children(t.Context(), parent)
		if err != nil {
			t.Fatal(err)
		}
		wantChildren, err := cli.Children(t.Context(), parent)
		if err != nil {
			t.Fatal(err)
		}
		assertBDReadMatch(t, children, wantChildren)
	})

	t.Run("claims and close", func(t *testing.T) {
		id, err := server.createFixture(t.Context(), beads.Spec{
			Title: "Available", Type: "task", Priority: 2, Labels: []string{"claim-parity"},
		})
		if err != nil {
			t.Fatal(err)
		}
		ready, err := server.Ready(t.Context(), []string{"claim-parity"})
		if err != nil || len(ready) != 1 || ready[0].ID != id {
			t.Fatalf("HTTP ready = %+v, %v", ready, err)
		}
		results := make(chan error, 2)
		for _, actor := range []string{"worker-a", "worker-b"} {
			go func() { results <- server.Claim(t.Context(), id, actor) }()
		}
		if a, b := <-results, <-results; (a == nil) == (b == nil) {
			t.Fatalf("expected one successful claim, got %v and %v", a, b)
		}
		claimed, err := cli.Show(t.Context(), id)
		if err != nil || claimed.Assignee == "" || claimed.Status != beads.StatusInProgress {
			t.Fatalf("CLI read after HTTP claim = %+v, %v", claimed, err)
		}
		if err := server.Update(t.Context(), id, "different-worker", beads.Update{Assignee: beads.Ptr("different-worker")}); err == nil {
			t.Fatal("unguarded HTTP update stole the claim")
		}
		if err := server.Close(t.Context(), id, "different-worker", "foreign close"); err == nil {
			t.Fatal("close by an actor who does not own the claim succeeded")
		}
		stillClaimed, err := cli.Show(t.Context(), id)
		if err != nil || stillClaimed.Assignee != claimed.Assignee || stillClaimed.Status != claimed.Status {
			t.Fatalf("CLI read after refused close = %+v, %v", stillClaimed, err)
		}
		if err := server.Close(t.Context(), id, claimed.Assignee, "first close"); err != nil {
			t.Fatal(err)
		}
		if err := server.Close(t.Context(), id, claimed.Assignee, "second close"); err != nil {
			t.Fatal(err)
		}
		closed, err := cli.Show(t.Context(), id)
		if err != nil || closed.Status != beads.StatusClosed || closed.CloseReason != "first close" {
			t.Fatalf("CLI read after close = %+v, %v", closed, err)
		}
	})

	t.Run("comments", func(t *testing.T) {
		if err := cli.Comment(t.Context(), first, "", "from CLI\nsecond line"); err != nil {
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
		if len(want) != 2 || slices.ContainsFunc(want, func(n beads.Note) bool {
			return n.Author != fixtureActor
		}) || !slices.ContainsFunc(want, func(n beads.Note) bool {
			return n.Text == "from HTTP\nsecond line"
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
