// Package board serves the lead's board: every repo's beads by column, live,
// with the lead's moves on them. It listens on the loopback
// interface only, and every call that reads beads or moves one carries a
// key that only the terminal that started it printed.
package board

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ericschaal/factory/internal/pipeline"
)

// Repo is one repo as the board reads and moves its beads.
type Repo interface {
	Name() string
	// Read is the repo's beads on the board. goals then reads its product
	// brief and the brief's idle goals among the beads Read listed: the
	// board shows the beads without waiting for it.
	Read(ctx context.Context) (beads Beads, goals func(context.Context) Goals)
	// Queue is the lead's Queue it on a Backlog bead as they saw it (seen);
	// a bead that changed since is refused with pipeline.ErrStale.
	Queue(ctx context.Context, id, seen string) (string, error)
	// Approve is the lead's yes to the risks a shaped bead names, as they
	// saw it (seen): it then joins the queue on its turn.
	Approve(ctx context.Context, id, seen string) (string, error)
	// Bead is one bead in full. seen is the bead as the board last read it,
	// nil when the board holds no read of it: its links and its epic's
	// title may come from there rather than from a fresh read.
	Bead(ctx context.Context, id string, seen *pipeline.BoardBead) (pipeline.BeadDetail, error)
	// Comments returns History with the bead's comments merged into its events.
	Comments(ctx context.Context, id string) ([]pipeline.Entry, error)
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
	// AnswerGoal is the lead's answer on an idle goal: done removes it from
	// the brief, and otherwise it is asked about again in a week.
	AnswerGoal(ctx context.Context, id string, done bool) (string, error)
	// Stamp changes whenever the repo's event log or merge line does.
	Stamp() string
}

// KeyHeader carries the key on every API call but the event stream.
const KeyHeader = "X-Factory-Key"

// Every is how often the refresher looks for a change in the event logs.
var Every = time.Second

// unprompted is how long the refresher waits for a trigger before it reads
// anyway: a hand edit in bd writes no event.
const unprompted = 30 * time.Second

// readDeadline is how long one repo's read, beads and goals, may take before
// the board keeps what it last read of that repo, so a hung bd cannot wedge
// the refresher.
const readDeadline = time.Minute

// Server is the board for repos, serving the page in page.
type Server struct {
	repos map[string]Repo
	names []string
	page  fs.FS
	key   string
	host  string // 127.0.0.1:port, set by Listen

	deadline time.Duration // of one repo's read
	running  atomic.Bool
	revision uint64 // publication sequence of the single refresher
	// trigger wakes the refresher. It holds one token at most, so a burst
	// of triggers costs one more read, never a queue of them.
	trigger chan struct{}

	mu      sync.Mutex
	want    uint64    // counts the triggers
	started uint64    // newest refresh started
	snap    *snapshot // nil until the first read is done
	// stored is closed when the next snapshot is stored, and then replaced.
	stored chan struct{}
}

// New is the board for repos, with a fresh key. page holds index.html and
// its assets.
func New(repos []Repo, page fs.FS) (*Server, error) {
	k := make([]byte, 32)
	if _, err := rand.Read(k); err != nil {
		return nil, err
	}
	s := &Server{
		repos: map[string]Repo{}, page: page, key: hex.EncodeToString(k),
		deadline: readDeadline, trigger: make(chan struct{}, 1), stored: make(chan struct{}),
	}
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
	mux.HandleFunc("GET /api/bead/comments", s.keyed(s.comments))
	mux.HandleFunc("POST /api/answer", s.keyed(s.posted(s.answer)))
	mux.HandleFunc("POST /api/replan", s.keyed(s.posted(s.replan)))
	mux.HandleFunc("POST /api/takeback", s.keyed(s.posted(s.takeBack)))
	mux.HandleFunc("POST /api/later", s.keyed(s.posted(s.later)))
	mux.HandleFunc("POST /api/goal", s.keyed(s.posted(s.goal)))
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

// View is a board publication. Revision orders publications within and across refreshes.
type View struct {
	Revision uint64      `json:"revision"`
	Version  uint64      `json:"version"`
	Settled  bool        `json:"settled"`
	Columns  []string    `json:"columns"`
	Repos    []RepoBeads `json:"repos"`
}

// board answers with the snapshot, from memory. Only before the first one
// does it wait, for as long as the request lives.
func (s *Server) board(w http.ResponseWriter, r *http.Request) {
	snap, next := s.current()
	for snap == nil {
		select {
		case <-r.Context().Done():
			http.Error(w, "the board is not read yet", http.StatusServiceUnavailable)
			return
		case <-next:
			snap, next = s.current()
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	body, err := snap.body()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	_, _ = w.Write(body)
}

// events streams a "changed" for each snapshot of a new version or that
// changes what the page shows, once it is stored, its version as the event's
// id, starting with the one a new connection finds. A refresh's two
// snapshots share a version, so an id comes twice when the goals changed.
// It carries nothing about the beads, so it needs no key: EventSource cannot
// send one in a header, and a key in its URL would sit in logs.
func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "no streaming", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	fmt.Fprint(w, "retry: 3000\n\n")
	fl.Flush()
	beat := time.NewTicker(15 * time.Second)
	defer beat.Stop()
	var sent *snapshot
	for {
		snap, next := s.current()
		if snap != nil && (sent == nil || snap.version != sent.version || !slices.EqualFunc(snap.shown, sent.shown, func(a, b json.RawMessage) bool { return bytes.Equal(a, b) })) {
			sent = snap
			fmt.Fprintf(w, "id: %d\ndata: changed\n\n", snap.version)
			fl.Flush()
		}
		select {
		case <-r.Context().Done():
			return
		case <-next:
		case <-beat.C:
			fmt.Fprint(w, ": beat\n\n")
			fl.Flush()
		}
	}
}

// beadRead carries the cutoff past which a board read can replace the detail's links.
type beadRead struct {
	pipeline.BeadDetail
	Read uint64 `json:"read"`
}

func (s *Server) bead(w http.ResponseWriter, r *http.Request) {
	s.readBead(w, r, func(repo Repo, id string) (any, error) {
		seen, read := s.seen(repo.Name(), id)
		d, err := repo.Bead(r.Context(), id, seen)
		if seen == nil {
			// A refresh overlapping the live listing may carry older links.
			s.mu.Lock()
			read = s.started
			s.mu.Unlock()
		}
		return beadRead{d, read}, err
	})
}

func (s *Server) comments(w http.ResponseWriter, r *http.Request) {
	s.readBead(w, r, func(repo Repo, id string) (any, error) {
		return repo.Comments(r.Context(), id)
	})
}

func (s *Server) readBead(w http.ResponseWriter, r *http.Request, read func(Repo, string) (any, error)) {
	name, id := r.URL.Query().Get("repo"), r.URL.Query().Get("id")
	repo, ok := s.repos[name]
	if !ok || id == "" {
		reply(w, http.StatusBadRequest, result{Error: fmt.Sprintf("no bead %q in repo %q", id, name)})
		return
	}
	d, err := read(repo, id)
	if err != nil {
		reply(w, http.StatusUnprocessableEntity, result{Error: err.Error()})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	reply(w, http.StatusOK, d)
}

func reply(w http.ResponseWriter, code int, res any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(res)
}
