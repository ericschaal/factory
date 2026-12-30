package board

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ericschaal/factory/internal/pipeline"
)

// snapshot is an immutable board publication.
type snapshot struct {
	version uint64
	settled bool
	body    func() ([]byte, error)
	shown   []json.RawMessage
	repos   []RepoBeads
	encoded []json.RawMessage // cached JSON for repos, including on an error board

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
	s.started = version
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

// seen returns the board's last read of a bead and its repo version.
func (s *Server) seen(repo, id string) (*pipeline.BoardBead, uint64) {
	snap, _ := s.current()
	if snap == nil {
		return nil, 0
	}
	for _, r := range snap.repos {
		if r.Name != repo {
			continue
		}
		for i := range r.Beads {
			if r.Beads[i].ID == id {
				b := r.Beads[i]
				return &b, r.Read
			}
		}
		break
	}
	return nil, 0
}

// current is the snapshot, nil before the first, and a channel closed when
// the next one is stored.
func (s *Server) current() (*snapshot, <-chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snap, s.stored
}

func (s *Server) stamps() string {
	var b strings.Builder
	for _, n := range s.names {
		b.WriteString(n + "=" + s.repos[n].Stamp() + "\n")
	}
	return b.String()
}
