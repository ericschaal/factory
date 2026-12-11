package board

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/ericschaal/factory/internal/pipeline"
)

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
