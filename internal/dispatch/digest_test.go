package dispatch

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/events"
)

type digestAskBackend struct {
	fakeBackend
	answer string
}

func (a *digestAskBackend) Ask(context.Context, string, string, string, string) (string, error) {
	return a.answer, nil
}

func TestWriteDigestBeadsError(t *testing.T) {
	now := time.Date(2026, 12, 4, 18, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	repoDir := filepath.Join(dir, "demo")
	if err := os.MkdirAll(filepath.Join(repoDir, ".factory"), 0o755); err != nil {
		t.Fatal(err)
	}
	stub := filepath.Join(dir, "bd-fail")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\necho 'bd: db locked' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	log := events.Open(repoDir, "demo")
	for _, ev := range []events.Event{
		{Time: now.Add(-2 * time.Hour), Bead: "d-1", Title: "Fix bug", Event: events.RunStarted, Run: "r1", Detail: "implement-bead new"},
		{Time: now.Add(-time.Hour), Bead: "d-1", Title: "Fix bug", Event: events.BeadClosed},
		{Time: now.Add(-30 * time.Minute), Bead: "d-2", Title: "Hard task", Event: events.HandedUp},
	} {
		if err := log.Add(ev); err != nil {
			t.Fatal(err)
		}
	}

	r := &Repo{
		Name: "demo",
		Path: repoDir,
		Cfg:  config.DefaultRepo(),
		BD:   &beads.Client{Dir: repoDir, Bin: stub},
		Log:  log,
	}
	var out bytes.Buffer
	be := &digestAskBackend{answer: "## Shipped\nMerged PR #7.\n\n## In flight\nNone."}
	d := New(&config.Global{}, []*Repo{r}, map[string]agent.Backend{"claude": be}, nil, &out)
	d.Now = func() time.Time { return now }

	dg := d.writeDigest(context.Background(), r, now.Local())
	if dg == nil {
		t.Fatalf("writeDigest returned nil; log:\n%s", out.String())
	}
	if !strings.Contains(dg.BeadsErr, "bd: db locked") {
		t.Errorf("BeadsErr = %q, want bd: db locked", dg.BeadsErr)
	}
	if dg.Closed != 1 || dg.Runs != 1 || dg.HandUps != 1 {
		t.Errorf("counts = closed:%d runs:%d handups:%d, want 1 1 1", dg.Closed, dg.Runs, dg.HandUps)
	}
	if !strings.Contains(out.String(), "demo digest:") || !strings.Contains(out.String(), "bd: db locked") {
		t.Errorf("log lacks digest beads error:\n%s", out.String())
	}

	raw, err := os.ReadFile(DigestPath(r, now.Local()))
	if err != nil {
		t.Fatalf("digest file not written: %v", err)
	}
	body := string(raw)
	for _, want := range []string{
		"## Shipped\nMerged PR #7.",
		"## Waiting on Eric\nCould not read the beads: bd: db locked",
		"## Stuck\nCould not read the beads: bd: db locked",
		"## In flight\nNone.",
		"- Beads closed: 1",
		"- Runs: 1",
		"- Hand-ups to the advanced models: 1 (open beads on them: unknown)",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("digest file lacks %q:\n%s", want, body)
		}
	}
	notice := digestNotice([]repoDigest{{r.Name, *dg}}, nil, now).Message().Text
	if !strings.Contains(notice, "demo: 1 closed, could not read beads") {
		t.Errorf("digest notice:\n%s", notice)
	}
}
