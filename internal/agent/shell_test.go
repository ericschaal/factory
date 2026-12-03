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
