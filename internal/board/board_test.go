package board

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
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
	dropErrs map[string]error
	mu       sync.Mutex
	moves    []string
	reads    int
	stamp    string
	brief    contract.Brief
	briefs   int
}

func (f *fakeRepo) Name() string {
	if f.name != "" {
		return f.name
	}
	return "app"
}

func (f *fakeRepo) Beads(context.Context) ([]pipeline.BoardBead, error) {
	if f.onBeads != nil {
		f.onBeads()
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

func (f *fakeRepo) Brief(context.Context) (contract.Brief, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.briefs++
	return f.brief, nil
}

func (f *fakeRepo) Queue(_ context.Context, id, seen string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.moves = append(f.moves, "queue "+id+" "+seen)
	if seen != "h1" {
		return "", fmt.Errorf("%s: %w", id, pipeline.ErrStale)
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

func (f *fakeRepo) Bead(_ context.Context, id string) (pipeline.BeadDetail, error) {
	if id != "a-1" {
		return pipeline.BeadDetail{}, fmt.Errorf("%s: no such bead", id)
	}
	return pipeline.BeadDetail{BoardBead: pipeline.BoardBead{ID: id}, Description: "Why"}, nil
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
	return s, f, s.Handler(), "http://" + s.host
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
	want := []string{"queue a-1 h1", "approve a-1 h1", "approve a-1 old", "queue a-1 old", "drop a-1 h1", "drop a-1", "drop a-1 old", "drop a-1 h1", "answer a-1 2 B ", "replan a-1 h1 [{B } { no}] small", "replan a-1 old [] ", "take back a-1", "later a-1 h1", "later a-1 old"}
	if strings.Join(f.moves, "|") != strings.Join(want, "|") {
		t.Errorf("moves %q, want %q: a refused call reached the repo", f.moves, want)
	}
}

// The board answers many pages with one read a second, and a move makes
// the next read fresh.
func TestBoardIsReadOnceASecond(t *testing.T) {
	s, f, h, origin := serve(t)
	get := func() View {
		r := httptest.NewRequest("GET", "/api/board", nil)
		r.Host, _ = strings.CutPrefix(origin, "http://")
		r.Header.Set(KeyHeader, s.key)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var v View
		if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	for range 5 {
		get()
	}
	if v := get(); f.reads != 1 || len(v.Repos) != 1 || v.Repos[0].Beads[0].ID != "a-1" || len(v.Columns) != len(pipeline.Columns) {
		t.Errorf("%d reads, view %+v", f.reads, v)
	}
	s.stale()
	get()
	if f.reads != 2 {
		t.Errorf("%d reads after a move, want 2", f.reads)
	}
}

// The event stream says only that something changed, when an event log
// did.
func TestEvents(t *testing.T) {
	Every = 10 * time.Millisecond
	_, f, h, origin := serve(t)
	srv := httptest.NewServer(h)
	defer srv.Close()
	req, _ := http.NewRequest("GET", srv.URL+"/api/events", nil)
	req.Host, _ = strings.CutPrefix(origin, "http://")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	resp, err := http.DefaultClient.Do(req.WithContext(ctx))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content type %q", ct)
	}
	f.set("1")
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		if line := sc.Text(); strings.HasPrefix(line, "data:") {
			if line != "data: changed" {
				t.Errorf("event %q carries more than a change", line)
			}
			return
		}
	}
	t.Errorf("no change event: %v", sc.Err())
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

	req := httptest.NewRequest("GET", "/api/board", nil)
	req.Host = s.host
	req.Header.Set(KeyHeader, s.key)
	w := httptest.NewRecorder()
	start := time.Now()
	s.Handler().ServeHTTP(w, req)
	elapsed := time.Since(start)

	if w.Code != http.StatusOK {
		t.Fatalf("status %d %q, want 200", w.Code, w.Body.String())
	}
	if maxInFlight.Load() < 2 {
		t.Errorf("max concurrent repo reads = %d, want >= 2", maxInFlight.Load())
	}
	if elapsed >= 2*slow {
		t.Errorf("board read took %v, want < %v (about one repo's time, not sequential %v)", elapsed, 2*slow, 2*slow+50*time.Millisecond)
	}

	var v View
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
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
	return s
}

// Each repo carries its brief's goals, the focus first, read once per board
// read; a repo with no brief carries an empty list.
func TestBoardGoals(t *testing.T) {
	briefed := &fakeRepo{name: "briefed", brief: contract.Brief{Purpose: "p", Goals: []contract.Goal{
		{ID: "faster-builds", Goal: "Builds take under a minute.", Done: "CI says so."},
		{ID: "fewer-flakes", Goal: "No flaky tests.", Done: "A week green."}}}}
	bare := &fakeRepo{name: "bare"}
	s := newServer(t, briefed, bare)
	var v struct {
		Repos []struct {
			Name  string            `json:"name"`
			Goals []json.RawMessage `json:"goals"`
		} `json:"repos"`
	}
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
