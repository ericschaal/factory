// Package board serves the lead's board: every repo's beads by column, live,
// with the lead's moves on them. It listens on the loopback
// interface only, and every call that reads beads or moves one carries a
// key that only the terminal that started it printed.
package board

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/pipeline"
)

// Repo is one repo as the board reads and moves its beads.
type Repo interface {
	Name() string
	// Beads are the repo's beads on the board.
	Beads(ctx context.Context) ([]pipeline.BoardBead, error)
	// Brief is the repo's product brief.
	Brief(ctx context.Context) (contract.Brief, error)
	// Queue is the lead's Queue it on a Backlog bead as they saw it (seen);
	// a bead that changed since is refused with pipeline.ErrStale.
	Queue(ctx context.Context, id, seen string) (string, error)
	// Approve is the lead's yes to the risks a shaped bead names, as they
	// saw it (seen): it then joins the queue on its turn.
	Approve(ctx context.Context, id, seen string) (string, error)
	// Bead is one bead in full.
	Bead(ctx context.Context, id string) (pipeline.BeadDetail, error)
	// Answer answers question qid of a bead waiting on the lead: with an
	// option (choice is its letter or "ok"), or else with text.
	Answer(ctx context.Context, id, qid, choice, text string) (string, error)
	// Replan sends the planner the lead's answers to a Backlog bead's
	// questions and their note, for the bead as they saw it (seen).
	Replan(ctx context.Context, id, seen string, answers []pipeline.LeadAnswer, note string) (string, error)
	// TakeBack takes a bead back from the planner.
	TakeBack(ctx context.Context, id string) (string, error)
	// Later is the lead's Not now on a Backlog bead, as they saw it (seen):
	// nothing works on it until they send it to the planner.
	Later(ctx context.Context, id, seen string) (string, error)
	// Drop asks the dispatcher to drop a bead; when seen is non-empty, a bead
	// that changed since is refused with pipeline.ErrStale.
	Drop(ctx context.Context, id, seen string) (string, error)
	// Stamp changes whenever the repo's event log does.
	Stamp() string
}

// KeyHeader carries the key on every API call but the event stream.
const KeyHeader = "X-Factory-Key"

// Every is how often the event stream looks for a change.
var Every = time.Second

// fresh is how long one read of every repo's beads serves the board.
const fresh = time.Second

// Server is the board for repos, serving the page in page.
type Server struct {
	repos map[string]Repo
	names []string
	page  fs.FS
	key   string
	host  string // 127.0.0.1:port, set by Listen

	mu     sync.Mutex
	cached []byte
	at     time.Time
}

// New is the board for repos, with a fresh key. page holds index.html and
// its assets.
func New(repos []Repo, page fs.FS) (*Server, error) {
	k := make([]byte, 32)
	if _, err := rand.Read(k); err != nil {
		return nil, err
	}
	s := &Server{repos: map[string]Repo{}, page: page, key: hex.EncodeToString(k)}
	for _, r := range repos {
		s.repos[r.Name()] = r
		s.names = append(s.names, r.Name())
	}
	return s, nil
}

// Listen takes a random port on the loopback interface and returns the
// listener and the URL to open, the key in its fragment: a browser never
// sends a fragment, so the key is in no request line or log.
func (s *Server) Listen() (net.Listener, string, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, "", err
	}
	s.host = l.Addr().String()
	return l, "http://" + s.host + "/#key=" + s.key, nil
}

// Handler routes the page and the API.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/board", s.keyed(s.board))
	mux.HandleFunc("GET /api/events", s.events)
	mux.HandleFunc("POST /api/queue", s.keyed(s.posted(s.queue)))
	mux.HandleFunc("POST /api/approve", s.keyed(s.posted(s.approve)))
	mux.HandleFunc("POST /api/drop", s.keyed(s.posted(s.drop)))
	mux.HandleFunc("POST /api/drop-many", s.keyed(s.posted(s.dropMany)))
	mux.HandleFunc("GET /api/bead", s.keyed(s.bead))
	mux.HandleFunc("POST /api/answer", s.keyed(s.posted(s.answer)))
	mux.HandleFunc("POST /api/replan", s.keyed(s.posted(s.replan)))
	mux.HandleFunc("POST /api/takeback", s.keyed(s.posted(s.takeBack)))
	mux.HandleFunc("POST /api/later", s.keyed(s.posted(s.later)))
	mux.Handle("GET /", http.FileServerFS(s.page))
	return s.hosted(mux)
}

// hosted refuses a request for any other host than the one it listens on,
// so a page on another site that resolves its own name to 127.0.0.1 (DNS
// rebinding) reads nothing.
func (s *Server) hosted(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.host == "" || r.Host != s.host {
			http.Error(w, "wrong host", http.StatusMisdirectedRequest)
			return
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'")
		h.ServeHTTP(w, r)
	})
}

// keyed refuses a call without the key.
func (s *Server) keyed(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get(KeyHeader)), []byte(s.key)) != 1 {
			http.Error(w, "no key", http.StatusUnauthorized)
			return
		}
		h(w, r)
	}
}

// posted refuses a move that is not JSON from the board's own page.
func (s *Server) posted(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Origin") != "http://"+s.host {
			http.Error(w, "wrong origin", http.StatusForbidden)
			return
		}
		if t, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); t != "application/json" {
			http.Error(w, "send JSON", http.StatusUnsupportedMediaType)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		h(w, r)
	}
}

// RepoBeads are one repo's beads and its brief's goals, the focus first, or
// why they could not be read.
type RepoBeads struct {
	Name  string               `json:"name"`
	Goals []Goal               `json:"goals"`
	Beads []pipeline.BoardBead `json:"beads"`
	Error string               `json:"error,omitempty"`
}

// Goal is one goal of a repo's brief, as the board names it.
type Goal struct {
	ID   string `json:"id"`
	Goal string `json:"goal"`
}

// read reads repo r's beads and brief, concurrently.
func read(ctx context.Context, name string, r Repo) RepoBeads {
	var (
		rb                 = RepoBeads{Name: name, Goals: []Goal{}}
		brief              contract.Brief
		beadsErr, briefErr error
		wg                 sync.WaitGroup
	)
	wg.Go(func() { rb.Beads, beadsErr = r.Beads(ctx) })
	wg.Go(func() { brief, briefErr = r.Brief(ctx) })
	wg.Wait()
	if err := errors.Join(beadsErr, briefErr); err != nil {
		rb.Error = err.Error()
	}
	if rb.Beads == nil {
		rb.Beads = []pipeline.BoardBead{}
	}
	for _, g := range brief.Goals {
		rb.Goals = append(rb.Goals, Goal{ID: g.ID, Goal: g.Goal})
	}
	return rb
}

// View is the whole board.
type View struct {
	Columns []string    `json:"columns"`
	Repos   []RepoBeads `json:"repos"`
}

// board answers with every repo's beads and goals, read at most once a second
// however many pages ask, reading repos concurrently in configured order.
func (s *Server) board(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cached == nil || time.Since(s.at) > fresh {
		v := View{Columns: pipeline.Columns, Repos: make([]RepoBeads, len(s.names))}
		ctx := r.Context()
		var wg sync.WaitGroup
		for i, n := range s.names {
			wg.Go(func() { v.Repos[i] = read(ctx, n, s.repos[n]) })
		}
		wg.Wait()
		b, err := json.Marshal(v)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		s.cached, s.at = b, time.Now()
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(s.cached)
}

// stale drops the cached board after a move, so the next read shows it.
func (s *Server) stale() {
	s.mu.Lock()
	s.cached = nil
	s.mu.Unlock()
}

// events streams a bare "changed" whenever an event log changes. It
// carries nothing about the beads, so it needs no key: EventSource cannot
// send one in a header, and a key in its URL would sit in logs.
func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "no streaming", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	last := s.stamps()
	fmt.Fprint(w, "retry: 3000\n\n")
	fl.Flush()
	tick, beat := time.NewTicker(Every), time.NewTicker(15*time.Second)
	defer tick.Stop()
	defer beat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-tick.C:
			if now := s.stamps(); now != last {
				last = now
				s.stale()
				fmt.Fprint(w, "data: changed\n\n")
				fl.Flush()
			}
		case <-beat.C:
			fmt.Fprint(w, ": beat\n\n")
			fl.Flush()
		}
	}
}

func (s *Server) stamps() string {
	var b strings.Builder
	for _, n := range s.names {
		b.WriteString(n + "=" + s.repos[n].Stamp() + "\n")
	}
	return b.String()
}

// move is a Queue it, drop or answer from the page.
type move struct {
	Repo string `json:"repo"`
	ID   string `json:"id"`
	Seen string `json:"seen"`
	// An answer's: the question it answers, and the option or the words.
	Question string `json:"question"`
	Choice   string `json:"choice"`
	Text     string `json:"text"`
	// A replan's: the answers to the planner's questions, and a note.
	Answers []pipeline.LeadAnswer `json:"answers"`
	Note    string                `json:"note"`
}

// dropTarget is one bead to drop, with the content hash it was seen with.
type dropTarget struct {
	Repo string `json:"repo"`
	ID   string `json:"id"`
	Seen string `json:"seen"`
}

// dropBatch is a bulk drop request from the page.
type dropBatch struct {
	Beads []dropTarget `json:"beads"`
}

// result is a move's answer: what was done, or why not.
type result struct {
	Message string   `json:"message,omitempty"`
	Error   string   `json:"error,omitempty"`
	Stale   bool     `json:"stale,omitempty"`
	Dropped []string `json:"dropped,omitempty"`
	Skipped []string `json:"skipped,omitempty"`
	Failed  []string `json:"failed,omitempty"`
}

func (s *Server) read(w http.ResponseWriter, r *http.Request) (Repo, move, bool) {
	var m move
	if err := json.NewDecoder(r.Body).Decode(&m); err != nil {
		reply(w, http.StatusBadRequest, result{Error: "bad move: " + err.Error()})
		return nil, m, false
	}
	repo, ok := s.repos[m.Repo]
	if !ok || m.ID == "" {
		reply(w, http.StatusBadRequest, result{Error: fmt.Sprintf("no bead %q in repo %q", m.ID, m.Repo)})
		return nil, m, false
	}
	return repo, m, true
}

func (s *Server) queue(w http.ResponseWriter, r *http.Request) {
	s.seenMove(w, r, "Queue it", Repo.Queue)
}

func (s *Server) approve(w http.ResponseWriter, r *http.Request) {
	s.seenMove(w, r, "approve", Repo.Approve)
}

// seenMove makes a move that needs the bead as the lead saw it.
func (s *Server) seenMove(w http.ResponseWriter, r *http.Request, name string, move func(Repo, context.Context, string, string) (string, error)) {
	repo, m, ok := s.read(w, r)
	if !ok {
		return
	}
	if m.Seen == "" {
		reply(w, http.StatusBadRequest, result{Error: name + " needs the bead as you saw it"})
		return
	}
	msg, err := move(repo, r.Context(), m.ID, m.Seen)
	s.stale()
	switch {
	case errors.Is(err, pipeline.ErrStale):
		reply(w, http.StatusConflict, result{Error: err.Error(), Stale: true})
	case err != nil:
		reply(w, http.StatusUnprocessableEntity, result{Error: err.Error()})
	default:
		reply(w, http.StatusOK, result{Message: msg})
	}
}

func (s *Server) drop(w http.ResponseWriter, r *http.Request) {
	repo, m, ok := s.read(w, r)
	if !ok {
		return
	}
	msg, err := repo.Drop(r.Context(), m.ID, m.Seen)
	s.stale()
	switch {
	case errors.Is(err, pipeline.ErrStale):
		reply(w, http.StatusConflict, result{Error: err.Error(), Stale: true})
	case err != nil:
		reply(w, http.StatusUnprocessableEntity, result{Error: err.Error()})
	default:
		reply(w, http.StatusOK, result{Message: msg})
	}
}

func (s *Server) dropMany(w http.ResponseWriter, r *http.Request) {
	var req dropBatch
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		reply(w, http.StatusBadRequest, result{Error: "bad move: " + err.Error()})
		return
	}
	if len(req.Beads) == 0 {
		reply(w, http.StatusBadRequest, result{Error: "drop needs at least one bead"})
		return
	}
	seen := make(map[string]bool, len(req.Beads))
	targets := make([]dropTarget, 0, len(req.Beads))
	for _, it := range req.Beads {
		if _, ok := s.repos[it.Repo]; !ok || it.ID == "" {
			reply(w, http.StatusBadRequest, result{Error: fmt.Sprintf("no bead %q in repo %q", it.ID, it.Repo)})
			return
		}
		if it.Seen == "" {
			reply(w, http.StatusBadRequest, result{Error: fmt.Sprintf("%s: bulk drop needs each bead as you saw it", it.ID)})
			return
		}
		k := it.Repo + "/" + it.ID
		if seen[k] {
			continue
		}
		seen[k] = true
		targets = append(targets, it)
	}
	manyRepos := len(s.names) > 1
	label := func(it dropTarget) string {
		if manyRepos {
			return it.Repo + "/" + it.ID
		}
		return it.ID
	}
	var dropped, skipped, failed []string
	for _, it := range targets {
		_, err := s.repos[it.Repo].Drop(r.Context(), it.ID, it.Seen)
		switch {
		case err == nil:
			dropped = append(dropped, label(it))
		case errors.Is(err, pipeline.ErrStale):
			skipped = append(skipped, label(it))
		default:
			failed = append(failed, fmt.Sprintf("%s (%s)", label(it), err.Error()))
		}
	}
	s.stale()
	msg := dropManyMessage(dropped, skipped, failed)
	switch {
	case len(dropped) > 0:
		reply(w, http.StatusOK, result{Message: msg, Stale: len(skipped) > 0, Dropped: dropped, Skipped: skipped, Failed: failed})
	case len(skipped) > 0 && len(failed) == 0:
		reply(w, http.StatusConflict, result{Error: msg, Stale: true, Skipped: skipped})
	default:
		reply(w, http.StatusUnprocessableEntity, result{Error: msg, Stale: len(skipped) > 0, Skipped: skipped, Failed: failed})
	}
}

func dropManyMessage(dropped, skipped, failed []string) string {
	var parts []string
	switch len(dropped) {
	case 0:
		parts = append(parts, "Dropped none.")
	case 1:
		parts = append(parts, "Drop requested for 1 bead.")
	default:
		parts = append(parts, fmt.Sprintf("Drop requested for %d beads.", len(dropped)))
	}
	if len(skipped) > 0 {
		parts = append(parts, fmt.Sprintf("Skipped %d that changed since the board loaded: %s.", len(skipped), strings.Join(skipped, ", ")))
	}
	if len(failed) > 0 {
		parts = append(parts, fmt.Sprintf("Could not drop %d: %s.", len(failed), strings.Join(failed, ", ")))
	}
	return strings.Join(parts, " ")
}

// bead answers with one bead in full.
func (s *Server) bead(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.repos[r.URL.Query().Get("repo")]
	id := r.URL.Query().Get("id")
	if !ok || id == "" {
		reply(w, http.StatusBadRequest, result{Error: fmt.Sprintf("no bead %q in repo %q", id, r.URL.Query().Get("repo"))})
		return
	}
	d, err := repo.Bead(r.Context(), id)
	if err != nil {
		reply(w, http.StatusUnprocessableEntity, result{Error: err.Error()})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(d)
}

func (s *Server) answer(w http.ResponseWriter, r *http.Request) {
	repo, m, ok := s.read(w, r)
	if !ok {
		return
	}
	msg, err := repo.Answer(r.Context(), m.ID, m.Question, m.Choice, m.Text)
	s.stale()
	if err != nil {
		reply(w, http.StatusUnprocessableEntity, result{Error: err.Error()})
		return
	}
	reply(w, http.StatusOK, result{Message: msg})
}

func (s *Server) replan(w http.ResponseWriter, r *http.Request) {
	repo, m, ok := s.read(w, r)
	if !ok {
		return
	}
	if m.Seen == "" {
		reply(w, http.StatusBadRequest, result{Error: "a replan needs the bead as you saw it"})
		return
	}
	msg, err := repo.Replan(r.Context(), m.ID, m.Seen, m.Answers, m.Note)
	s.stale()
	switch {
	case errors.Is(err, pipeline.ErrStale):
		reply(w, http.StatusConflict, result{Error: err.Error(), Stale: true})
	case err != nil:
		reply(w, http.StatusUnprocessableEntity, result{Error: err.Error()})
	default:
		reply(w, http.StatusOK, result{Message: msg})
	}
}

func (s *Server) takeBack(w http.ResponseWriter, r *http.Request) {
	repo, m, ok := s.read(w, r)
	if !ok {
		return
	}
	msg, err := repo.TakeBack(r.Context(), m.ID)
	s.stale()
	if err != nil {
		reply(w, http.StatusUnprocessableEntity, result{Error: err.Error()})
		return
	}
	reply(w, http.StatusOK, result{Message: msg})
}

func (s *Server) later(w http.ResponseWriter, r *http.Request) {
	s.seenMove(w, r, "Not now", Repo.Later)
}

func reply(w http.ResponseWriter, code int, res result) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(res)
}
