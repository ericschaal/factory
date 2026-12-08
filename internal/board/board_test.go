package board

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/ericschaal/factory/internal/pipeline"
)

// fakeRepo records the moves that reached it.
type fakeRepo struct {
	name  string
	beads []pipeline.BoardBead
	mu    sync.Mutex
	moves []string
	reads int
	stamp string
}

func (f *fakeRepo) Name() string {
	if f.name != "" {
		return f.name
	}
	return "app"
}

func (f *fakeRepo) Beads(context.Context) ([]pipeline.BoardBead, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	if f.beads != nil {
		return f.beads, nil
	}
	return []pipeline.BoardBead{{ID: "a-1", Title: "A bead", Column: pipeline.ColBacklog, Selectable: true, Seen: "h1"}}, nil
}

func (f *fakeRepo) Select(_ context.Context, id, seen string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.moves = append(f.moves, "select "+id+" "+seen)
	if seen != "h1" {
		return "", fmt.Errorf("%s: %w", id, pipeline.ErrStale)
	}
	return id + " selected", nil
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

func (f *fakeRepo) Park(_ context.Context, id, seen string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.moves = append(f.moves, fmt.Sprintf("park %s %s", id, seen))
	if seen != "h1" {
		return "", fmt.Errorf("%s: %w", id, pipeline.ErrStale)
	}
	return id + " is parked", nil
}

func (f *fakeRepo) Drop(_ context.Context, id string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.moves = append(f.moves, "drop "+id)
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
		{"select", "POST", "/api/select", host, s.key, origin, "application/json", body, 200},
		{"select without the key", "POST", "/api/select", host, "", origin, "application/json", body, 401},
		{"select from another site", "POST", "/api/select", host, s.key, "http://evil.example", "application/json", body, 403},
		{"select with no origin", "POST", "/api/select", host, s.key, "", "application/json", body, 403},
		{"select as a form", "POST", "/api/select", host, s.key, origin, "text/plain", body, 415},
		{"select by GET", "GET", "/api/select", host, s.key, origin, "", "", 404},
		{"select a stale view", "POST", "/api/select", host, s.key, origin, "application/json", `{"repo":"app","id":"a-1","seen":"old"}`, 409},
		{"select with no view", "POST", "/api/select", host, s.key, origin, "application/json", `{"repo":"app","id":"a-1"}`, 400},
		{"select in no such repo", "POST", "/api/select", host, s.key, origin, "application/json", `{"repo":"x","id":"a-1","seen":"h1"}`, 400},
		{"drop", "POST", "/api/drop", host, s.key, origin, "application/json", body, 200},
		{"drop from another site", "POST", "/api/drop", host, s.key, "http://evil.example", "application/json", body, 403},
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
		{"park", "POST", "/api/park", host, s.key, origin, "application/json", body, 200},
		{"park a stale view", "POST", "/api/park", host, s.key, origin, "application/json", `{"repo":"app","id":"a-1","seen":"old"}`, 409},
		{"park with no view", "POST", "/api/park", host, s.key, origin, "application/json", `{"repo":"app","id":"a-1"}`, 400},
		{"park from another site", "POST", "/api/park", host, s.key, "http://evil.example", "application/json", body, 403},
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
	want := []string{"select a-1 h1", "select a-1 old", "drop a-1", "answer a-1 2 B ", "replan a-1 h1 [{B } { no}] small", "replan a-1 old [] ", "take back a-1", "park a-1 h1", "park a-1 old"}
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
	if v := get(); f.reads != 1 || len(v.Repos) != 1 || v.Repos[0].Beads[0].ID != "a-1" || len(v.Columns) != 4 {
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

// A board with several repos ranks selectable Backlog beads across all of them
// and marks only one Next.
func TestBoardRanksAcrossRepos(t *testing.T) {
	t0 := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	r1 := &fakeRepo{name: "alpha", beads: []pipeline.BoardBead{
		{ID: "a-1", Title: "P2", Column: pipeline.ColBacklog, Selectable: true, Priority: 2, Created: t0, Rank: 1, Next: true},
	}}
	r2 := &fakeRepo{name: "beta", beads: []pipeline.BoardBead{
		{ID: "b-1", Title: "P1", Column: pipeline.ColBacklog, Selectable: true, Priority: 1, Created: t0.Add(time.Hour), Rank: 1, Next: true},
		{ID: "b-2", Title: "P3", Column: pipeline.ColBacklog, Selectable: true, Priority: 3, Created: t0, Rank: 2},
	}}
	s, err := New([]Repo{r1, r2}, fstest.MapFS{"index.html": {Data: []byte("<!doctype html>")}})
	if err != nil {
		t.Fatal(err)
	}
	l, _, err := s.Listen()
	if err != nil {
		t.Fatal(err)
	}
	l.Close()
	r := httptest.NewRequest("GET", "/api/board", nil)
	r.Host = s.host
	r.Header.Set(KeyHeader, s.key)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatalf("GET /api/board: %d %s", w.Code, w.Body.String())
	}
	var v View
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	a1 := v.Repos[0].Beads[0]
	b1, b2 := v.Repos[1].Beads[0], v.Repos[1].Beads[1]
	if !b1.Next || b1.Rank != 1 || a1.Next || a1.Rank != 2 || b2.Next || b2.Rank != 3 {
		t.Errorf("ranks: b1=%+v a1=%+v b2=%+v", b1, a1, b2)
	}
}
