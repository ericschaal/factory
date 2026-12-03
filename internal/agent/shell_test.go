package agent

import (
	"reflect"
	"testing"
)

func TestParseShell(t *testing.T) {
	cases := []struct {
		name string
		line string
		want []string
	}{
		{"one", "go test ./...", []string{"go test ./..."}},
		{"chain", "a && b || c; d | e & f", []string{"a", "b", "c", "d", "e", "f"}},
		{"quotes", `git commit -m "a && b" -m 'c; d'`, []string{"git commit -m a && b -m c; d"}},
		{"substitution", "echo $(git rev-parse HEAD)", []string{"git rev-parse HEAD", "echo $(…)"}},
		{"nested", "echo $(echo $(id))", []string{"id", "echo $(…)", "echo $(…)"}},
		{"git options", "git -C /x -c a=b --no-pager log -1", []string{"git log -1"}},
		{"wrappers", "FOO=1 env BAR=2 /bin/ls -la", []string{"ls -la"}},
		{"fd redirect", "go vet ./... 2>&1 | tail -5", []string{"go vet ./...", "tail -5"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := parseShell(c.line).commands; !reflect.DeepEqual(got, c.want) {
				t.Fatalf("parseShell(%q) = %q, want %q", c.line, got, c.want)
			}
		})
	}
}

func TestParseShellScript(t *testing.T) {
	cases := []struct {
		name   string
		line   string
		want   []string
		opaque bool
	}{
		{"-c", "bash -c 'git push'", []string{"git push", "bash -c git push"}, false},
		{"-c --", "bash -c -- 'git push'", []string{"git push", "bash -c -- git push"}, false},
		{"-c -", "bash -c - 'git push'", []string{"git push", "bash -c - git push"}, false},
		{"option after -c", "bash -c -e 'git push'", []string{"git push", "bash -c -e git push"}, false},
		{"option before -c", "sh -e -c 'git push'", []string{"git push", "sh -e -c git push"}, false},
		{"-o before -c", "bash -o pipefail -c 'git push'", []string{"git push", "bash -o pipefail -c git push"}, false},
		{"-o after -c", "bash -c -o pipefail 'git push'", []string{"git push", "bash -c -o pipefail git push"}, false},
		{"+o after -c", "bash -c +o errexit 'git push'", []string{"git push", "bash -c +o errexit git push"}, false},
		{"combined flags", "sh -ec 'git push'", []string{"git push", "sh -ec git push"}, false},
		{"long option", "bash --norc -c 'git push'", []string{"git push", "bash --norc -c git push"}, false},
		{"no script after --", "bash -c --", []string{"bash -c --"}, true},
		{"no script after options", "bash -c -e", []string{"bash -c -e"}, true},
		{"no script", "bash -c", []string{"bash -c"}, true},
		{"script file after --", "bash -- scripts/check.sh", []string{"bash -- scripts/check.sh"}, false},
		{"stdin", "bash", []string{"bash"}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := parseShell(c.line)
			if !reflect.DeepEqual(got.commands, c.want) || got.opaque != c.opaque {
				t.Fatalf("parseShell(%q) = %q, opaque %v; want %q, opaque %v", c.line, got.commands, got.opaque, c.want, c.opaque)
			}
		})
	}
}
