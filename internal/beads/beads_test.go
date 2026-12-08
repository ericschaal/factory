package beads

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestEditType runs Edit on a stand-in bd that records its arguments, one per
// line.
func TestEditType(t *testing.T) {
	cases := []struct {
		name     string
		typ      string
		wantType string // "" when no --type should be passed
	}{
		{name: "type set", typ: "epic", wantType: "epic"},
		{name: "type empty", typ: ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			bin, rec := filepath.Join(dir, "bd"), filepath.Join(dir, "args")
			if err := os.WriteFile(bin, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > '"+rec+"'\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			s := Spec{Title: "A bead", Type: c.typ, Parent: "t-p"}
			if err := (&Client{Bin: bin}).Edit(t.Context(), "eric", "t-x", s, nil); err != nil {
				t.Fatal(err)
			}
			out, err := os.ReadFile(rec)
			if err != nil {
				t.Fatal(err)
			}
			args := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
			i := slices.Index(args, "--type")
			switch {
			case c.wantType == "" && i >= 0:
				t.Errorf("Edit passed --type with type empty: %q", args)
			case c.wantType != "" && (i < 0 || i+1 >= len(args) || args[i+1] != c.wantType):
				t.Errorf("Edit args %q, want --type %s", args, c.wantType)
			}
		})
	}
}

// TestShowNotFound runs Show on a stand-in bd that replays recorded output.
// testdata/show-not-found.json is the stdout of `bd show <unknown id> --json`
// at bd v1.3.4, which exits 1.
func TestShowNotFound(t *testing.T) {
	notFound, err := filepath.Abs("testdata/show-not-found.json")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name     string
		script   string
		notFound bool
		wantErr  bool
	}{
		{name: "bd reports an unknown id", script: "cat '" + notFound + "'; echo 'Issue t-x not found' >&2; exit 1", notFound: true, wantErr: true},
		{name: "empty result", script: "echo '[]'", notFound: true, wantErr: true},
		{name: "bd fails otherwise", script: "echo 'database is locked' >&2; exit 1", wantErr: true},
		{name: "bd fails with other json", script: `echo '{"error": "database is locked"}'; exit 1`, wantErr: true},
		{name: "bead exists", script: `echo '[{"id": "t-x"}]'`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			bin := filepath.Join(t.TempDir(), "bd")
			if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+c.script+"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			b, err := (&Client{Bin: bin}).Show(t.Context(), "t-x")
			if (err != nil) != c.wantErr {
				t.Fatalf("Show = %v, %v; want error %v", b, err, c.wantErr)
			}
			if got := errors.Is(err, ErrNotFound); got != c.notFound {
				t.Errorf("Show error %v: errors.Is(ErrNotFound) = %v, want %v", err, got, c.notFound)
			}
		})
	}
}

// TestShowNotFoundRealBD checks the recorded output still matches the
// installed bd.
func TestShowNotFoundRealBD(t *testing.T) {
	for _, tool := range []string{"git", "bd"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " not on PATH")
		}
	}
	dir := t.TempDir()
	for _, args := range [][]string{{"git", "init", "-q"}, {"bd", "init", "--prefix", "t", "--quiet"}} {
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
	}
	t.Cleanup(func() {
		cmd := exec.Command("bd", "dolt", "stop")
		cmd.Dir = dir
		_ = cmd.Run() // best effort: the test is over
	})
	c := &Client{Dir: dir}
	if _, err := c.Show(t.Context(), "t-nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Show(unknown id) error = %v, want ErrNotFound", err)
	}
	id, err := c.Create(t.Context(), "eric", "A bead", "task", "2", "why", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Comment(t.Context(), id, "eric", "line one\nline two"); err != nil {
		t.Fatal(err)
	}
	if ns, err := c.Comments(t.Context(), id); err != nil || len(ns) != 1 || ns[0].Text != "line one\nline two" || ns[0].Author != "eric" {
		t.Errorf("Comments = %+v, %v", ns, err)
	}
}
