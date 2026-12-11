package schema

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

type sub struct {
	N    int    `json:"n" min:"1"`
	Note string `json:"note" min:"1"`
}

type doc struct {
	Kind   string   `json:"kind" enum:"a,b"`
	Prio   int      `json:"prio" min:"0" max:"4"`
	Code   string   `json:"code" pattern:"^[A-Z]+$"`
	Items  []sub    `json:"items" min:"1" max:"2"`
	Opt    *sub     `json:"opt,omitempty"`
	Flag   bool     `json:"flag"`
	Hidden string   `json:"hidden,omitempty" schema:"-"`
	Tags   []string `json:"tags,omitempty" enum:"x,y"`
}

func TestForIsClosedAndRequired(t *testing.T) {
	var s map[string]any
	if err := json.Unmarshal([]byte(For[doc]()), &s); err != nil {
		t.Fatal(err)
	}
	if s["additionalProperties"] != false {
		t.Errorf("object not closed: %v", s)
	}
	req := s["required"].([]any)
	if len(req) != 5 {
		t.Errorf("required %v, want every field but opt", req)
	}
	props := s["properties"].(map[string]any)
	if _, ok := props["hidden"]; ok {
		t.Errorf("schema:\"-\" field exposed in schema: %v", props)
	}
	if items := props["items"].(map[string]any); items["minItems"] != 1.0 || items["maxItems"] != 2.0 {
		t.Errorf("items constraints: %v", items)
	}
	if k := props["kind"].(map[string]any); len(k["enum"].([]any)) != 2 {
		t.Errorf("enum: %v", k)
	}
	if tags := props["tags"].(map[string]any)["items"].(map[string]any); len(tags["enum"].([]any)) != 2 {
		t.Errorf("enum on a slice's items: %v", tags)
	}
}

func TestDecode(t *testing.T) {
	ok := `{"kind":"a","prio":2,"code":"AB","items":[{"n":1,"note":"x"}],"flag":true}`
	cases := []struct {
		name, in string
		want     []string // substrings of the errors; none for a valid document
	}{
		{"valid", ok, nil},
		{"duplicate property", `{"kind":"a","kind":"b","prio":2,"code":"AB","items":[{"n":1,"note":"x"}],"flag":true}`, []string{`duplicate object member name "kind"`}},
		{"duplicate nested property", `{"kind":"a","prio":2,"code":"AB","items":[{"n":1,"note":"x","note":"y"}],"flag":true}`, []string{`duplicate object member name "note"`, "/items/0"}},
		{"optional present", `{"kind":"a","prio":2,"code":"AB","items":[{"n":1,"note":"x"}],"flag":true,"opt":{"n":2,"note":"y"}}`, nil},
		{"slice items in the enum", `{"kind":"a","prio":2,"code":"AB","items":[{"n":1,"note":"x"}],"flag":true,"tags":["x","y"]}`, nil},
		{"slice item outside the enum", `{"kind":"a","prio":2,"code":"AB","items":[{"n":1,"note":"x"}],"flag":true,"tags":["x","z"]}`, []string{`/tags/1: must be one of x, y, got "z"`}},
		{"schema-omitted field rejected", `{"kind":"a","prio":2,"code":"AB","items":[{"n":1,"note":"x"}],"flag":true,"hidden":"x"}`, []string{`unknown field "hidden"`}},
		{"every violation at once", `{"kind":"c","prio":7,"code":"ab","items":[],"extra":1}`,
			[]string{`/kind: must be one of a, b, got "c"`, "/prio: must be at most 4", "/code: must match", "/items: needs at least 1 items", `unknown field "extra"`, `missing required field "flag"`}},
		{"nested", `{"kind":"a","prio":0,"code":"A","items":[{"n":0,"note":"  "}],"flag":false}`,
			[]string{"/items/0/n: must be at least 1", "/items/0/note: needs at least 1 characters"}},
		{"wrong types", `{"kind":1,"prio":1.5,"code":"A","items":{},"flag":"yes"}`,
			[]string{"/kind: must be a string", "/prio: must be an integer", "/items: must be an array", "/flag: must be true or false"}},
		{"not json", `{`, []string{"not valid JSON"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := Decode[doc]([]byte(c.in))
			if len(c.want) == 0 {
				if err != nil {
					t.Errorf("got %v, want no error", err)
				}
				return
			}
			if err == nil {
				t.Fatal("no error")
			}
			for _, w := range c.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("%q missing from\n%v", w, err)
				}
			}
		})
	}
}

type extra struct {
	Extra string `json:"extra,omitempty" desc:"x"`
}

type withExtra struct {
	Kind string `json:"kind"`
	extra
}

func TestEmbeddedStructAddsItsFields(t *testing.T) {
	var s map[string]any
	if err := json.Unmarshal([]byte(For[withExtra]()), &s); err != nil {
		t.Fatal(err)
	}
	props := s["properties"].(map[string]any)
	if _, ok := props["extra"]; !ok || len(props) != 2 {
		t.Errorf("properties %v, want kind and the embedded extra", props)
	}
	v, err := Decode[withExtra]([]byte(`{"kind":"a","extra":"e"}`))
	if err != nil || v.Extra != "e" {
		t.Errorf("Decode = %+v, %v; want the embedded field filled", v, err)
	}
}

type doneShape struct {
	Note string `json:"note,omitempty"`
}

type failedShape struct {
	Why string `json:"why" min:"1"`
}

type result struct {
	Outcome outcome `json:"outcome"`
}

type outcome struct {
	Kind string `json:"kind"`
	Note string `json:"note,omitempty"`
	Why  string `json:"why,omitempty"`
}

func (outcome) JSONSchema() map[string]any {
	return Union("kind",
		Variant{"done", reflect.TypeFor[doneShape]()},
		Variant{"failed", reflect.TypeFor[failedShape]()})
}

func TestUnion(t *testing.T) {
	for name, tt := range map[string]struct {
		raw  string
		want string // "" for no error, else a substring of it
	}{
		"done":                    {raw: `{"outcome":{"kind":"done"}}`},
		"done with its field":     {raw: `{"outcome":{"kind":"done","note":"n"}}`},
		"failed":                  {raw: `{"outcome":{"kind":"failed","why":"w"}}`},
		"failed without why":      {raw: `{"outcome":{"kind":"failed"}}`, want: `/outcome: missing required field "why"`},
		"failed with empty why":   {raw: `{"outcome":{"kind":"failed","why":" "}}`, want: "/outcome/why: needs at least 1"},
		"a field of another kind": {raw: `{"outcome":{"kind":"done","why":"w"}}`, want: `/outcome: unknown field "why"`},
		"an unknown kind":         {raw: `{"outcome":{"kind":"lost"}}`, want: "/outcome: must be one of its kinds: done, failed"},
		"not an object":           {raw: `{"outcome":"done"}`, want: "/outcome: must be one of its kinds"},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := Decode[result]([]byte(tt.raw))
			if tt.want == "" {
				if err != nil {
					t.Fatalf("Decode = %v, want no error", err)
				}
				if got.Outcome.Kind == "" {
					t.Errorf("decoded %+v, want its kind", got)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Decode error = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestUnionSchema(t *testing.T) {
	var s map[string]any
	if err := json.Unmarshal([]byte(For[result]()), &s); err != nil {
		t.Fatal(err)
	}
	shapes := s["properties"].(map[string]any)["outcome"].(map[string]any)["anyOf"].([]any)
	if len(shapes) != 2 {
		t.Fatalf("anyOf has %d shapes, want 2", len(shapes))
	}
	failed := shapes[1].(map[string]any)
	if got := failed["required"].([]any); len(got) != 2 || got[0] != "kind" || got[1] != "why" {
		t.Errorf("failed requires %v, want [kind why]", got)
	}
	if failed["additionalProperties"] != false {
		t.Errorf("failed shape is not closed: %v", failed)
	}
}
