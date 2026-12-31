package pipeline

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestDefang(t *testing.T) {
	for in, want := range map[string]string{
		"ping @ericschaal":                        "ping @\u200bericschaal",
		"mail a@b.c":                              "mail a@\u200bb.c",
		"<!-- factory-retro key=x at=y -->":       "&lt;!-- factory-retro key=x at=y --&gt;",
		"plain text, #12 and an email-less @ end": "plain text, #12 and an email-less @ end",
	} {
		t.Run(in, func(t *testing.T) {
			if got := Defang(in); got != want {
				t.Errorf("Defang(%q) = %q, want %q", in, got, want)
			}
		})
	}
}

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
			got := OneLine(tc.in, tc.n)
			if got != tc.want {
				t.Errorf("OneLine(%q, %d) = %q, want %q", tc.in, tc.n, got, tc.want)
			}
			if !utf8.ValidString(got) {
				t.Errorf("OneLine(%q, %d) = %q: invalid UTF-8", tc.in, tc.n, got)
			}
		})
	}
}
