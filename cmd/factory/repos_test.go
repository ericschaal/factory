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
	_, err := cwdRepo(context.Background())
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
	bead := sought{"bead", "B-123", ""}
	goal := sought{"goal", "G-1", "'s brief"}
	several := "is in several registered repos (a, b); run it inside the one you mean"
	tests := []struct {
		name   string
		what   sought
		wd     string
		has    []*dispatch.Repo
		failed map[*dispatch.Repo]error // repos whose lookup errs
		want   *dispatch.Repo
		err    string // the whole message
	}{
		{"cwd repo has the bead", bead, "/src/a/sub", []*dispatch.Repo{a, b}, nil, a, ""},
		{"cwd repo lacks it, another has it", bead, "/src/a", []*dispatch.Repo{b}, nil, b, ""},
		{"no repo has it", bead, "/src/a", nil, nil, nil, "no registered repo has bead B-123"},
		{"cwd outside every repo", bead, "/elsewhere", []*dispatch.Repo{c}, nil, c, ""},
		{"sibling directory sharing a prefix is outside", bead, "/src/a..x", []*dispatch.Repo{a, b}, nil, nil, "bead B-123 " + several},
		{"subdirectory named like .. is inside", bead, "/src/a/..x", []*dispatch.Repo{a, b}, nil, a, ""},
		{"two other repos have it", bead, "/elsewhere", []*dispatch.Repo{a, b}, nil, nil, "bead B-123 " + several},
		{"cwd repo's bd fails, no other has it", bead, "/src/a", nil, map[*dispatch.Repo]error{a: errLocked}, nil, "looking for bead B-123 in repo a: database is locked"},
		{"first failure wins", bead, "/src/b", nil, map[*dispatch.Repo]error{a: errGone, b: errLocked}, nil, "looking for bead B-123 in repo b: database is locked"},
		{"cwd repo's bd fails, another has it", bead, "/src/a", []*dispatch.Repo{b}, map[*dispatch.Repo]error{a: errLocked}, b, ""},
		{"another repo's bd fails, cwd repo has it", bead, "/src/a", []*dispatch.Repo{a}, map[*dispatch.Repo]error{b: errLocked}, a, ""},
		{"no repo's brief has the goal", goal, "/src/a", nil, nil, nil, "no registered repo's brief has goal G-1"},
		{"a repo's brief fails to load", goal, "/src/a", nil, map[*dispatch.Repo]error{a: errLocked}, nil, "looking for goal G-1 in repo a: database is locked"},
		{"two repos' briefs have the goal", goal, "/elsewhere", []*dispatch.Repo{a, b}, nil, nil, "goal G-1 " + several},
		{"another repo's brief has the goal", goal, "/src/a", []*dispatch.Repo{b}, nil, b, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := findRepo(tt.wd, repos, tt.what, func(r *dispatch.Repo) (bool, error) {
				if err := tt.failed[r]; err != nil {
					return false, err
				}
				return slices.Contains(tt.has, r), nil
			})
			if got != tt.want {
				t.Errorf("findRepo = %v, want %v", got, tt.want)
			}
			if (err != nil) != (tt.err != "") || err != nil && err.Error() != tt.err {
				t.Errorf("findRepo error = %v, want %q", err, tt.err)
			}
		})
	}
}

func TestPickRepo(t *testing.T) {
	a := &dispatch.Repo{Name: "a", Path: "/src/a"}
	b := &dispatch.Repo{Name: "b", Path: "/src/b"}
	b2 := &dispatch.Repo{Name: "b", Path: "/work/b"}
	outer := &dispatch.Repo{Name: "outer", Path: "/nest"}
	inner := &dispatch.Repo{Name: "inner", Path: "/nest/in/"}
	repos := []*dispatch.Repo{a, b, b2, outer, inner}
	for _, c := range []struct {
		name, arg, wd string
		want          *dispatch.Repo
		err           string
	}{
		{"by name", "a", "/elsewhere", a, ""},
		{"the one you are in", "", "/src/a/sub", a, ""},
		{"inside one of two that share a name", "", "/work/b", b2, ""},
		{"inside a checkout nested in another, listed after it", "", "/nest/in/sub", inner, ""},
		{"in the outer checkout beside the nested one", "", "/nest/other", outer, ""},
		{"a name two checkouts share", "b", "/src/a", nil, `2 registered repos are called "b" (/src/b, /work/b)`},
		{"unknown name", "c", "/src/a", nil, `no registered repo "c"`},
		{"outside every repo", "", "/elsewhere", nil, `no registered repo ""`},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := pickRepo(repos, c.arg, c.wd)
			if got != c.want || (err == nil) != (c.err == "") || err != nil && !strings.Contains(err.Error(), c.err) {
				t.Errorf("got %v, %v; want %v, %q", got, err, c.want, c.err)
			}
		})
	}
}
