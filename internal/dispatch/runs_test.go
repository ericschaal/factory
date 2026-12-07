package dispatch

import (
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/ericschaal/factory/internal/sh"
)

func TestOneLine(t *testing.T) {
	tests := []struct {
		name string
		in   string
		n    int
		want string
	}{
		{name: "empty", in: "", n: 5, want: ""},
		{name: "ascii under limit", in: "hello", n: 10, want: "hello"},
		{name: "ascii at limit", in: "hello", n: 5, want: "hello"},
		{name: "ascii over limit", in: "hello world", n: 5, want: "hello…"},
		{name: "multibyte straddling byte limit", in: strings.Repeat("a", 159) + "é", n: 160, want: strings.Repeat("a", 159) + "é"},
		{name: "multibyte over limit", in: strings.Repeat("a", 159) + "éx", n: 160, want: strings.Repeat("a", 159) + "é…"},
		{name: "emoji cut by runes", in: "🎉🚀✨", n: 2, want: "🎉🚀…"},
		{name: "cjk cut by runes", in: "日本語テスト", n: 3, want: "日本語…"},
		{name: "whitespace collapsed", in: "  hello\t\n  world \r\n ", n: 20, want: "hello world"},
		{name: "whitespace collapsed before cut", in: "  a   b   c  ", n: 4, want: "a b …"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := oneLine(tc.in, tc.n)
			if got != tc.want {
				t.Errorf("oneLine(%q, %d) = %q, want %q", tc.in, tc.n, got, tc.want)
			}
			if !utf8.ValidString(got) {
				t.Errorf("oneLine(%q, %d) = %q: invalid UTF-8", tc.in, tc.n, got)
			}
		})
	}
}

func TestOneLineShowsShErrorStderr(t *testing.T) {
	cmd := "gh pr close 42 --comment " + strings.Repeat("x", 180)
	if len(cmd) <= 160 {
		t.Fatalf("cmd length %d must exceed 160", len(cmd))
	}
	err := &sh.Error{
		Cmd:    cmd,
		Code:   1,
		Stderr: "GraphQL: Pull request is already closed\n",
		Err:    errors.New("exit status 1"),
	}
	got := oneLine(err.Error(), 160)
	if !strings.HasPrefix(got, "GraphQL: Pull request is already closed") {
		t.Errorf("oneLine(err.Error(), 160) = %q, want it to start with stderr", got)
	}
}
