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
	"errors"
	"fmt"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ericschaal/factory/internal/contract"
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

	mu   sync.Mutex
	want uint64    // counts the triggers
	snap *snapshot // nil until the first read is done
	// stored is closed when the next snapshot is stored, and then replaced.
	stored chan struct{}
}

// snapshot is an immutable board publication.
type snapshot struct {
	version uint64
	settled bool
	body    func() ([]byte, error)
	shown   []json.RawMessage
	repos   []RepoBeads
	encoded []json.RawMessage // cached JSON for repos, including on an error board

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

// Beads is one read of a repo's beads on the board, or why they could not
// be read.
type Beads struct {
	Beads []pipeline.BoardBead
	Err   error
	// Line is the merge line as the dispatcher last saved it; nil: none.
	Line *pipeline.LineSnapshot
}

// Goals is one read of a repo's product brief and of the brief's goals the
// lead is asked whether they are done (pipeline.IdleGoals), each with why it
// could not be read. IdleErr is why the idle goals' own read failed; they
// are also unknown when the beads or the brief are.
type Goals struct {
	Brief    contract.Brief
	BriefErr error
	Idle     []contract.Goal
	IdleErr  error
}

// RepoBeads are one repo's beads and its brief's goals, the focus first, or
// why they could not be read. Idle are the ids of the goals the lead is
// asked whether they are done (Snapshot.Idle).
type RepoBeads struct {
	Name  string                 `json:"name"`
	Read  uint64                 `json:"read"`
	Goals []Goal                 `json:"goals"`
	Idle  []string               `json:"idle"`
	Beads []pipeline.BoardBead   `json:"beads"`
	Line  *pipeline.LineSnapshot `json:"line,omitempty"`
	Error string                 `json:"error,omitempty"`

	beadsErr, goalsErr error // of the last read of each
}

// Goal is one goal of a repo's brief, as the board names it.
type Goal struct {
	ID   string `json:"id"`
	Goal string `json:"goal"`
}

// withBeads is repo name once version's read of its beads answered b. What
// could not be read it takes from last, the repo as it was last read, and
// says why; the goals are last's, and so is why they could not be read.
func withBeads(name string, version uint64, b Beads, last RepoBeads) RepoBeads {
	rb := RepoBeads{Name: name, Read: version, Goals: last.Goals, Idle: last.Idle, Beads: b.Beads, Line: b.Line,
		beadsErr: b.Err, goalsErr: last.goalsErr}
	if b.Err != nil {
		rb.Beads = last.Beads
		rb.Read = last.Read
	}
	if rb.Beads == nil {
		rb.Beads = []pipeline.BoardBead{}
	}
	if rb.Goals == nil {
		rb.Goals = []Goal{}
	}
	if rb.Idle == nil {
		rb.Idle = []string{}
	}
	rb.Error = errText(rb.beadsErr, rb.goalsErr)
	return rb
}

// withGoals is rb once the read of its goals answered g. The goals it could
// not read stay as rb has them, and it says why.
func withGoals(rb RepoBeads, g Goals) RepoBeads {
	rb.goalsErr = errors.Join(g.BriefErr, g.IdleErr)
	rb.Error = errText(rb.beadsErr, rb.goalsErr)
	if g.BriefErr == nil {
		rb.Goals = []Goal{}
		for _, x := range g.Brief.Goals {
			rb.Goals = append(rb.Goals, Goal{ID: x.ID, Goal: x.Goal})
		}
	}
	if rb.beadsErr == nil && rb.goalsErr == nil {
		rb.Idle = []string{}
		for _, x := range g.Idle {
			rb.Idle = append(rb.Idle, x.ID)
		}
	}
	return rb
}

func errText(errs ...error) string {
	if err := errors.Join(errs...); err != nil {
		return err.Error()
	}
	return ""
}

// View is a board publication. Revision orders publications within and across refreshes.
type View struct {
	Revision uint64      `json:"revision"`
	Version  uint64      `json:"version"`
	Settled  bool        `json:"settled"`
	Columns  []string    `json:"columns"`
	Repos    []RepoBeads `json:"repos"`
}

// Run keeps the board's snapshot fresh until ctx ends: it reads every repo at
// the start, after each move, when an event log changes, and when nothing
// has prompted a read for a while. It is the only writer of the snapshot, so
// a second Run on the same Server is refused.
func (s *Server) Run(ctx context.Context) error {
	if !s.running.CompareAndSwap(false, true) {
		return errors.New("the board is already running")
	}
	defer s.running.Store(false)
	s.changed()
	last := s.stamps()
	tick, idle := time.NewTicker(Every), time.NewTimer(unprompted)
	defer tick.Stop()
	defer idle.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-s.trigger:
			s.refresh(ctx)
			idle.Reset(unprompted)
		case <-tick.C:
			if now := s.stamps(); now != last {
				last = now
				s.changed()
			}
		case <-idle.C:
			s.changed()
		}
	}
}

// changed asks for a fresh read of the beads, without waiting for it, and
// returns the version from which the board reflects everything written
// before this call.
func (s *Server) changed() uint64 {
	s.mu.Lock()
	s.want++
	n := s.want
	s.mu.Unlock()
	select {
	case s.trigger <- struct{}{}:
	default: // a read is already due, and it will see this version
	}
	return n
}

// refresh publishes each repo’s beads and goals as their reads finish.
func (s *Server) refresh(ctx context.Context) {
	s.mu.Lock()
	version, prev := s.want, s.snap
	s.mu.Unlock()
	if prev != nil && prev.settled && prev.version >= version {
		return
	}
	last := make([]RepoBeads, len(s.names))
	if prev != nil {
		copy(last, prev.repos)
	} else {
		for i, name := range s.names {
			last[i] = RepoBeads{Name: name, Goals: []Goal{}, Idle: []string{}, Beads: []pipeline.BoardBead{}}
		}
	}
	type result struct {
		index int
		repo  RepoBeads
		goals bool
	}
	results := make(chan result, 2*len(last))
	for i, name := range s.names {
		go func() {
			ctx, cancel := context.WithTimeout(ctx, s.deadline)
			defer cancel()
			b, readGoals := s.repos[name].Read(ctx)
			rb := withBeads(name, version, b, last[i])
			results <- result{index: i, repo: rb}
			results <- result{index: i, repo: withGoals(rb, readGoals(ctx)), goals: true}
		}()
	}
	repos := slices.Clone(last)
	encoded := make([]json.RawMessage, len(last))
	if prev == nil {
		prev = &snapshot{repos: last}
	}
	copy(encoded, prev.encoded)
	remaining := 2 * len(last)
	for {
		if remaining > 0 {
			r := <-results
			queued := len(results)
			for {
				old := repos[r.index]
				if !r.goals || old.Error != r.repo.Error || !slices.Equal(old.Goals, r.repo.Goals) || !slices.Equal(old.Idle, r.repo.Idle) {
					encoded[r.index] = nil
				}
				repos[r.index] = r.repo
				remaining--
				if queued == 0 {
					break
				}
				queued--
				r = <-results
			}
		}
		if ctx.Err() == nil {
			next := &snapshot{version: version, settled: remaining == 0, repos: slices.Clone(repos)}
			s.store(ctx, next, encoded, prev)
			prev = next
		}
		if remaining == 0 {
			return
		}
	}
}

func (s *Server) store(ctx context.Context, next *snapshot, encoded []json.RawMessage, prev *snapshot) {
	for i, r := range next.repos {
		if encoded[i] != nil {
			continue
		}
		raw, err := json.Marshal(r)
		if err != nil {
			next.repos = prev.repos
			next.encoded = prev.encoded
			next.shown = make([]json.RawMessage, len(s.names))
			for j, name := range s.names {
				failed := RepoBeads{Name: name, Goals: []Goal{}, Beads: []pipeline.BoardBead{}, Error: "the board could not be written: " + err.Error()}
				next.shown[j], _ = json.Marshal(failed)
			}
			break
		}
		encoded[i] = raw
	}
	if next.shown == nil {
		next.encoded = slices.Clone(encoded)
		next.shown = next.encoded
	}
	s.revision++
	view := struct {
		View
		Repos []json.RawMessage `json:"repos"`
	}{View{Revision: s.revision, Version: next.version, Settled: next.settled, Columns: pipeline.Columns}, next.shown}
	next.body = sync.OnceValues(func() ([]byte, error) { return json.Marshal(view) })
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx.Err() != nil {
		return
	}
	s.snap = next
	close(s.stored)
	s.stored = make(chan struct{})
}

// seen is bead id of repo as the snapshot holds it, nil when it holds none.
func (s *Server) seen(repo, id string) *pipeline.BoardBead {
	snap, _ := s.current()
	if snap == nil {
		return nil
	}
	for _, r := range snap.repos {
		if r.Name != repo {
			continue
		}
		for i := range r.Beads {
			if r.Beads[i].ID == id {
				b := r.Beads[i]
				return &b
			}
		}
	}
	return nil
}

// current is the snapshot, nil before the first, and a channel closed when
// the next one is stored.
func (s *Server) current() (*snapshot, <-chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snap, s.stored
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
	// A goal's answer: Done, or else Not yet.
	Done bool `json:"done"`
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

// result is a move's answer: what was done, or why not. Version is the
// board's version from which it shows the move, when the move reached a repo.
type result struct {
	Version uint64   `json:"version,omitempty"`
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
	ver := s.changed()
	switch {
	case errors.Is(err, pipeline.ErrStale):
		reply(w, http.StatusConflict, result{Version: ver, Error: err.Error(), Stale: true})
	case err != nil:
		reply(w, http.StatusUnprocessableEntity, result{Version: ver, Error: err.Error()})
	default:
		reply(w, http.StatusOK, result{Version: ver, Message: msg})
	}
}

func (s *Server) drop(w http.ResponseWriter, r *http.Request) {
	repo, m, ok := s.read(w, r)
	if !ok {
		return
	}
	msg, err := repo.Drop(r.Context(), m.ID, m.Seen)
	ver := s.changed()
	switch {
	case errors.Is(err, pipeline.ErrStale):
		reply(w, http.StatusConflict, result{Version: ver, Error: err.Error(), Stale: true})
	case err != nil:
		reply(w, http.StatusUnprocessableEntity, result{Version: ver, Error: err.Error()})
	default:
		reply(w, http.StatusOK, result{Version: ver, Message: msg})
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
	ver := s.changed()
	msg := dropManyMessage(dropped, skipped, failed)
	switch {
	case len(dropped) > 0:
		reply(w, http.StatusOK, result{Version: ver, Message: msg, Stale: len(skipped) > 0, Dropped: dropped, Skipped: skipped, Failed: failed})
	case len(skipped) > 0 && len(failed) == 0:
		reply(w, http.StatusConflict, result{Version: ver, Error: msg, Stale: true, Skipped: skipped})
	default:
		reply(w, http.StatusUnprocessableEntity, result{Version: ver, Error: msg, Stale: len(skipped) > 0, Skipped: skipped, Failed: failed})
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

func (s *Server) bead(w http.ResponseWriter, r *http.Request) {
	s.readBead(w, r, func(repo Repo, id string) (any, error) {
		return repo.Bead(r.Context(), id, s.seen(repo.Name(), id))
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

func (s *Server) answer(w http.ResponseWriter, r *http.Request) {
	repo, m, ok := s.read(w, r)
	if !ok {
		return
	}
	msg, err := repo.Answer(r.Context(), m.ID, m.Question, m.Choice, m.Text)
	ver := s.changed()
	if err != nil {
		reply(w, http.StatusUnprocessableEntity, result{Version: ver, Error: err.Error()})
		return
	}
	reply(w, http.StatusOK, result{Version: ver, Message: msg})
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
	ver := s.changed()
	switch {
	case errors.Is(err, pipeline.ErrStale):
		reply(w, http.StatusConflict, result{Version: ver, Error: err.Error(), Stale: true})
	case err != nil:
		reply(w, http.StatusUnprocessableEntity, result{Version: ver, Error: err.Error()})
	default:
		reply(w, http.StatusOK, result{Version: ver, Message: msg})
	}
}

func (s *Server) takeBack(w http.ResponseWriter, r *http.Request) {
	repo, m, ok := s.read(w, r)
	if !ok {
		return
	}
	msg, err := repo.TakeBack(r.Context(), m.ID)
	ver := s.changed()
	if err != nil {
		reply(w, http.StatusUnprocessableEntity, result{Version: ver, Error: err.Error()})
		return
	}
	reply(w, http.StatusOK, result{Version: ver, Message: msg})
}

func (s *Server) later(w http.ResponseWriter, r *http.Request) {
	s.seenMove(w, r, "Not now", Repo.Later)
}

// goal answers whether an idle goal (its id in the move's) is done.
func (s *Server) goal(w http.ResponseWriter, r *http.Request) {
	repo, m, ok := s.read(w, r)
	if !ok {
		return
	}
	msg, err := repo.AnswerGoal(r.Context(), m.ID, m.Done)
	ver := s.changed()
	if err != nil {
		reply(w, http.StatusUnprocessableEntity, result{Version: ver, Error: err.Error()})
		return
	}
	reply(w, http.StatusOK, result{Version: ver, Message: msg})
}

func reply(w http.ResponseWriter, code int, res any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(res)
}
