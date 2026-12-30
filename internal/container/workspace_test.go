package container

import (
	"strings"
	"testing"
)

func TestNoCommits(t *testing.T) {
	sha := strings.Repeat("ab", 20)
	for name, c := range map[string]struct {
		in   string
		want string
		ok   bool
	}{
		"no commits":   {in: "no commits " + sha + "\n", want: sha, ok: true},
		"a bundle":     {in: "# v2 git bundle\n" + sha + " refs/heads/b\n"},
		"no newline":   {in: "no commits " + sha},
		"not a commit": {in: "no commits HEAD\n"},
		"more after":   {in: "no commits " + sha + "\nx\n"},
		"empty":        {in: ""},
	} {
		t.Run(name, func(t *testing.T) {
			at, ok := NoCommits([]byte(c.in))
			if at != c.want || ok != c.ok {
				t.Errorf("NoCommits(%q) = %q, %v; want %q, %v", c.in, at, ok, c.want, c.ok)
			}
		})
	}
}

func TestParseClone(t *testing.T) {
	for name, c := range map[string]struct {
		in        string
		made, err bool
	}{
		"made":      {in: "made\n", made: true},
		"kept":      {in: "kept\n"},
		"empty":     {in: "", err: true},
		"two lines": {in: "kept\nmade\n", err: true},
	} {
		t.Run(name, func(t *testing.T) {
			made, err := ParseClone([]byte(c.in))
			if (err != nil) != c.err || made != c.made {
				t.Errorf("ParseClone(%q) = %v, %v", c.in, made, err)
			}
		})
	}
}

func TestParseMerge(t *testing.T) {
	for name, c := range map[string]struct {
		in, want string
		err      bool
	}{
		"clean":     {in: "clean\n", want: MergeClean},
		"conflicts": {in: "conflicts\n", want: MergeConflicts},
		"uptodate":  {in: "uptodate\n", want: MergeUpToDate},
		"two lines": {in: "clean\nconflicts\n", err: true},
		"empty":     {in: "", err: true},
		"other":     {in: "Merge made by the 'ort' strategy.\n", err: true},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := ParseMerge([]byte(c.in))
			if (err != nil) != c.err || got != c.want {
				t.Errorf("ParseMerge(%q) = %q, %v", c.in, got, err)
			}
		})
	}
}

func TestParseClean(t *testing.T) {
	for name, c := range map[string]struct {
		in   string
		want bool
		err  bool
	}{
		"clean":      {in: "true\n", want: true},
		"dirty":      {in: "false\n"},
		"no newline": {in: "true", err: true},
		"extra":      {in: "true\nfalse\n", err: true},
		"git error":  {in: "fatal: not a git repository\n", err: true},
		"empty":      {in: "", err: true},
		"json":       {in: `{"clean":true}`, err: true},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := ParseClean([]byte(c.in))
			if (err != nil) != c.err || got != c.want {
				t.Errorf("ParseClean(%q) = %v, %v", c.in, got, err)
			}
		})
	}
}
