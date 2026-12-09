package contract

import (
	"strings"
	"testing"
)

func TestBriefCheck(t *testing.T) {
	g := func(id string) Goal { return Goal{ID: id, Goal: "Ship it.", Done: "It ships."} }
	for _, c := range []struct {
		name string
		b    Brief
		want string
	}{
		{"empty", Brief{}, ""},
		{"purpose only", Brief{Purpose: "A CLI."}, ""},
		{"goals", Brief{Purpose: "A CLI.", Goals: []Goal{g("faster-builds"), g("docs")}}, ""},
		{"too many goals", Brief{Goals: []Goal{g("a"), g("b"), g("c"), g("d"), g("e"), g("f")}}, "at most 5"},
		{"bad id", Brief{Goals: []Goal{g("Faster Builds")}}, "/goals/0/id"},
		{"duplicate id", Brief{Goals: []Goal{g("a"), g("a")}}, "used twice"},
		{"no done", Brief{Goals: []Goal{{ID: "a", Goal: "x"}}}, "/goals/0/done"},
		{"long purpose", Brief{Purpose: strings.Repeat("x", maxPurpose+1)}, "/purpose"},
	} {
		t.Run(c.name, func(t *testing.T) {
			err := c.b.Check()
			switch {
			case c.want == "" && err != nil:
				t.Errorf("got %v, want no error", err)
			case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
				t.Errorf("got %v, want %q", err, c.want)
			}
		})
	}
}

func TestBriefRender(t *testing.T) {
	for _, c := range []struct {
		name string
		b    Brief
		want []string
	}{
		{"none", Brief{}, []string{"no product brief", "file no ideas"}},
		{"purpose only", Brief{Purpose: "A CLI."}, []string{"A CLI.", "No goals are set."}},
		{"focus first", Brief{Goals: []Goal{{ID: "a", Goal: "A.", Done: "a done."}, {ID: "b", Goal: "B.", Done: "b done."}}},
			[]string{"- Focus goal `a`: A. Done when: a done.", "- Goal `b`: B. Done when: b done."}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := c.b.Render()
			for _, w := range c.want {
				if !strings.Contains(got, w) {
					t.Errorf("render lacks %q:\n%s", w, got)
				}
			}
		})
	}
}
