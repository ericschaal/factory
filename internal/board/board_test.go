package board

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/pipeline"
)

// fakeRepo records the moves that reached it.
type fakeRepo struct {
	name     string
	beads    []pipeline.BoardBead
	beadsErr error
	onBeads  func()
	// beadsFn, when set, answers the nth read of the beads, counted from 1
	// as each begins.
	beadsFn     func(ctx context.Context, n int) ([]pipeline.BoardBead, error)
	begun       int
	commentsErr error
	dropErrs    map[string]error
	mu          sync.Mutex
	moves       []string
	reads       int
	stamp       string
	brief       contract.Brief
	briefErr    error
	briefs      int
	idle        []contract.Goal
	line        *pipeline.LineSnapshot
	// goalsFn, when set, runs before the nth read of the goals answers,
	// counted from 1.
	goalsFn func(ctx context.Context, n int)
	// seen is the board's read of the bead each panel read was given.
	seen     []*pipeline.BoardBead
	onDetail func()
}

func (f *fakeRepo) Name() string {
	if f.name != "" {
		return f.name
	}
	return "app"
}

func (f *fakeRepo) Read(ctx context.Context) (Beads, func(context.Context) Goals) {
	bs, err := f.readBeads(ctx)
	f.mu.Lock()
	defer f.mu.Unlock()
	return Beads{Beads: bs, Err: err, Line: f.line}, f.readGoals
}

func (f *fakeRepo) readGoals(ctx context.Context) Goals {
	f.mu.Lock()
	f.briefs++
	n, fn := f.briefs, f.goalsFn
	f.mu.Unlock()
	if fn != nil {
		fn(ctx, n)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return Goals{Brief: f.brief, BriefErr: f.briefErr, Idle: f.idle}
}

// setGoals changes what the next read of the goals answers.
func (f *fakeRepo) setGoals(brief contract.Brief, briefErr error, idle []contract.Goal) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.brief, f.briefErr, f.idle = brief, briefErr, idle
}

func (f *fakeRepo) readBeads(ctx context.Context) ([]pipeline.BoardBead, error) {
	if f.onBeads != nil {
		f.onBeads()
	}
	f.mu.Lock()
	f.begun++
	n := f.begun
	f.mu.Unlock()
	if f.beadsFn != nil {
		b, err := f.beadsFn(ctx, n)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.reads++
		return b, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	if f.beadsErr != nil {
		return nil, f.beadsErr
	}
	if f.beads != nil {
		return f.beads, nil
	}
	return []pipeline.BoardBead{{ID: "a-1", Title: "A bead", Column: pipeline.ColLater, MeetsBar: true, Seen: "h1"}}, nil
}

func (f *fakeRepo) AnswerGoal(_ context.Context, id string, done bool) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.moves = append(f.moves, fmt.Sprintf("goal %s done=%v", id, done))
	return "goal " + id + " answered", nil
}

func (f *fakeRepo) Queue(_ context.Context, id, seen string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.moves = append(f.moves, "queue "+id+" "+seen)
	if seen != "h1" {
		return "", fmt.Errorf("%s: %w", id, pipeline.ErrStale)
	}
	// A stored snapshot holds the beads it read, so the move changes a copy.
	f.beads = slices.Clone(f.beads)
	for i := range f.beads {
		if f.beads[i].ID == id {
			f.beads[i].Column = pipeline.ColQueued
		}
	}
	return id + " queued", nil
}

func (f *fakeRepo) Approve(_ context.Context, id, seen string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.moves = append(f.moves, "approve "+id+" "+seen)
	if seen != "h1" {
		return "", fmt.Errorf("%s: %w", id, pipeline.ErrStale)
	}
	return id + " approved", nil
}

func (f *fakeRepo) Bead(_ context.Context, id string, seen *pipeline.BoardBead) (pipeline.BeadDetail, error) {
	f.mu.Lock()
	f.seen = append(f.seen, seen)
	f.mu.Unlock()
	if f.onDetail != nil {
		f.onDetail()
	}
	if id != "a-1" {
		return pipeline.BeadDetail{}, fmt.Errorf("%s: no such bead", id)
	}
	return pipeline.BeadDetail{BoardBead: pipeline.BoardBead{ID: id}, Description: "Why"}, nil
}

func (f *fakeRepo) Comments(_ context.Context, id string) ([]pipeline.Entry, error) {
	if f.commentsErr != nil {
		return nil, f.commentsErr
	}
	return []pipeline.Entry{{What: "comment", Detail: "Comment on " + id}}, nil
}

func (f *fakeRepo) Answer(_ context.Context, id, qid, choice, text string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.moves = append(f.moves, "answer "+id+" "+qid+" "+choice+" "+text)
	return id + " answered", nil
}

func (f *fakeRepo) Replan(_ context.Context, id, seen string, answers []pipeline.LeadAnswer, note string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.moves = append(f.moves, fmt.Sprintf("replan %s %s %v %s", id, seen, answers, note))
	if seen != "h1" {
		return "", fmt.Errorf("%s: %w", id, pipeline.ErrStale)
	}
	return id + " went to the planner", nil
}

func (f *fakeRepo) TakeBack(_ context.Context, id string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.moves = append(f.moves, "take back "+id)
	return id + " is back with you", nil
}

func (f *fakeRepo) Later(_ context.Context, id, seen string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.moves = append(f.moves, fmt.Sprintf("later %s %s", id, seen))
	if seen != "h1" {
		return "", fmt.Errorf("%s: %w", id, pipeline.ErrStale)
	}
	return id + " is set for later", nil
}

func (f *fakeRepo) Drop(_ context.Context, id, seen string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.moves = append(f.moves, strings.TrimSpace("drop "+id+" "+seen))
	if err, ok := f.dropErrs[id]; ok {
		return "", err
	}
	if seen != "" && seen != "h1" {
		return "", fmt.Errorf("%s: %w", id, pipeline.ErrStale)
	}
	return id + ": drop requested", nil
}

func (f *fakeRepo) Stamp() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.stamp
}

// read is how many reads of the beads have begun and how many are done.
func (f *fakeRepo) read() (begun, done int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.begun, f.reads
}

func (f *fakeRepo) set(stamp string) {
	f.mu.Lock()
	f.stamp = stamp
	f.mu.Unlock()
}

// serve starts the board for one fake repo and returns it, its handler and
// its origin.
func serve(t *testing.T) (*Server, *fakeRepo, http.Handler, string) {
	t.Helper()
	f := &fakeRepo{}
	s, err := New([]Repo{f}, fstest.MapFS{"index.html": {Data: []byte("<!doctype html><title>board</title>")}})
	if err != nil {
		t.Fatal(err)
	}
	l, url, err := s.Listen()
	if err != nil {
		t.Fatal(err)
	}
	l.Close()
	if !strings.HasPrefix(url, "http://127.0.0.1:") || !strings.HasSuffix(url, "/#key="+s.key) {
		t.Fatalf("url %q", url)
	}
	run(t, s)
	return s, f, s.Handler(), "http://" + s.host
}

func TestBeadComments(t *testing.T) {
	for _, tc := range []struct {
		name, path string
		key        bool
		err        error
		status     int
		contains   string
	}{
		{"requires key", "/api/bead/comments", false, nil, http.StatusUnauthorized, "no key"},
		{"returns history", "/api/bead/comments", true, nil, http.StatusOK, "Comment on a-1"},
		{"reports failure", "/api/bead/comments", true, errors.New("comments unavailable"), http.StatusUnprocessableEntity, "comments unavailable"},
		{"details survive", "/api/bead", true, errors.New("comments unavailable"), http.StatusOK, "Why"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, handler, host := serve(t)
			f.commentsErr = tc.err
			req := httptest.NewRequest(http.MethodGet, host+tc.path+"?repo=app&id=a-1", nil)
			if tc.key {
				req.Header.Set(KeyHeader, s.key)
			}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.contains) {
				t.Errorf("response = %d %s, want %d containing %q", w.Code, w.Body, tc.status, tc.contains)
			}
		})
	}
}

// run keeps s's snapshot fresh until the test ends, and then waits for the
// refresher to stop.
func run(t *testing.T, s *Server) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("Run: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("Run did not return after its context was cancelled")
		}
	})
}

// A bead's panel is read with the board's last read of the bead, when the
// board holds one.
func TestBeadGetsTheBoardsRead(t *testing.T) {
	t.Run("all read", func(t *testing.T) { testBeadGetsTheBoardsRead(t, &fakeRepo{}) })
	t.Run("brief unreadable", func(t *testing.T) {
		testBeadGetsTheBoardsRead(t, &fakeRepo{briefErr: errors.New("brief is not valid YAML")})
	})
}

func testBeadGetsTheBoardsRead(t *testing.T, f *fakeRepo) {
	t.Helper()
	s, err := New([]Repo{f}, fstest.MapFS{})
	if err != nil {
		t.Fatal(err)
	}
	l, _, err := s.Listen()
	if err != nil {
		t.Fatal(err)
	}
	l.Close()
	h := s.Handler()
	// open returns the board's read the panel's read was given, and the
	// version of the board's read of the repo the reply names.
	open := func(id string) (*pipeline.BoardBead, uint64) {
		t.Helper()
		r := httptest.NewRequest("GET", "/api/bead?repo=app&id="+id, nil)
		r.Host = s.host
		r.Header.Set(KeyHeader, s.key)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var reply struct {
			Read uint64 `json:"read"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil {
			t.Fatalf("reply %q: %v", w.Body, err)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if len(f.seen) == 0 {
			t.Fatal("no panel read")
		}
		return f.seen[len(f.seen)-1], reply.Read
	}
	if b, read := open("a-1"); b != nil || read != 0 {
		t.Errorf("before any board read: seen %+v at read %d; want none at 0", b, read)
	}
	s.changed()
	s.refresh(t.Context())
	snap, _ := s.current()
	want := snap.repos[0].Read
	if want == 0 {
		t.Fatal("the board's read of the repo has no version")
	}
	if b, read := open("a-1"); b == nil || b.ID != "a-1" || b.Title != "A bead" || read != want {
		t.Errorf("after a board read: seen %+v at read %d; want a-1 as the board read it, at %d", b, read, want)
	}
	if b, _ := open("zz"); b != nil {
		t.Errorf("a bead not on the board: seen %+v; want none", b)
	}
}

func TestLiveDetailLinksUseTheLatestStartedRefresh(t *testing.T) {
	f := &fakeRepo{beads: []pipeline.BoardBead{}}
	s, err := New([]Repo{f}, fstest.MapFS{})
	if err != nil {
		t.Fatal(err)
	}
	s.changed()
	s.refresh(t.Context())

	var overlapping, queued uint64
	f.onDetail = func() {
		overlapping = s.changed()
		s.refresh(t.Context())
		queued = s.changed()
	}
	r := httptest.NewRequest("GET", "/api/bead?repo=app&id=a-1", nil)
	w := httptest.NewRecorder()
	s.bead(w, r)
	var reply beadRead
	if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusOK || reply.ID != "a-1" || reply.Read != overlapping || reply.Read >= queued {
		t.Fatalf("detail status %d, bead %q at read %d; want a-1 at overlapping refresh %d before queued %d",
			w.Code, reply.ID, reply.Read, overlapping, queued)
	}
}

// Every call is refused unless it comes for the board's own host with the
// key; a move must also come from the board's page, as JSON.
func TestRefusals(t *testing.T) {
	s, f, h, origin := serve(t)
	host := strings.TrimPrefix(origin, "http://")
	body := `{"repo":"app","id":"a-1","seen":"h1"}`
	for _, tt := range []struct {
		name, method, path, host, key, origin, ctype, body string
		want                                               int
	}{
		{"page", "GET", "/", host, "", "", "", "", 200},
		{"page for a rebound name", "GET", "/", "evil.example:80", "", "", "", "", 421},
		{"board", "GET", "/api/board", host, s.key, "", "", "", 200},
		{"board without the key", "GET", "/api/board", host, "", "", "", "", 401},
		{"board with a wrong key", "GET", "/api/board", host, strings.Repeat("0", 64), "", "", "", 401},
		{"board for another host", "GET", "/api/board", "localhost:" + strings.Split(host, ":")[1], s.key, "", "", "", 421},
		{"queue", "POST", "/api/queue", host, s.key, origin, "application/json", body, 200},
		{"queue without the key", "POST", "/api/queue", host, "", origin, "application/json", body, 401},
		{"queue from another site", "POST", "/api/queue", host, s.key, "http://evil.example", "application/json", body, 403},
		{"queue with no origin", "POST", "/api/queue", host, s.key, "", "application/json", body, 403},
		{"queue as a form", "POST", "/api/queue", host, s.key, origin, "text/plain", body, 415},
		{"queue by GET", "GET", "/api/queue", host, s.key, origin, "", "", 404},
		{"approve", "POST", "/api/approve", host, s.key, origin, "application/json", body, 200},
		{"approve without the key", "POST", "/api/approve", host, "", origin, "application/json", body, 401},
		{"approve from another site", "POST", "/api/approve", host, s.key, "http://evil.example", "application/json", body, 403},
		{"approve a stale view", "POST", "/api/approve", host, s.key, origin, "application/json", `{"repo":"app","id":"a-1","seen":"old"}`, 409},
		{"approve with no view", "POST", "/api/approve", host, s.key, origin, "application/json", `{"repo":"app","id":"a-1"}`, 400},
		{"queue a stale view", "POST", "/api/queue", host, s.key, origin, "application/json", `{"repo":"app","id":"a-1","seen":"old"}`, 409},
		{"queue with no view", "POST", "/api/queue", host, s.key, origin, "application/json", `{"repo":"app","id":"a-1"}`, 400},
		{"queue in no such repo", "POST", "/api/queue", host, s.key, origin, "application/json", `{"repo":"x","id":"a-1","seen":"h1"}`, 400},
		{"drop", "POST", "/api/drop", host, s.key, origin, "application/json", body, 200},
		{"drop without seen", "POST", "/api/drop", host, s.key, origin, "application/json", `{"repo":"app","id":"a-1"}`, 200},
		{"drop a stale view", "POST", "/api/drop", host, s.key, origin, "application/json", `{"repo":"app","id":"a-1","seen":"old"}`, 409},
		{"drop from another site", "POST", "/api/drop", host, s.key, "http://evil.example", "application/json", body, 403},
		{"drop many", "POST", "/api/drop-many", host, s.key, origin, "application/json", `{"beads":[{"repo":"app","id":"a-1","seen":"h1"}]}`, 200},
		{"drop many empty", "POST", "/api/drop-many", host, s.key, origin, "application/json", `{"beads":[]}`, 400},
		{"drop many without seen", "POST", "/api/drop-many", host, s.key, origin, "application/json", `{"beads":[{"repo":"app","id":"a-1"}]}`, 400},
		{"drop many unknown repo", "POST", "/api/drop-many", host, s.key, origin, "application/json", `{"beads":[{"repo":"x","id":"a-1","seen":"h1"}]}`, 400},
		{"drop many without key", "POST", "/api/drop-many", host, "", origin, "application/json", `{"beads":[{"repo":"app","id":"a-1","seen":"h1"}]}`, 401},
		{"drop many from another site", "POST", "/api/drop-many", host, s.key, "http://evil.example", "application/json", `{"beads":[{"repo":"app","id":"a-1","seen":"h1"}]}`, 403},
		{"bead", "GET", "/api/bead?repo=app&id=a-1", host, s.key, "", "", "", 200},
		{"bead without the key", "GET", "/api/bead?repo=app&id=a-1", host, "", "", "", "", 401},
		{"no such bead", "GET", "/api/bead?repo=app&id=zz", host, s.key, "", "", "", 422},
		{"answer", "POST", "/api/answer", host, s.key, origin, "application/json", `{"repo":"app","id":"a-1","question":"2","choice":"B"}`, 200},
		{"answer from another site", "POST", "/api/answer", host, s.key, "http://evil.example", "application/json", `{"repo":"app","id":"a-1","choice":"B"}`, 403},
		{"replan", "POST", "/api/replan", host, s.key, origin, "application/json", `{"repo":"app","id":"a-1","seen":"h1","answers":[{"choice":"B"},{"text":"no"}],"note":"small"}`, 200},
		{"replan a stale view", "POST", "/api/replan", host, s.key, origin, "application/json", `{"repo":"app","id":"a-1","seen":"old"}`, 409},
		{"replan with no view", "POST", "/api/replan", host, s.key, origin, "application/json", `{"repo":"app","id":"a-1"}`, 400},
		{"replan from another site", "POST", "/api/replan", host, s.key, "http://evil.example", "application/json", `{"repo":"app","id":"a-1","seen":"h1"}`, 403},
		{"take back", "POST", "/api/takeback", host, s.key, origin, "application/json", body, 200},
		{"take back from another site", "POST", "/api/takeback", host, s.key, "http://evil.example", "application/json", body, 403},
		{"later", "POST", "/api/later", host, s.key, origin, "application/json", body, 200},
		{"later a stale view", "POST", "/api/later", host, s.key, origin, "application/json", `{"repo":"app","id":"a-1","seen":"old"}`, 409},
		{"later with no view", "POST", "/api/later", host, s.key, origin, "application/json", `{"repo":"app","id":"a-1"}`, 400},
		{"later from another site", "POST", "/api/later", host, s.key, "http://evil.example", "application/json", body, 403},
		{"answer without the key", "POST", "/api/answer", host, "", origin, "application/json", `{"repo":"app","id":"a-1","choice":"B"}`, 401},
		{"goal done", "POST", "/api/goal", host, s.key, origin, "application/json", `{"repo":"app","id":"export","done":true}`, 200},
		{"goal not yet", "POST", "/api/goal", host, s.key, origin, "application/json", `{"repo":"app","id":"export"}`, 200},
		{"goal from another site", "POST", "/api/goal", host, s.key, "http://evil.example", "application/json", `{"repo":"app","id":"export","done":true}`, 403},
		{"goal without the key", "POST", "/api/goal", host, "", origin, "application/json", `{"repo":"app","id":"export","done":true}`, 401},
		{"goal with no id", "POST", "/api/goal", host, s.key, origin, "application/json", `{"repo":"app","done":true}`, 400},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequest(tt.method, tt.path, strings.NewReader(tt.body))
			r.Host = tt.host
			if tt.key != "" {
				r.Header.Set(KeyHeader, tt.key)
			}
			if tt.origin != "" {
				r.Header.Set("Origin", tt.origin)
			}
			if tt.ctype != "" {
				r.Header.Set("Content-Type", tt.ctype)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tt.want {
				t.Errorf("%s %s: %d %q, want %d", tt.method, tt.path, w.Code, w.Body.String(), tt.want)
			}
			if w.Header().Get("Access-Control-Allow-Origin") != "" {
				t.Error("CORS header set")
			}
		})
	}
	want := []string{"queue a-1 h1", "approve a-1 h1", "approve a-1 old", "queue a-1 old", "drop a-1 h1", "drop a-1", "drop a-1 old", "drop a-1 h1", "answer a-1 2 B ", "replan a-1 h1 [{B } { no}] small", "replan a-1 old [] ", "take back a-1", "later a-1 h1", "later a-1 old", "goal export done=true", "goal export done=false"}
	if strings.Join(f.moves, "|") != strings.Join(want, "|") {
		t.Errorf("moves %q, want %q: a refused call reached the repo", f.moves, want)
	}
}

func TestDropMany(t *testing.T) {
	for _, tt := range []struct {
		name        string
		repos       []*fakeRepo
		beads       []dropTarget
		wantCode    int
		wantStale   bool
		wantMsg     string
		wantErr     string
		wantDropped []string
		wantSkipped []string
		wantFailed  []string
		wantMoves   map[string][]string
	}{
		{
			name:        "drops one bead",
			repos:       []*fakeRepo{{name: "app"}},
			beads:       []dropTarget{{Repo: "app", ID: "a-1", Seen: "h1"}},
			wantCode:    http.StatusOK,
			wantMsg:     "Drop requested for 1 bead.",
			wantDropped: []string{"a-1"},
			wantMoves:   map[string][]string{"app": {"drop a-1 h1"}},
		},
		{
			name:  "drops several and deduplicates repeats",
			repos: []*fakeRepo{{name: "app"}},
			beads: []dropTarget{
				{Repo: "app", ID: "a-1", Seen: "h1"},
				{Repo: "app", ID: "a-2", Seen: "h1"},
				{Repo: "app", ID: "a-1", Seen: "h1"},
			},
			wantCode:    http.StatusOK,
			wantMsg:     "Drop requested for 2 beads.",
			wantDropped: []string{"a-1", "a-2"},
			wantMoves:   map[string][]string{"app": {"drop a-1 h1", "drop a-2 h1"}},
		},
		{
			name:  "changed bead is skipped and reported while others drop",
			repos: []*fakeRepo{{name: "app"}},
			beads: []dropTarget{
				{Repo: "app", ID: "a-1", Seen: "h1"},
				{Repo: "app", ID: "a-2", Seen: "old"},
				{Repo: "app", ID: "a-3", Seen: "h1"},
			},
			wantCode:    http.StatusOK,
			wantStale:   true,
			wantMsg:     "Drop requested for 2 beads. Skipped 1 that changed since the board loaded: a-2.",
			wantDropped: []string{"a-1", "a-3"},
			wantSkipped: []string{"a-2"},
			wantMoves:   map[string][]string{"app": {"drop a-1 h1", "drop a-2 old", "drop a-3 h1"}},
		},
		{
			name:  "all changed returns conflict",
			repos: []*fakeRepo{{name: "app"}},
			beads: []dropTarget{
				{Repo: "app", ID: "a-1", Seen: "old"},
				{Repo: "app", ID: "a-2", Seen: "old"},
			},
			wantCode:    http.StatusConflict,
			wantStale:   true,
			wantErr:     "Dropped none. Skipped 2 that changed since the board loaded: a-1, a-2.",
			wantSkipped: []string{"a-1", "a-2"},
			wantMoves:   map[string][]string{"app": {"drop a-1 old", "drop a-2 old"}},
		},
		{
			name:  "mixed drop, skipped and failure",
			repos: []*fakeRepo{{name: "app", dropErrs: map[string]error{"a-3": errors.New("bd locked")}}},
			beads: []dropTarget{
				{Repo: "app", ID: "a-1", Seen: "h1"},
				{Repo: "app", ID: "a-2", Seen: "old"},
				{Repo: "app", ID: "a-3", Seen: "h1"},
			},
			wantCode:    http.StatusOK,
			wantStale:   true,
			wantMsg:     "Drop requested for 1 bead. Skipped 1 that changed since the board loaded: a-2. Could not drop 1: a-3 (bd locked).",
			wantDropped: []string{"a-1"},
			wantSkipped: []string{"a-2"},
			wantFailed:  []string{"a-3 (bd locked)"},
			wantMoves:   map[string][]string{"app": {"drop a-1 h1", "drop a-2 old", "drop a-3 h1"}},
		},
		{
			name:       "only failure returns unprocessable entity",
			repos:      []*fakeRepo{{name: "app", dropErrs: map[string]error{"a-1": errors.New("bd locked")}}},
			beads:      []dropTarget{{Repo: "app", ID: "a-1", Seen: "h1"}},
			wantCode:   http.StatusUnprocessableEntity,
			wantErr:    "Dropped none. Could not drop 1: a-1 (bd locked).",
			wantFailed: []string{"a-1 (bd locked)"},
			wantMoves:  map[string][]string{"app": {"drop a-1 h1"}},
		},
		{
			name:  "multi-repo prefixes skipped and dropped labels with repo",
			repos: []*fakeRepo{{name: "alpha"}, {name: "beta"}},
			beads: []dropTarget{
				{Repo: "alpha", ID: "a-1", Seen: "h1"},
				{Repo: "beta", ID: "b-1", Seen: "old"},
			},
			wantCode:    http.StatusOK,
			wantStale:   true,
			wantMsg:     "Drop requested for 1 bead. Skipped 1 that changed since the board loaded: beta/b-1.",
			wantDropped: []string{"alpha/a-1"},
			wantSkipped: []string{"beta/b-1"},
			wantMoves:   map[string][]string{"alpha": {"drop a-1 h1"}, "beta": {"drop b-1 old"}},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rs := make([]Repo, len(tt.repos))
			for i, r := range tt.repos {
				rs[i] = r
			}
			s, err := New(rs, fstest.MapFS{"index.html": {Data: []byte("<!doctype html>")}})
			if err != nil {
				t.Fatal(err)
			}
			l, _, err := s.Listen()
			if err != nil {
				t.Fatal(err)
			}
			l.Close()
			body, err := json.Marshal(dropBatch{Beads: tt.beads})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest("POST", "/api/drop-many", strings.NewReader(string(body)))
			req.Host = s.host
			req.Header.Set(KeyHeader, s.key)
			req.Header.Set("Origin", "http://"+s.host)
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			s.Handler().ServeHTTP(w, req)
			if w.Code != tt.wantCode {
				t.Fatalf("status %d %q, want %d", w.Code, w.Body.String(), tt.wantCode)
			}
			var got result
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if got.Message != tt.wantMsg || got.Error != tt.wantErr || got.Stale != tt.wantStale ||
				!slices.Equal(got.Dropped, tt.wantDropped) || !slices.Equal(got.Skipped, tt.wantSkipped) || !slices.Equal(got.Failed, tt.wantFailed) {
				t.Errorf("got %+v, want msg=%q err=%q stale=%v dropped=%v skipped=%v failed=%v",
					got, tt.wantMsg, tt.wantErr, tt.wantStale, tt.wantDropped, tt.wantSkipped, tt.wantFailed)
			}
			for _, r := range tt.repos {
				if want := tt.wantMoves[r.Name()]; !slices.Equal(r.moves, want) {
					t.Errorf("repo %s moves = %v, want %v", r.Name(), r.moves, want)
				}
			}
		})
	}
}

// Server.board reads repos concurrently, preserves their configured order, and
// attaches a repo's error only to that repo.
func TestBoardReadsReposConcurrently(t *testing.T) {
	var inFlight, maxInFlight atomic.Int32
	track := func(delay time.Duration) func() {
		return func() {
			n := inFlight.Add(1)
			for {
				cur := maxInFlight.Load()
				if n <= cur || maxInFlight.CompareAndSwap(cur, n) {
					break
				}
			}
			time.Sleep(delay)
			inFlight.Add(-1)
		}
	}
	const slow = 150 * time.Millisecond
	repos := []Repo{
		&fakeRepo{name: "alpha", beads: []pipeline.BoardBead{{ID: "a-1", Title: "Alpha"}}, onBeads: track(slow)},
		&fakeRepo{name: "beta", beadsErr: errors.New("bd locked"), onBeads: track(slow)},
		&fakeRepo{name: "gamma", beads: []pipeline.BoardBead{{ID: "g-1", Title: "Gamma"}}, onBeads: track(50 * time.Millisecond)},
	}
	s, err := New(repos, fstest.MapFS{"index.html": {Data: []byte("<!doctype html>")}})
	if err != nil {
		t.Fatal(err)
	}
	l, _, err := s.Listen()
	if err != nil {
		t.Fatal(err)
	}
	l.Close()
	run(t, s)

	start := time.Now()
	v := awaitSettled(t, s, 1)
	elapsed := time.Since(start)
	if maxInFlight.Load() < 2 {
		t.Errorf("max concurrent repo reads = %d, want >= 2", maxInFlight.Load())
	}
	if elapsed >= 2*slow {
		t.Errorf("board read took %v, want < %v (about one repo's time, not sequential %v)", elapsed, 2*slow, 2*slow+50*time.Millisecond)
	}

	if len(v.Repos) != 3 {
		t.Fatalf("got %d repos, want 3: %+v", len(v.Repos), v.Repos)
	}
	if v.Repos[0].Name != "alpha" || v.Repos[0].Error != "" || len(v.Repos[0].Beads) != 1 || v.Repos[0].Beads[0].ID != "a-1" {
		t.Errorf("repo[0] = %+v, want alpha with a-1 and no error", v.Repos[0])
	}
	if v.Repos[1].Name != "beta" || v.Repos[1].Error != "bd locked" || v.Repos[1].Beads == nil || len(v.Repos[1].Beads) != 0 {
		t.Errorf("repo[1] = %+v, want beta with error and empty beads slice", v.Repos[1])
	}
	if v.Repos[2].Name != "gamma" || v.Repos[2].Error != "" || len(v.Repos[2].Beads) != 1 || v.Repos[2].Beads[0].ID != "g-1" {
		t.Errorf("repo[2] = %+v, want gamma with g-1 and no error", v.Repos[2])
	}
}

// getBoard reads /api/board from s as the page does, and returns its raw JSON.
func getBoard(t *testing.T, s *Server) []byte {
	t.Helper()
	req := httptest.NewRequest("GET", "/api/board", nil)
	req.Host = s.host
	req.Header.Set(KeyHeader, s.key)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d %q, want 200", w.Code, w.Body.String())
	}
	return w.Body.Bytes()
}

// newServer is the board for repos, listening.
func newServer(t *testing.T, repos ...Repo) *Server {
	t.Helper()
	s, err := New(repos, fstest.MapFS{"index.html": {Data: []byte("<!doctype html>")}})
	if err != nil {
		t.Fatal(err)
	}
	l, _, err := s.Listen()
	if err != nil {
		t.Fatal(err)
	}
	l.Close()
	run(t, s)
	return s
}

// Each repo carries its brief's goals, the focus first, and the ones idle
// enough to ask about, read once per board read; a repo with no brief
// carries empty lists.
func TestBoardGoals(t *testing.T) {
	briefed := &fakeRepo{name: "briefed", brief: contract.Brief{Purpose: "p", Goals: []contract.Goal{
		{ID: "faster-builds", Goal: "Builds take under a minute.", Done: "CI says so."},
		{ID: "fewer-flakes", Goal: "No flaky tests.", Done: "A week green."}}},
		idle: []contract.Goal{{ID: "fewer-flakes"}}}
	bare := &fakeRepo{name: "bare"}
	s := newServer(t, briefed, bare)
	var v struct {
		Repos []struct {
			Name  string            `json:"name"`
			Goals []json.RawMessage `json:"goals"`
			Idle  []string          `json:"idle"`
		} `json:"repos"`
	}
	awaitSettled(t, s, 1)
	if err := json.Unmarshal(getBoard(t, s), &v); err != nil {
		t.Fatal(err)
	}
	var goals []string
	for _, g := range v.Repos[0].Goals {
		goals = append(goals, string(g))
	}
	want := []string{`{"id":"faster-builds","goal":"Builds take under a minute."}`, `{"id":"fewer-flakes","goal":"No flaky tests."}`}
	if v.Repos[0].Name != "briefed" || !slices.Equal(goals, want) {
		t.Errorf("briefed goals = %q, want %q", goals, want)
	}
	if v.Repos[1].Name != "bare" || v.Repos[1].Goals == nil || len(v.Repos[1].Goals) != 0 {
		t.Errorf("bare goals = %v, want an empty list", v.Repos[1].Goals)
	}
	if !slices.Equal(v.Repos[0].Idle, []string{"fewer-flakes"}) || v.Repos[1].Idle == nil || len(v.Repos[1].Idle) != 0 {
		t.Errorf("idle goals = %q, %q; want [fewer-flakes] and an empty list", v.Repos[0].Idle, v.Repos[1].Idle)
	}
	briefed.mu.Lock()
	bare.mu.Lock()
	defer briefed.mu.Unlock()
	defer bare.mu.Unlock()
	if briefed.briefs != 1 || bare.briefs != 1 {
		t.Errorf("brief reads = %d, %d; want 1 each", briefed.briefs, bare.briefs)
	}
}

// A bead waiting on the lead carries what the page needs to act on it, its
// seen stamp and its question; a Queued bead carries neither, but its place.
func TestBoardNeedsYouFields(t *testing.T) {
	q := contract.Question{ID: "2", Proposal: "I'll retry.", Ask: "Retry?", Pick: "A", Why: "It is safe.",
		Options: []contract.Option{{Choice: "Retry", Consequence: "it runs again"}, {Choice: "Drop it", Consequence: "it closes"}}}
	raw, err := json.Marshal(pipeline.State{V: pipeline.StateVersion, Question: &q})
	if err != nil {
		t.Fatal(err)
	}
	all := []beadtype.Bead{
		{ID: "w-1", Title: "Waits", Status: "blocked", Labels: []string{beadtype.StageCI, beadtype.NeedsHuman},
			Metadata: map[string]json.RawMessage{beadtype.MetaKey: raw}},
		{ID: "q-1", Title: "Queued", Status: "open", Labels: []string{beadtype.StageImplement}},
	}
	var bs []pipeline.BoardBead
	for i := range all {
		bs = append(bs, pipeline.Board(&all[i], pipeline.Column(&all[i], pipeline.State{}, false, time.Time{}), time.Time{}))
	}
	s := newServer(t, &fakeRepo{beads: pipeline.BoardPlaces(bs, all)})
	var v struct {
		Repos []struct {
			Beads []map[string]json.RawMessage `json:"beads"`
		} `json:"repos"`
	}
	if err := json.Unmarshal(getBoard(t, s), &v); err != nil {
		t.Fatal(err)
	}
	waiting, queued := v.Repos[0].Beads[0], v.Repos[0].Beads[1]
	if got, want := string(waiting["column"]), `"needs-you"`; got != want {
		t.Fatalf("waiting column = %s, want %s", got, want)
	}
	if got, want := string(waiting["seen"]), `"`+pipeline.Hash(&all[0])+`"`; got != want {
		t.Errorf("waiting seen = %s, want %s", got, want)
	}
	wantQ := `{"id":"2","ask":"Retry?","proposal":"I'll retry.","why":"It is safe.","pick":"A","options":[` +
		`{"letter":"A","choice":"Retry","consequence":"it runs again"},{"letter":"B","choice":"Drop it","consequence":"it closes"}]}`
	if got := string(waiting["question"]); got != wantQ {
		t.Errorf("waiting question = %s, want %s", got, wantQ)
	}
	for _, k := range []string{"seen", "question", "stage"} {
		if _, ok := queued[k]; ok {
			t.Errorf("queued bead carries %s: %s", k, queued[k])
		}
	}
	if got := string(queued["place"]); got != "1" {
		t.Errorf("queued place = %s, want 1", got)
	}
}

// boardNow reads /api/board, failing the test if no answer comes at once.
func boardNow(t *testing.T, s *Server) View {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	req := httptest.NewRequest("GET", "/api/board", nil).WithContext(ctx)
	req.Host = s.host
	req.Header.Set(KeyHeader, s.key)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d %q, want 200", w.Code, w.Body.String())
	}
	var v View
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

// awaitVersion waits for a snapshot of version n or later and returns the
// board then.
func awaitVersion(t *testing.T, s *Server, n uint64) View {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		snap, next := s.current()
		if snap != nil && snap.version >= n {
			return boardNow(t, s)
		}
		select {
		case <-next:
		case <-timeout:
			t.Fatalf("no snapshot of version %d", n)
		}
	}
}

// awaitSettled waits for a snapshot of version n or later that holds the
// goals its refresh read, and returns the board then.
func awaitSettled(t *testing.T, s *Server, n uint64) View {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		snap, next := s.current()
		if snap != nil && snap.version >= n && snap.settled {
			return boardNow(t, s)
		}
		select {
		case <-next:
		case <-timeout:
			t.Fatalf("no settled snapshot of version %d", n)
		}
	}
}

// await waits for c, failing the test with what if nothing comes.
func await[T any](t *testing.T, c <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-c:
		return v
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
		panic("unreachable")
	}
}

// blockedSecondRead is a repo whose first read answers at once and whose
// second waits for release; every read's bead is titled by its number.
// entered receives when the second read begins.
func blockedSecondRead() (f *fakeRepo, entered chan struct{}, release chan struct{}) {
	entered, release = make(chan struct{}, 1), make(chan struct{})
	f = &fakeRepo{beadsFn: func(ctx context.Context, n int) ([]pipeline.BoardBead, error) {
		if n == 2 {
			entered <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return []pipeline.BoardBead{{ID: "a-1", Title: fmt.Sprintf("read %d", n), Seen: "h1"}}, nil
	}}
	return f, entered, release
}

// post makes a move as the page does.
func post(t *testing.T, s *Server, path, body string) (int, result) {
	t.Helper()
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	r.Host = s.host
	r.Header.Set(KeyHeader, s.key)
	r.Header.Set("Origin", "http://"+s.host)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	var res result
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatalf("%s: %v: %q", path, err, w.Body.String())
	}
	return w.Code, res
}

// While a refresh is blocked in a repo, the board still answers, from the
// last snapshot and without another read.
func TestBoardAnswersFromTheSnapshotWhileARefreshIsBlocked(t *testing.T) {
	f, entered, release := blockedSecondRead()
	s := newServer(t, f)
	defer close(release)
	if v := awaitVersion(t, s, 1); v.Version != 1 || v.Repos[0].Beads[0].Title != "read 1" {
		t.Fatalf("first board %+v", v)
	}
	s.changed()
	await(t, entered, "the second read")
	for range 3 {
		if v := boardNow(t, s); v.Version != 1 || v.Repos[0].Beads[0].Title != "read 1" {
			t.Errorf("board during a blocked refresh %+v, want the first snapshot", v)
		}
	}
	if begun, done := f.read(); begun != 2 || done != 1 {
		t.Errorf("%d reads begun, %d done; want 2 and 1: /api/board read the repo", begun, done)
	}
}

// Before the first snapshot the board waits, and no longer than its request.
func TestBoardWaitsForTheFirstSnapshotOnly(t *testing.T) {
	s, err := New([]Repo{&fakeRepo{}}, fstest.MapFS{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	l, _, err := s.Listen()
	if err != nil {
		t.Fatal(err)
	}
	l.Close()
	req := httptest.NewRequest("GET", "/api/board", nil).WithContext(ctx)
	req.Host = s.host
	req.Header.Set(KeyHeader, s.key)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("status %d %q with no snapshot, want 503", w.Code, w.Body.String())
	}
}

// A move answers while a refresh is blocked, every move's answer carries
// the version its trigger asked for, and the snapshot of that version was
// read after the move.
func TestMoveAnswersWithTheVersionThatShowsIt(t *testing.T) {
	f, entered, release := blockedSecondRead()
	s := newServer(t, f)
	awaitVersion(t, s, 1)
	s.changed()
	await(t, entered, "the second read")

	want := uint64(2)
	for _, tt := range []struct {
		path, body string
		code       int
	}{
		{"/api/queue", `{"repo":"app","id":"a-1","seen":"h1"}`, 200},
		{"/api/queue", `{"repo":"app","id":"a-1","seen":"old"}`, 409},
		{"/api/approve", `{"repo":"app","id":"a-1","seen":"h1"}`, 200},
		{"/api/drop", `{"repo":"app","id":"a-1","seen":"old"}`, 409},
		{"/api/drop-many", `{"beads":[{"repo":"app","id":"a-1","seen":"h1"}]}`, 200},
		{"/api/drop-many", `{"beads":[{"repo":"app","id":"a-1","seen":"old"}]}`, 409},
		{"/api/answer", `{"repo":"app","id":"a-1","question":"1","choice":"A"}`, 200},
		{"/api/replan", `{"repo":"app","id":"a-1","seen":"h1"}`, 200},
		{"/api/takeback", `{"repo":"app","id":"a-1"}`, 200},
		{"/api/later", `{"repo":"app","id":"a-1","seen":"h1"}`, 200},
		{"/api/goal", `{"repo":"app","id":"export","done":true}`, 200},
	} {
		t.Run(tt.path+" "+strconv.Itoa(tt.code), func(t *testing.T) {
			want++
			code, res := post(t, s, tt.path, tt.body)
			if code != tt.code || res.Version != want {
				t.Errorf("%d version %d, want %d version %d", code, res.Version, tt.code, want)
			}
		})
	}
	if begun, done := f.read(); begun != 2 || done != 1 {
		t.Fatalf("%d reads begun, %d done; want 2 and 1: a move waited for the refresh", begun, done)
	}
	if v := boardNow(t, s); v.Version != 1 {
		t.Errorf("board version %d during the blocked refresh, want 1", v.Version)
	}
	close(release)
	v := awaitVersion(t, s, want)
	if v.Version != want || v.Repos[0].Beads[0].Title != "read 3" {
		t.Errorf("board %+v, want version %d from the read that began after the moves", v, want)
	}
}

// blockedGoals makes every read of f's goals wait for a token on the
// returned release; entered receives the number of each as it begins.
func blockedGoals(f *fakeRepo) (entered chan int, release chan struct{}) {
	entered, release = make(chan int, 8), make(chan struct{}, 8)
	f.goalsFn = func(ctx context.Context, n int) {
		entered <- n
		select {
		case <-release:
		case <-ctx.Done():
		}
	}
	return entered, release
}

// events opens s's event stream and returns the id of each event.
func events(t *testing.T, s *Server) <-chan uint64 {
	t.Helper()
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	req, _ := http.NewRequest("GET", srv.URL+"/api/events", nil)
	req.Host = s.host
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	resp, err := http.DefaultClient.Do(req.WithContext(ctx))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return eventIDs(ctx, t, resp.Body)
}

// The board shows a repo's beads and merge line as soon as they are read,
// with the goals of its last good read until this read's goals arrive, and
// says so on the event stream both times.
func TestBoardShowsBeadsBeforeGoals(t *testing.T) {
	goal := func(id string) contract.Goal { return contract.Goal{ID: id, Goal: "Goal " + id + ".", Done: "d"} }
	f := &fakeRepo{
		beadsFn: func(_ context.Context, n int) ([]pipeline.BoardBead, error) {
			return []pipeline.BoardBead{{ID: "a-1", Title: fmt.Sprintf("read %d", n)}}, nil
		},
		line:  &pipeline.LineSnapshot{},
		brief: contract.Brief{Goals: []contract.Goal{goal("one"), goal("two")}},
		idle:  []contract.Goal{goal("two")},
	}
	entered, release := blockedGoals(f)
	s := newServer(t, f)
	ids := events(t, s)
	check := func(t *testing.T, v View, version uint64, title string, goals, idle []string, errText string) {
		t.Helper()
		r := v.Repos[0]
		var got []string
		for _, g := range r.Goals {
			got = append(got, g.ID)
		}
		if v.Version != version || len(r.Beads) != 1 || r.Beads[0].Title != title || r.Read != version || r.Line == nil {
			t.Errorf("board %+v, want version %d with the merge line and the beads of %q", v, version, title)
		}
		if r.Goals == nil || r.Idle == nil || !slices.Equal(got, goals) || !slices.Equal(r.Idle, idle) || r.Error != errText {
			t.Errorf("goals %q, idle %q, error %q; want %q, %q and %q", got, r.Idle, r.Error, goals, idle, errText)
		}
	}
	pending := func(t *testing.T, n int, version uint64) {
		t.Helper()
		if got := await(t, entered, "the read of the goals"); got != n {
			t.Fatalf("goals read %d began, want %d", got, n)
		}
		if id := await(t, ids, "the event of the beads"); id != version {
			t.Fatalf("event of version %d while the goals are read, want %d", id, version)
		}
		if v := boardNow(t, s); v.Settled {
			t.Fatalf("board %+v while the goals are read, want one that waits for them", v)
		}
	}
	settled := func(t *testing.T, version uint64) View {
		t.Helper()
		release <- struct{}{}
		v := awaitSettled(t, s, version)
		if !v.Settled {
			t.Errorf("board %+v once the goals are read, want it settled", v)
		}
		if id := await(t, ids, "the event of the goals"); id != version {
			t.Errorf("event of version %d once the goals are read, want %d again", id, version)
		}
		return v
	}

	t.Run("first read", func(t *testing.T) {
		pending(t, 1, 1)
		check(t, boardNow(t, s), 1, "read 1", nil, nil, "")
		check(t, settled(t, 1), 1, "read 1", []string{"one", "two"}, []string{"two"}, "")
	})
	t.Run("goals pending", func(t *testing.T) {
		f.setGoals(contract.Brief{Goals: []contract.Goal{goal("three")}}, nil, nil)
		s.changed()
		pending(t, 2, 2)
		check(t, boardNow(t, s), 2, "read 2", []string{"one", "two"}, []string{"two"}, "")
		check(t, settled(t, 2), 2, "read 2", []string{"three"}, []string{}, "")
	})
	t.Run("goals failed", func(t *testing.T) {
		f.setGoals(contract.Brief{}, errors.New("no brief today"), nil)
		s.changed()
		pending(t, 3, 3)
		check(t, boardNow(t, s), 3, "read 3", []string{"three"}, []string{}, "")
		check(t, settled(t, 3), 3, "read 3", []string{"three"}, []string{}, "no brief today")
	})
	t.Run("pending after a failure", func(t *testing.T) {
		f.setGoals(contract.Brief{Goals: []contract.Goal{goal("four")}}, nil, []contract.Goal{goal("four")})
		s.changed()
		pending(t, 4, 4)
		check(t, boardNow(t, s), 4, "read 4", []string{"three"}, []string{}, "no brief today")
		check(t, settled(t, 4), 4, "read 4", []string{"four"}, []string{"four"}, "")
	})
}

// A move made while a refresh still reads the goals answers with a later
// version, and every board of that version, the one stored before its goals
// too, shows the move.
func TestMoveDuringAGoalsReadShowsFromItsVersion(t *testing.T) {
	f := &fakeRepo{beads: []pipeline.BoardBead{{ID: "a-1", Title: "A bead", Column: pipeline.ColLater, Seen: "h1"}}}
	entered, release := blockedGoals(f)
	s := newServer(t, f)
	await(t, entered, "the first read of the goals")
	if v := awaitVersion(t, s, 1); v.Version != 1 || v.Settled || v.Repos[0].Beads[0].Column != pipeline.ColLater {
		t.Fatalf("board %+v, want version 1 with the bead in Later, its goals not read yet", v)
	}
	code, res := post(t, s, "/api/queue", `{"repo":"app","id":"a-1","seen":"h1"}`)
	if code != 200 || res.Version != 2 {
		t.Fatalf("queue answered %d with version %d, want 200 and 2", code, res.Version)
	}
	if v := boardNow(t, s); v.Version != 1 || v.Repos[0].Beads[0].Column != pipeline.ColLater {
		t.Errorf("board %+v while the first goals are read, want version 1 still, without the move", v)
	}
	release <- struct{}{}
	await(t, entered, "the second read of the goals")
	if v := awaitVersion(t, s, res.Version); v.Version != 2 || v.Settled || v.Repos[0].Beads[0].Column != pipeline.ColQueued {
		t.Errorf("board %+v while the second goals are read, want version 2 with the bead queued, its goals not read yet", v)
	}
	release <- struct{}{}
	if v := awaitSettled(t, s, res.Version); v.Version != 2 || !v.Settled || v.Repos[0].Beads[0].Column != pipeline.ColQueued {
		t.Errorf("settled board %+v, want version 2 with the bead queued", v)
	}
}

// Ten triggers during one read cause one more read, not ten.
func TestTriggersCoalesce(t *testing.T) {
	f, entered, release := blockedSecondRead()
	s := newServer(t, f)
	awaitVersion(t, s, 1)
	s.changed()
	await(t, entered, "the second read")
	var last uint64
	for range 10 {
		last = s.changed()
	}
	close(release)
	if v := awaitVersion(t, s, last); v.Version != last || v.Repos[0].Beads[0].Title != "read 3" {
		t.Errorf("board %+v, want version %d from the third read", v, last)
	}
	time.Sleep(50 * time.Millisecond) // a read too many would have begun by now
	if begun, done := f.read(); begun != 3 || done != 3 {
		t.Errorf("%d reads begun, %d done; want 3 each", begun, done)
	}
}

// A repo whose read passes the deadline or fails keeps its last good beads,
// with the error, and the refresher goes on.
func TestFailedReadKeepsTheLastGoodBeads(t *testing.T) {
	f := &fakeRepo{beadsFn: func(ctx context.Context, n int) ([]pipeline.BoardBead, error) {
		switch n {
		case 2:
			<-ctx.Done()
			return nil, ctx.Err()
		case 3:
			return nil, errors.New("bd locked")
		}
		return []pipeline.BoardBead{{ID: "a-1", Title: fmt.Sprintf("read %d", n)}}, nil
	}}
	never := &fakeRepo{name: "never", beadsErr: errors.New("no database")}
	s, err := New([]Repo{f, never, &fakeRepo{name: "healthy"}}, fstest.MapFS{})
	if err != nil {
		t.Fatal(err)
	}
	s.deadline = 30 * time.Millisecond
	l, _, err := s.Listen()
	if err != nil {
		t.Fatal(err)
	}
	l.Close()
	run(t, s)
	awaitSettled(t, s, 1)
	for _, tt := range []struct {
		name, title, err string
		read             uint64
	}{
		{"past the deadline", "read 1", context.DeadlineExceeded.Error(), 1},
		{"failed", "read 1", "bd locked", 1},
		{"read again", "read 4", "", 4},
	} {
		t.Run(tt.name, func(t *testing.T) {
			v := awaitSettled(t, s, s.changed())
			if r := v.Repos[0]; len(r.Beads) != 1 || r.Beads[0].Title != tt.title || r.Error != tt.err || r.Read != tt.read {
				t.Errorf("repo %+v, want the beads of %q, error %q and read version %d", r, tt.title, tt.err, tt.read)
			}
			if r := v.Repos[1]; r.Beads == nil || len(r.Beads) != 0 || r.Error != "no database" || r.Read != 0 {
				t.Errorf("repo never read %+v, want no beads, its error and read version 0", r)
			}
			if r := v.Repos[2]; r.Read != v.Version || r.Error != "" {
				t.Errorf("repo %+v, want read version %d and no error", r, v.Version)
			}
		})
	}
}

// eventIDs sends the id of each event read from an event stream, until the
// stream or ctx ends.
func eventIDs(ctx context.Context, t *testing.T, stream io.Reader) <-chan uint64 {
	t.Helper()
	ids := make(chan uint64)
	go func() {
		defer close(ids)
		var id uint64
		sc := bufio.NewScanner(stream)
		for sc.Scan() {
			line := sc.Text()
			if v, ok := strings.CutPrefix(line, "id: "); ok {
				id, _ = strconv.ParseUint(v, 10, 64)
			}
			if strings.HasPrefix(line, "data:") {
				if line != "data: changed" {
					t.Errorf("event %q carries more than a change", line)
				}
				select {
				case ids <- id:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	return ids
}

// The event stream says changed, with the version, once a snapshot is
// stored and not before: the board read on the event has that version.
func TestEvents(t *testing.T) {
	was := Every
	Every = 10 * time.Millisecond
	t.Cleanup(func() { Every = was })
	f, entered, release := blockedSecondRead()
	s := newServer(t, f)
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	req, _ := http.NewRequest("GET", srv.URL+"/api/events", nil)
	req.Host = s.host
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	resp, err := http.DefaultClient.Do(req.WithContext(ctx))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content type %q", ct)
	}
	ids := eventIDs(ctx, t, resp.Body)
	if id := await(t, ids, "the first snapshot's event"); id != 1 || boardNow(t, s).Version != 1 {
		t.Fatalf("first event has version %d, the board %d; want 1", id, boardNow(t, s).Version)
	}
	// The goals read changed nothing, so its snapshot is not announced.
	awaitSettled(t, s, 1)
	f.set("1")
	await(t, entered, "the read after the event log changed")
	select {
	case id := <-ids:
		t.Fatalf("event with version %d while its read is still running", id)
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	if id := await(t, ids, "the second snapshot's event"); id != 2 || boardNow(t, s).Version != 2 {
		t.Errorf("second event has version %d, the board %d; want 2", id, boardNow(t, s).Version)
	}
}

// Run returns when its context is cancelled, even with a read in flight,
// and leaves no read running; a second Run beside it is refused.
func TestRunStopsWithItsContext(t *testing.T) {
	var running atomic.Int32
	entered := make(chan struct{}, 1)
	f := &fakeRepo{beadsFn: func(ctx context.Context, _ int) ([]pipeline.BoardBead, error) {
		running.Add(1)
		defer running.Add(-1)
		entered <- struct{}{}
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	s, err := New([]Repo{f}, fstest.MapFS{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	await(t, entered, "the first read")
	if err := s.Run(ctx); err == nil {
		t.Error("a second Run beside the first was not refused")
	}
	cancel()
	if err := await(t, done, "Run to return"); err != nil {
		t.Errorf("Run: %v", err)
	}
	if n := running.Load(); n != 0 {
		t.Errorf("%d reads still running after Run returned", n)
	}
	if snap, _ := s.current(); snap != nil {
		t.Errorf("a cancelled read was stored as version %d", snap.version)
	}
}

func TestBoardPublishesEachRepoRead(t *testing.T) {
	gates := make([]chan struct{}, 3)
	for i := range gates {
		gates[i] = make(chan struct{})
	}
	slow := &fakeRepo{name: "slow", brief: contract.Brief{Goals: []contract.Goal{{ID: "g", Goal: "goal"}}},
		idle: []contract.Goal{{ID: "g"}}, beadsFn: func(ctx context.Context, n int) ([]pipeline.BoardBead, error) {
			select {
			case <-gates[n-1]:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return []pipeline.BoardBead{{ID: fmt.Sprint(n)}}, nil
		}}
	// Hold the next fast read so the superseded refresh can be observed in full.
	nextFast := make(chan struct{})
	fast := &fakeRepo{name: "fast", beadsFn: func(ctx context.Context, n int) ([]pipeline.BoardBead, error) {
		if n == 3 {
			select {
			case <-nextFast:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return []pipeline.BoardBead{{ID: fmt.Sprint(n)}}, nil
	}}
	s := newServer(t, slow, fast)
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", srv.URL+"/api/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = s.host
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	ids := eventIDs(ctx, t, resp.Body)
	var revision uint64
	for i, gate := range gates {
		version := uint64(i + 1)
		if version == 3 {
			close(nextFast)
		}
		id := await(t, ids, "partial board event")
		for version > 1 && id == version-1 {
			id = await(t, ids, "next refresh event")
		}
		if id != version {
			t.Fatalf("partial event %d, want %d", id, version)
		}
		v := boardNow(t, s)
		if v.Revision <= revision {
			t.Fatalf("partial revision %d after %d", v.Revision, revision)
		}
		revision = v.Revision
		partial, _ := s.current()
		r := v.Repos[0]
		if v.Version != version || v.Repos[1].Read != version || v.Repos[1].Beads[0].ID != fmt.Sprint(version) {
			t.Fatalf("partial board %+v", v)
		}
		if r.Name != "slow" || r.Error != "" || r.Read != version-1 {
			t.Fatalf("pending repo %+v", r)
		}
		if i == 0 {
			if len(r.Beads)+len(r.Goals)+len(r.Idle) != 0 {
				t.Fatalf("initial repo %+v", r)
			}
		} else if len(r.Beads) != 1 || r.Beads[0].ID != fmt.Sprint(i) || !slices.Equal(r.Goals, []Goal{{ID: "g", Goal: "goal"}}) || !slices.Equal(r.Idle, []string{"g"}) {
			t.Fatalf("previous read %+v", r)
		}
		if version == 2 {
			s.changed()
		}
		close(gate)
		if id := await(t, ids, "complete board event"); id != version {
			t.Fatalf("complete event %d, want %d", id, version)
		}
		v = awaitSettled(t, s, version)
		settled, _ := s.current()
		if &partial.encoded[1][0] != &settled.encoded[1][0] {
			t.Fatal("the unchanged fast repo was encoded again")
		}
		if v.Revision <= revision {
			t.Fatalf("complete revision %d after %d", v.Revision, revision)
		}
		revision = v.Revision
		if v.Version != version || v.Repos[0].Read != version || v.Repos[1].Read != version {
			t.Fatalf("complete board %+v", v)
		}
		if version == 1 {
			s.changed()
		}
	}
}

func TestRefreshReportsMarshalFailureOnEveryRepo(t *testing.T) {
	bad := &fakeRepo{name: "bad", beads: []pipeline.BoardBead{{Updated: time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)}}}
	s := newServer(t, bad, &fakeRepo{})
	for _, r := range awaitSettled(t, s, 1).Repos {
		if !strings.Contains(r.Error, "the board could not be written") {
			t.Fatalf("repo %+v", r)
		}
	}
}

func TestFailedEncodingKeepsPublishedPartialRead(t *testing.T) {
	release := make(chan struct{})
	fast := &fakeRepo{name: "fast", beadsFn: func(_ context.Context, n int) ([]pipeline.BoardBead, error) {
		if n == 1 {
			return []pipeline.BoardBead{{ID: "fast-1"}}, nil
		}
		return nil, errors.New("read failed")
	}}
	slow := &fakeRepo{name: "slow", beadsFn: func(ctx context.Context, n int) ([]pipeline.BoardBead, error) {
		if n == 1 {
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return []pipeline.BoardBead{{Updated: time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)}}, nil
		}
		return nil, nil
	}}
	s := newServer(t, fast, slow)
	if r := awaitVersion(t, s, 1).Repos[0]; r.Read != 1 || len(r.Beads) != 1 {
		t.Fatalf("first publication: %+v", r)
	}
	close(release)
	for _, r := range awaitSettled(t, s, 1).Repos {
		if !strings.Contains(r.Error, "the board could not be written") {
			t.Fatalf("encoding failure: %+v", r)
		}
	}
	r := awaitSettled(t, s, s.changed()).Repos[0]
	if r.Error != "read failed" || r.Read != 1 || len(r.Beads) != 1 || r.Beads[0].ID != "fast-1" {
		t.Fatalf("failed reread: %+v", r)
	}
}
