package container

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestCapWriter(t *testing.T) {
	for name, c := range map[string]struct {
		writes   []string
		left     int64
		want     string
		wantOver bool
	}{
		"under":   {writes: []string{"ab", "cd"}, left: 5, want: "abcd"},
		"exactly": {writes: []string{"ab", "cd"}, left: 4, want: "abcd"},
		"over":    {writes: []string{"ab", "cdef", "gh"}, left: 3, want: "abc", wantOver: true},
		"zero":    {writes: []string{"a"}, left: 0, want: "", wantOver: true},
		"none":    {left: 0, want: ""},
	} {
		t.Run(name, func(t *testing.T) {
			var b bytes.Buffer
			w := &capWriter{w: &b, left: c.left}
			for _, s := range c.writes {
				if n, err := w.Write([]byte(s)); n != len(s) || err != nil {
					t.Fatalf("Write(%q) = %d, %v", s, n, err)
				}
			}
			if b.String() != c.want || w.over != c.wantOver {
				t.Errorf("wrote %q over=%v, want %q over=%v", b.String(), w.over, c.want, c.wantOver)
			}
		})
	}
}

// TestOutputCaps runs a stand-in for docker that prints as many bytes to
// stdout and stderr as it is told.
func TestOutputCaps(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "docker")
	script := "#!/bin/sh\n[ \"$1\" -gt 0 ] && head -c \"$1\" /dev/zero\n[ \"$2\" -gt 0 ] && head -c \"$2\" /dev/zero >&2\nexit 0\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	d := Docker{Bin: bin}
	n := func(i int) string { return strconv.Itoa(i) }
	for name, c := range map[string]struct {
		stdout, stderr int
		err            bool
	}{
		"small":         {stdout: 10, stderr: 10},
		"stdout at cap": {stdout: MaxOutput},
		"stdout over":   {stdout: MaxOutput + 1, err: true},
		"stderr over":   {stdout: 1, stderr: MaxOutput + 1, err: true},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := d.Output(context.Background(), n(c.stdout), n(c.stderr))
			if (err != nil) != c.err {
				t.Fatalf("err = %v, want error %v", err, c.err)
			}
			if err != nil && !strings.Contains(err.Error(), "past its cap") {
				t.Errorf("err = %v", err)
			}
			if len(out) > MaxOutput {
				t.Errorf("returned %d bytes, past the cap", len(out))
			}
		})
	}
	file := filepath.Join(t.TempDir(), "out")
	if err := d.OutputFile(context.Background(), file, "1", strconv.Itoa(MaxOutput+1)); err == nil {
		t.Error("OutputFile: stderr past the cap is no error")
	}
	if _, err := os.Stat(file); err == nil {
		t.Error("OutputFile left its file after failing")
	}
}
