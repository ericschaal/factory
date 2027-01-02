package pipeline

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

func TestDependencyFile(t *testing.T) {
	for _, file := range []string{
		"mise.lock", "Gemfile.lock", "apps/site/package.json", "package-lock.json", "pnpm-lock.yaml",
		"yarn.lock", "bun.lockb", ".ruby-version", "ios/Podfile.lock", "fastlane/Gemfile",
		"Cargo.lock", "rust/Cargo.toml", "go.sum", "go.work.sum", "go.mod", "Package.resolved",
		"android/app/build.gradle.kts", "gradle.lockfile", "android/gradle/wrapper/gradle-wrapper.properties",
	} {
		if !DependencyFile(file) {
			t.Errorf("ignored dependency %q", file)
		}
	}
	for _, file := range []string{"app.ts", "img/icon.png", "clock.yaml", "README.md", "plugins/SceneDelegate.swift"} {
		if DependencyFile(file) {
			t.Errorf("unrelated file %q", file)
		}
	}
}

func TestTemplateCleanup(t *testing.T) {
	first, second := strings.Repeat("a", 64), strings.Repeat("b", 64)
	prefix := "factory-cache-" + first + "-"
	current := prefix + second
	for _, tt := range []struct {
		name            string
		running, remove bool
	}{
		{prefix + first, false, true},
		{prefix + first, true, false},
		{current, false, false},
		{prefix + strings.Repeat("x", 64), false, false},
		{"factory-cache-" + second + "-" + first, false, false},
		{"factory-ios-26", false, false},
	} {
		if got := SupersededTemplate(tt.name, prefix, current, tt.running); got != tt.remove {
			t.Errorf("remove %q (running %v) = %v", tt.name, tt.running, got)
		}
	}
	if !TemplateBuild("build."+first+"-"+second) || TemplateBuild("build.bead.issue") || TemplateBuild("build."+first) {
		t.Fatal("only temporary image builds may be discarded")
	}
}

func TestLeftoverBranches(t *testing.T) {
	cases := []struct {
		name, branch string
		status       map[string]string // nil: the bead cannot be read
		want         []string
	}{
		{"closed", "bead/b-1", map[string]string{"b-1": "closed"}, []string{"b-1"}},
		{"open", "bead/b-1", map[string]string{"b-1": "open"}, nil},
		{"in progress", "bead/b-1", map[string]string{"b-1": "in_progress"}, nil},
		{"blocked", "bead/b-1", map[string]string{"b-1": "blocked"}, nil},
		{"bead cannot be read", "bead/b-1", nil, nil},
		{"another bead closed", "bead/b-1", map[string]string{"b-2": "closed"}, nil},
		{"not a bead branch", "b-1", map[string]string{"b-1": "closed"}, nil},
		{"other prefix", "feature/b-1", map[string]string{"b-1": "closed"}, nil},
		{"bare prefix", "bead/", map[string]string{"": "closed"}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := LeftoverBranches([]string{c.branch}, c.status)
			if !slices.Equal(got, c.want) {
				t.Errorf("LeftoverBranches(%q, %v) = %v, want %v", c.branch, c.status, got, c.want)
			}
		})
	}
}

func TestDecideReuse(t *testing.T) {
	for name, c := range map[string]struct {
		f    WorkspaceFacts
		want Reuse
	}{
		"none":                     {f: WorkspaceFacts{}, want: ReuseNew},
		"no remote branch":         {f: WorkspaceFacts{Exists: true}, want: ReuseKeep},
		"has origin's commits":     {f: WorkspaceFacts{Exists: true, RemoteHas: true, RemoteIn: true}, want: ReuseKeep},
		"behind, clean":            {f: WorkspaceFacts{Exists: true, RemoteHas: true, HeadIn: true, Clean: true}, want: ReuseForward},
		"behind, uncommitted work": {f: WorkspaceFacts{Exists: true, RemoteHas: true, HeadIn: true}, want: ReuseRefuse},
		"diverged":                 {f: WorkspaceFacts{Exists: true, RemoteHas: true, Clean: true}, want: ReuseRefuse},
	} {
		t.Run(name, func(t *testing.T) {
			if got := DecideReuse(c.f); got != c.want {
				t.Errorf("DecideReuse(%+v) = %d, want %d", c.f, got, c.want)
			}
		})
	}
	if r := (WorkspaceFacts{HeadIn: true}).Refusal("b"); !strings.Contains(r, "uncommitted") {
		t.Errorf("refusal for uncommitted work: %s", r)
	}
	if r := (WorkspaceFacts{}).Refusal("b"); !strings.Contains(r, "diverged") {
		t.Errorf("refusal for a diverged branch: %s", r)
	}
}

func TestNoCommitsHead(t *testing.T) {
	base, behind := strings.Repeat("ab", 20), strings.Repeat("cd", 20)
	for name, c := range map[string]struct {
		at   string
		want string
		err  bool
	}{
		"at the base":     {at: base, want: base},
		"moved back":      {at: behind, err: true},
		"reported empty":  {at: "", err: true},
		"reported a name": {at: "HEAD", err: true},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := NoCommitsHead("bead/x", base, c.at)
			if got != c.want || (err != nil) != c.err {
				t.Errorf("NoCommitsHead(%q) = %q, %v", c.at, got, err)
			}
		})
	}
}

func TestLeftoverWorkspaces(t *testing.T) {
	status := map[string]string{"c": "closed", "o": "open", "p": "in_progress", "b": "blocked"}
	for name, c := range map[string]struct {
		beads, want []string
	}{
		"closed goes":           {beads: []string{"c"}, want: []string{"c"}},
		"open, at work or held": {beads: []string{"o", "p", "b"}},
		"unread is kept":        {beads: []string{"x"}},
		"mixed":                 {beads: []string{"o", "c", "x"}, want: []string{"c"}},
	} {
		t.Run(name, func(t *testing.T) {
			if got := LeftoverWorkspaces(c.beads, status); !slices.Equal(got, c.want) {
				t.Errorf("LeftoverWorkspaces(%v) = %v, want %v", c.beads, got, c.want)
			}
		})
	}
}

func TestWorkspacesToSweep(t *testing.T) {
	for name, c := range map[string]struct {
		owned, prefixes, want []string
	}{
		"repo order then owned order": {
			owned:    []string{"a.review.1", "my.app.review.2", "a.probe.agy", "my.app.refine"},
			prefixes: []string{"my.app.", "a."},
			want:     []string{"my.app.review.2", "my.app.refine", "a.review.1", "a.probe.agy"},
		},
		"bare kind prefixes": {
			owned:    []string{"r.review.", "r.probe.", "r.review", "r.probe"},
			prefixes: []string{"r."},
			want:     []string{"r.review.", "r.probe."},
		},
		"exact planning ID": {
			owned:    []string{"r.refine.x", "r.refine", "r.refined"},
			prefixes: []string{"r."},
			want:     []string{"r.refine"},
		},
		"bead and live session": {
			owned:    []string{"r.bead.b-1", "r.plan"},
			prefixes: []string{"r."},
		},
		"unregistered repo": {
			owned:    []string{"old.review.1", "old.probe.agy", "old.refine"},
			prefixes: []string{"r."},
		},
		"matches both repo prefixes": {
			owned:    []string{"r.review.refine"},
			prefixes: []string{"r.", "r.review."},
			want:     []string{"r.review.refine", "r.review.refine"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			if got := WorkspacesToSweep(c.owned, c.prefixes); !slices.Equal(got, c.want) {
				t.Errorf("WorkspacesToSweep(%v, %v) = %v, want %v", c.owned, c.prefixes, got, c.want)
			}
		})
	}
}

func TestUnregisteredWorkspaces(t *testing.T) {
	const home = "/h"
	registered := []string{"factory.", "my.app."}
	for name, c := range map[string]struct {
		ids, want []string
		others    map[string]string // ids with a label other than home's: "" for none
	}{
		"a registered repo's are kept": {ids: []string{"factory.bead.f-1", "factory.review.f-1", "factory.refine", "my.app.bead.m-2.1"}},
		"a gone repo's are named":      {ids: []string{"old.bead.o-1", "old.review.o-1.3", "old.probe.claude", "old.refine"}, want: []string{"old.bead.o-1", "old.probe.claude", "old.refine", "old.review.o-1.3"}},
		"a gone repo with dots":        {ids: []string{"my.bead.m-1"}, want: []string{"my.bead.m-1"}},
		"a gone repo named like a kind": {ids: []string{"bead.bead.b-1", "factory.x.refine"},
			want: []string{"bead.bead.b-1", "factory.x.refine"}},
		"not a workspace": {ids: []string{"r1", "itest-abc", "old.bead.", "old.review", ".refine", "refine", "old.cache", ""}},
		"mixed":           {ids: []string{"factory.bead.f-1", "r1", "old.refine"}, want: []string{"old.refine"}},
		"another home's":  {others: map[string]string{"old.bead.o-1": "/other", "old.refine": "/h/sub"}},
		"no label":        {others: map[string]string{"old.bead.o-1": "", "old.refine": ""}},
		"mine among others": {ids: []string{"old.bead.o-2"}, others: map[string]string{"old.bead.o-1": "/other", "old.refine": ""},
			want: []string{"old.bead.o-2"}},
	} {
		t.Run(name, func(t *testing.T) {
			homes := map[string]string{}
			for _, id := range c.ids {
				homes[id] = home
			}
			maps.Copy(homes, c.others)
			if got := UnregisteredWorkspaces(homes, home, registered); !slices.Equal(got, c.want) {
				t.Errorf("UnregisteredWorkspaces(%v) = %v, want %v", homes, got, c.want)
			}
		})
	}
}

func TestOwnWorkspaces(t *testing.T) {
	homes := map[string]string{"r.bead.b": "/h", "r.refine": "/h", "s.bead.c": "/h", "r.bead.d": "/other", "r.bead.e": ""}
	for name, c := range map[string]struct {
		home, prefix string
		want         []string
	}{
		"its own, sorted":   {home: "/h", want: []string{"r.bead.b", "r.refine", "s.bead.c"}},
		"by prefix":         {home: "/h", prefix: "r.bead.", want: []string{"r.bead.b"}},
		"another home's":    {home: "/other", want: []string{"r.bead.d"}},
		"no home owns none": {home: ""},
	} {
		t.Run(name, func(t *testing.T) {
			if got := OwnWorkspaces(homes, c.home, c.prefix); !slices.Equal(got, c.want) {
				t.Errorf("OwnWorkspaces(%q, %q) = %v, want %v", c.home, c.prefix, got, c.want)
			}
		})
	}
}
