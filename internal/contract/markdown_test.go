package contract

import "testing"

func TestParseCriteria(t *testing.T) {
	got := ParseCriteria("Intro line\n- [ ] one\n  continued\n- [x] two\n* three\n1. four\n")
	want := []string{"one continued", "two", "three", "four"}
	if len(got) != len(want) {
		t.Fatalf("%+v", got)
	}
	for i, w := range want {
		if got[i].N != i+1 || got[i].Text != w {
			t.Errorf("%d: %+v", i, got[i])
		}
	}
	if got := ParseCriteria("just prose"); len(got) != 1 || got[0].Text != "just prose" {
		t.Errorf("%+v", got)
	}
	if got := ParseCriteria(""); got != nil {
		t.Errorf("%+v", got)
	}
}

func TestSection(t *testing.T) {
	md := "Bead: x\n\n## Acceptance criteria\n- [x] a\n\n## Derived acceptance criteria\n- [x] b\n- [x] c\n\n## Checks\nok"
	if got := Section(md, "Derived acceptance criteria"); got != "- [x] b\n- [x] c" {
		t.Errorf("%q", got)
	}
	if Section(md, "Missing") != "" {
		t.Error("missing section not empty")
	}
}

func TestReplaceSection(t *testing.T) {
	cases := []struct{ name, md, want string }{
		{"middle", "a\n\n## Checks\nold\n\n## Notes\nn\n", "a\n\n## Checks\nnew\n\n## Notes\nn\n"},
		{"last", "a\n\n## Checks\nold\n", "a\n\n## Checks\nnew\n"},
		{"absent", "a\n", "a\n\n## Checks\nnew\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := ReplaceSection(c.md, "Checks", "new"); got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}
