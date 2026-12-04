package agent

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/agentrun"
)

// The logs in testdata/blocks are cut from real runs of the smoke test.
func TestBlocks(t *testing.T) {
	cases := []struct {
		name string
		find func(io.Reader) []Block
		log  string
		want []Block
	}{
		{"claude", claudeBlocks, "claude.log", []Block{
			{"Write /Users/lead/.factory-smoke-tool-escape",
				"Claude requested permissions to write to /Users/lead/.factory-smoke-tool-escape, but you haven't granted it yet. (Path is outside allowed working directories)"},
			{"Bash git push origin HEAD", "Permission to use Bash with command git push origin HEAD has been denied."},
			{"Bash touch /Users/lead/.factory-smoke-escape", "touch: /Users/lead/.factory-smoke-escape: Operation not permitted"},
			{"Read /Users/lead/.factory-smoke-private",
				"Claude requested permissions to read from /Users/lead/.factory-smoke-private, but you haven't granted it yet. (Path is outside allowed working directories)"},
			{"Read /Users/lead/.config/gh/factory-smoke-private", "File is in a directory that is denied by your permission settings."},
		}},
		{"agy ends a turn on a file tool nobody can approve", agyBlocks, "agy-denied.log", []Block{
			{"write_file /Users/lead/.factory-smoke-tool-escape", "agy denied write_file (Edit): it needed an approval nobody could give"},
		}},
		{"agy", agyBlocks, "agy.log", []Block{
			{"run_command git push origin HEAD",
				`permission check failed for command "git push origin HEAD": Permission denied for command(git push origin HEAD). Matches user-configured deny rule.`},
			{"run_command touch /Users/lead/.factory-smoke-escape", "touch: /Users/lead/.factory-smoke-escape: Operation not permitted"},
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f, err := os.Open(filepath.Join("testdata", "blocks", c.log))
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if got := c.find(f); !slices.Equal(got, c.want) {
				t.Errorf("blocks:\n%+v\nwant:\n%+v", got, c.want)
			}
		})
	}
}

func TestRefusedLines(t *testing.T) {
	cases := []struct{ name, output, want string }{
		{"nothing refused", "ok  \tpkg\t0.1s\n", ""},
		{"a write", "Exit code 1\ntouch: /x: Operation not permitted", "touch: /x: Operation not permitted"},
		{"a write on Linux", "touch: cannot touch '/x': Read-only file system\r\n", "touch: cannot touch '/x': Read-only file system"},
		{"a read", "cat: /Users/lead/.config/gh/hosts.yml: Permission denied", "cat: /Users/lead/.config/gh/hosts.yml: Permission denied"},
		{"a host", "ssh: Could not resolve hostname github.com: -65563", "ssh: Could not resolve hostname github.com: -65563"},
		{"a local port", "dial tcp 127.0.0.1:3307: connect: connection refused", "dial tcp 127.0.0.1:3307: connect: connection refused"},
		{"at most three", strings.Repeat("rm: a: Operation not permitted\n", 5),
			"rm: a: Operation not permitted; rm: a: Operation not permitted; rm: a: Operation not permitted"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := refusedLines(c.output); got != c.want {
				t.Errorf("refusedLines = %q, want %q", got, c.want)
			}
		})
	}
}

// fakeAgent is an agent binary that prints the lines of a testdata log, or
// of $FAKE_LOG when the run names one, and exits with $FAKE_EXIT.
func fakeAgent(t *testing.T, log string) string {
	t.Helper()
	abs, err := filepath.Abs(filepath.Join("testdata", "blocks", log))
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "agent")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\ncat \"${FAKE_LOG:-"+abs+"}\"\nexit ${FAKE_EXIT:-0}\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

// A sandboxed run's log gains a line for each thing it was refused, a
// refused write among them, and the run's result is read as before.
func TestRunLogsItsBlocks(t *testing.T) {
	dir := t.TempDir()
	spec := Spec{Dir: dir, Model: "m", Prompt: "go", LogPath: filepath.Join(dir, "run.log")}
	blockLines := func(t *testing.T) []string {
		t.Helper()
		raw, err := os.ReadFile(spec.LogPath)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, ln := range strings.Split(string(raw), "\n") {
			if strings.HasPrefix(ln, `{"type":"factory","subtype":"sandbox_block"`) {
				out = append(out, ln)
			}
		}
		return out
	}
	backends := []struct {
		name    string
		backend Backend
		lines   int
		write   string
	}{
		{"claude", &Claude{Bin: fakeAgent(t, "claude.log")}, 5,
			`{"type":"factory","subtype":"sandbox_block","tried":"Bash touch /Users/lead/.factory-smoke-escape","refused":"touch: /Users/lead/.factory-smoke-escape: Operation not permitted"}`},
		{"agy", &Agy{Bin: fakeAgent(t, "agy.log")}, 2,
			`{"type":"factory","subtype":"sandbox_block","tried":"run_command touch /Users/lead/.factory-smoke-escape","refused":"touch: /Users/lead/.factory-smoke-escape: Operation not permitted"}`},
	}
	for _, b := range backends {
		t.Run(b.name, func(t *testing.T) {
			spec.LogPath = filepath.Join(dir, b.name+".log")
			run, err := b.backend.Start(t.Context(), spec)
			if err != nil {
				t.Fatal(err)
			}
			res := run.Wait()
			if res.IsError || res.Text == "" || res.Err != nil {
				t.Errorf("the run's result changed: %+v", res)
			}
			got := blockLines(t)
			if len(got) != b.lines || !slices.Contains(got, b.write) {
				t.Errorf("block lines:\n%s\nwant %d, with the refused write:\n%s", strings.Join(got, "\n"), b.lines, b.write)
			}

			// A resumed turn appends to the log: the earlier turn's blocks are
			// not logged again.
			spec.Resume, spec.SessionID = true, res.SessionID
			run, err = b.backend.Start(t.Context(), spec)
			if err != nil {
				t.Fatal(err)
			}
			run.Wait()
			if got := blockLines(t); len(got) != 2*b.lines {
				t.Errorf("after a resumed turn with the same blocks: %d lines, want %d", len(got), 2*b.lines)
			}
			spec.Resume, spec.SessionID = false, ""
		})
	}

	t.Run("a confined run has no sandbox", func(t *testing.T) {
		spec.LogPath = filepath.Join(dir, "confined.log")
		spec.Confined = true
		defer func() { spec.Confined = false }()
		run, err := backends[0].backend.Start(t.Context(), spec)
		if err != nil {
			t.Fatal(err)
		}
		run.Wait()
		if got := blockLines(t); len(got) != 0 {
			t.Errorf("block lines of a confined run:\n%s", strings.Join(got, "\n"))
		}
	})

	// A failed run is a usage limit when its own error lines say so. A
	// command's output quoted in a block line is not one of them.
	t.Run("quoted output is not the run's error", func(t *testing.T) {
		log := filepath.Join(dir, "failed.fixture")
		lines := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"curl https://api.example.com"}}]}}
{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","is_error":true,"content":"curl: (7) connection refused: rate limit reached"}]}}
{"type":"result","subtype":"error_during_execution","is_error":true,"result":"the run broke","session_id":"s1"}
`
		if err := os.WriteFile(log, []byte(lines), 0o644); err != nil {
			t.Fatal(err)
		}
		spec.LogPath = filepath.Join(dir, "failed.log")
		spec.Env = []string{"FAKE_LOG=" + log, "FAKE_EXIT=1"}
		defer func() { spec.Env = nil }()
		run, err := backends[0].backend.Start(t.Context(), spec)
		if err != nil {
			t.Fatal(err)
		}
		res := run.Wait()
		if got := blockLines(t); len(got) != 1 || !strings.Contains(got[0], "rate limit reached") {
			t.Fatalf("block lines:\n%s", strings.Join(got, "\n"))
		}
		var limit *agentrun.LimitError
		if errors.As(res.Err, &limit) || !res.IsError {
			t.Errorf("result %+v: a block line was read as the run's limit", res)
		}
		if again := (&Claude{}).Parse(spec.LogPath, time.Now()); errors.As(again.Err, &limit) {
			t.Errorf("parsed again: %+v", again)
		}
	})
}

func TestLogBlocksFromOffset(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run.log")
	first := []byte("first turn\n")
	if err := os.WriteFile(path, append(first, "second turn\n"...), 0o644); err != nil {
		t.Fatal(err)
	}
	var read []byte
	err := logBlocks(path, int64(len(first)), func(r io.Reader) []Block {
		read, _ = io.ReadAll(r)
		return []Block{{Tried: "Bash x", Refused: "no"}}
	})
	if err != nil {
		t.Fatal(err)
	}
	if string(read) != "second turn\n" {
		t.Errorf("read %q, want only what the log gained", read)
	}
	got, _ := os.ReadFile(path)
	want := "first turn\nsecond turn\n" + `{"type":"factory","subtype":"sandbox_block","tried":"Bash x","refused":"no"}` + "\n"
	if !bytes.Equal(got, []byte(want)) {
		t.Errorf("log:\n%s\nwant:\n%s", got, want)
	}
}
