package main

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/dispatch"
)

func TestCwdRepoReportsAMissingWorkingDirectory(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PWD", "")
	if _, err := os.Getwd(); err == nil {
		t.Skip("os.Getwd succeeds in a deleted directory on this platform")
	}
	_, _, err := cwdRepo(context.Background())
	if err == nil || strings.Contains(err.Error(), "not in a git checkout") {
		t.Fatalf("cwdRepo in a deleted directory = %v, want the os.Getwd error", err)
	}
}

func TestFindRepo(t *testing.T) {
	a := &dispatch.Repo{Name: "a", Path: "/src/a"}
	b := &dispatch.Repo{Name: "b", Path: "/src/b"}
	c := &dispatch.Repo{Name: "c", Path: "/src/c"}
	repos := []*dispatch.Repo{a, b, c}
	errLocked := errors.New("database is locked")
	errGone := errors.New("bd: executable file not found")
	tests := []struct {
		name   string
		wd     string
		has    []*dispatch.Repo
		failed map[*dispatch.Repo]error // repos whose lookup errs
		want   *dispatch.Repo
		err    string
	}{
		{"cwd repo has the bead", "/src/a/sub", []*dispatch.Repo{a, b}, nil, a, ""},
		{"cwd repo lacks it, another has it", "/src/a", []*dispatch.Repo{b}, nil, b, ""},
		{"no repo has it", "/src/a", nil, nil, nil, "no registered repo has bead B-123"},
		{"cwd outside every repo", "/elsewhere", []*dispatch.Repo{c}, nil, c, ""},
		{"sibling directory sharing a prefix is outside", "/src/a..x", []*dispatch.Repo{a, b}, nil, nil, "a, b"},
		{"subdirectory named like .. is inside", "/src/a/..x", []*dispatch.Repo{a, b}, nil, a, ""},
		{"two other repos have it", "/elsewhere", []*dispatch.Repo{a, b}, nil, nil, "a, b"},
		{"cwd repo's bd fails, no other has it", "/src/a", nil, map[*dispatch.Repo]error{a: errLocked}, nil, "repo a: database is locked"},
		{"first failure wins", "/src/b", nil, map[*dispatch.Repo]error{a: errGone, b: errLocked}, nil, "repo b: database is locked"},
		{"cwd repo's bd fails, another has it", "/src/a", []*dispatch.Repo{b}, map[*dispatch.Repo]error{a: errLocked}, b, ""},
		{"another repo's bd fails, cwd repo has it", "/src/a", []*dispatch.Repo{a}, map[*dispatch.Repo]error{b: errLocked}, a, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := findRepo(tt.wd, repos, "B-123", func(r *dispatch.Repo) (bool, error) {
				if err := tt.failed[r]; err != nil {
					return false, err
				}
				return slices.Contains(tt.has, r), nil
			})
			if got != tt.want {
				t.Errorf("findRepo = %v, want %v", got, tt.want)
			}
			if (err != nil) != (tt.err != "") || err != nil && !strings.Contains(err.Error(), tt.err) {
				t.Errorf("findRepo error = %v, want one containing %q", err, tt.err)
			}
		})
	}
}
