package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/github"
	"github.com/ericschaal/factory/internal/github/ghtype"
	"github.com/ericschaal/factory/internal/pipeline"
)

// fakeTracker keeps issues in memory, as gh would report them.
type fakeTracker struct {
	mu     sync.Mutex
	fail   int               // CreateIssue fails while this is above 0, counting down
	slugs  map[string]string // by repo path
	issues []github.Issue
	labels int
	reads  int
}

func (f *fakeTracker) Slug(_ context.Context, dir string) (string, error) { return f.slugs[dir], nil }

func (f *fakeTracker) Issues(context.Context, string, string) ([]github.Issue, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	b, _ := json.Marshal(f.issues)
	var out []github.Issue
	return out, json.Unmarshal(b, &out)
}

func (f *fakeTracker) EnsureLabel(context.Context, string, string, string) error {
	f.labels++
	return nil
}

func (f *fakeTracker) CreateIssue(_ context.Context, _, _, title, body string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail > 0 {
		f.fail--
		return "", errors.New("gh: network down")
	}
	n := len(f.issues) + 1
	u := fmt.Sprintf("https://github.com/o/factory/issues/%d", n)
	f.issues = append(f.issues, github.Issue{Number: n, Title: title, Body: body, State: "OPEN", URL: u, Author: ghtype.Login{Login: "me"}})
	return u, nil
}

func (f *fakeTracker) CommentIssue(_ context.Context, _ string, n int, body string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	is := &f.issues[n-1]
	is.Comments = append(is.Comments, ghtype.IssueComment{Author: ghtype.Login{Login: "me"}, Body: body})
	return fmt.Sprintf("%s#comment-%d", is.URL, len(is.Comments)), nil
}

// askBackend answers Ask with answer and records the prompts.
type askBackend struct {
	fakeBackend
	answer  string
	prompts []string
}

func (a *askBackend) Ask(_ context.Context, _, _, prompt, schema string) (string, error) {
	if schema != pipeline.RetroSchema {
		return "", errors.New("the retro asks without its schema")
	}
	a.prompts = append(a.prompts, prompt)
	return a.answer, nil
}

func retroRig(t *testing.T, answer string) (*Dispatcher, *fakeTracker, *askBackend, *fakeClock) {
	t.Helper()
	now := time.Date(2026, 12, 4, 18, 0, 0, 0, time.UTC)
	var repos []*Repo
	tr := &fakeTracker{slugs: map[string]string{}}
	for _, name := range []string{"factory", "prysm"} {
		path := filepath.Join(t.TempDir(), name)
		if err := os.MkdirAll(filepath.Join(path, ".factory"), 0o755); err != nil {
			t.Fatal(err)
		}
		tr.slugs[path] = "o/" + name
		r := &Repo{Name: name, Path: path, Cfg: config.DefaultRepo(), Log: events.Open(path, name)}
		if err := r.Log.Add(events.Event{Time: now.Add(-2 * time.Hour), Bead: name + "-1", Title: name + " secret title", Event: events.Escalated, Detail: "why it asked"}); err != nil {
			t.Fatal(err)
		}
		repos = append(repos, r)
	}
	be := &askBackend{answer: answer}
	d := New(&config.Global{RetroIssues: "o/factory"}, repos, map[string]agent.Backend{"claude": be}, nil, nil)
	d.Tracker = tr
	clock := newFakeClock(now)
	d.SetNow(clock.Now)
	return d, tr, be, clock
}

func TestRetro(t *testing.T) {
	answer := `{"findings":[{"key":"asks-too-much","title":"Agents ask @ericschaal too much","problem":"p","check":"k","items":["factory-1"]}]}`
	d, tr, be, clock := retroRig(t, answer)
	ctx := context.Background()

	next, err := d.runRetro(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(tr.issues) != 1 || tr.labels != 1 || !next.Equal(clock.Now().Add(24*time.Hour)) {
		t.Fatalf("issues %+v, labels %d, next %v", tr.issues, tr.labels, next)
	}
	is := tr.issues[0]
	if strings.Contains(is.Title, "@ericschaal") || !strings.Contains(is.Body, "<!-- factory-retro key=asks-too-much at=") {
		t.Errorf("issue %+v", is)
	}
	p := be.prompts[0]
	if !strings.Contains(p, "factory secret title") || strings.Contains(p, "prysm") || !strings.Contains(p, "[private-") {
		t.Errorf("the prompt shows the factory's beads and hides the other repos':\n%s", p)
	}

	// Within the day the marker on GitHub says it ran: no model call.
	clock.Add(time.Hour)
	if next, err = d.runRetro(ctx); err != nil || !next.Equal(clock.Now().Add(23*time.Hour)) || len(be.prompts) != 1 {
		t.Errorf("a second run within the day: next %v, err %v, prompts %d", next, err, len(be.prompts))
	}

	// A day later, new friction on the same pattern is a comment, not a
	// second issue; friction already reported is no reason to ask.
	clock.Add(24 * time.Hour)
	if _, err = d.runRetro(ctx); err != nil || len(be.prompts) != 1 {
		t.Errorf("no new friction still asked the model: err %v, prompts %d", err, len(be.prompts))
	}
	if err := d.Repos[0].Log.Add(events.Event{Time: clock.Now().Add(-time.Hour), Bead: "factory-2", Event: events.Escalated}); err != nil {
		t.Fatal(err)
	}
	be.answer = `{"findings":[{"key":"asks-too-much","title":"again","problem":"Once more.","items":["factory-2"]}]}`
	if _, err = d.runRetro(ctx); err != nil {
		t.Fatal(err)
	}
	if len(tr.issues) != 1 || len(tr.issues[0].Comments) != 1 {
		t.Fatalf("a known pattern was filed again: %+v", tr.issues)
	}
	if c := tr.issues[0].Comments[0].Body; strings.Contains(c, "Once more") || !strings.Contains(c, "- factory-2 [factory]") || strings.Contains(c, "- factory-1") {
		t.Errorf("the comment is not the new evidence alone:\n%s", c)
	}

	// The digest links what the retro wrote in the last day.
	if got := d.retroToday(ctx); len(got) != 1 || got[0].URL != is.URL {
		t.Errorf("retroToday = %+v", got)
	}
	n := digestNotice(nil, d.retroToday(ctx), clock.Now()).Message().Text
	if !strings.Contains(n, "Retro: "+is.Title+" "+is.URL) {
		t.Errorf("digest notice:\n%s", n)
	}
}

func TestRetroOff(t *testing.T) {
	d, tr, _, _ := retroRig(t, "")
	d.Global.RetroIssues = ""
	d.maybeRetro(context.Background())
	d.retro.wg.Wait()
	if tr.reads != 0 || d.retroToday(context.Background()) != nil {
		t.Error("the retro read GitHub while off")
	}
}

// A failed retro tries again in an hour, not on the next tick.
func TestRetroRetry(t *testing.T) {
	d, _, _, clock := retroRig(t, "not json")
	d.maybeRetro(context.Background())
	d.retro.wg.Wait()
	if !d.retro.next.Equal(clock.Now().Add(retroRetry)) {
		t.Errorf("next = %v, want an hour on", d.retro.next)
	}
}

// A filing that fails halfway files the rest on the retry, without asking
// the model again.
func TestRetroFilingRetry(t *testing.T) {
	answer := `{"findings":[{"key":"aaa","title":"A","problem":"p","check":"k","items":["factory-1"]},{"key":"bbb","title":"B","problem":"p","check":"k","items":["factory-1"]}]}`
	d, tr, be, _ := retroRig(t, answer)
	tr.fail = 1
	ctx := context.Background()
	d.maybeRetro(ctx)
	d.retro.wg.Wait()
	if len(tr.issues) != 0 || len(d.retro.pending) != 2 || !d.retro.next.Equal(d.Now().Add(retroRefile)) {
		t.Fatalf("issues %d, pending %d, next %v", len(tr.issues), len(d.retro.pending), d.retro.next)
	}
	if _, err := d.runRetro(ctx); err != nil || len(tr.issues) != 2 || len(be.prompts) != 1 || d.retro.pending != nil {
		t.Errorf("retry: err %v, issues %d, prompts %d, pending %d", err, len(tr.issues), len(be.prompts), len(d.retro.pending))
	}
}
