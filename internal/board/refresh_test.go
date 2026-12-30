package board

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/pipeline"
)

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
