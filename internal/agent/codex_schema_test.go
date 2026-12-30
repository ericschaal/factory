package agent

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/schema"
	"github.com/google/jsonschema-go/jsonschema"
)

// resultSchemas are the result schemas the dispatcher sends to agents.
var resultSchemas = map[string]string{
	"implement": schema.For[contract.Implement](),
	"review":    schema.For[contract.Review](),
	"refine":    schema.For[contract.Refine](),
	"plan":      schema.For[contract.Plan](),
}

// checkStrict fails unless every object in the schema node v lists all its
// properties in required and takes no others.
func checkStrict(t *testing.T, path string, v any) {
	t.Helper()
	switch x := v.(type) {
	case map[string]any:
		if props, ok := x["properties"].(map[string]any); ok {
			var req []string
			for _, r := range x["required"].([]any) {
				req = append(req, r.(string))
			}
			for name := range props {
				if !slices.Contains(req, name) {
					t.Errorf("%s: %s is not required", path, name)
				}
			}
			if x["additionalProperties"] != false {
				t.Errorf("%s: additionalProperties is %v", path, x["additionalProperties"])
			}
		}
		for k, sub := range x {
			checkStrict(t, path+"/"+k, sub)
		}
	case []any:
		for _, sub := range x {
			checkStrict(t, path, sub)
		}
	}
}

func TestStrictSchema(t *testing.T) {
	cases := map[string]struct {
		in, want string
	}{
		"optional becomes nullable": {
			`{"type":"object","properties":{"a":{"type":"string"},"b":{"type":"integer"}},"required":["a"]}`,
			`{"additionalProperties":false,"properties":{"a":{"type":"string"},"b":{"type":["integer","null"]}},"required":["a","b"],"type":"object"}`},
		"optional enum takes null": {
			`{"type":"object","properties":{"then":{"type":"string","enum":["park","close"]}},"required":[]}`,
			`{"additionalProperties":false,"properties":{"then":{"enum":["park","close",null],"type":["string","null"]}},"required":["then"],"type":"object"}`},
		"nested in arrays": {
			`{"type":"object","properties":{"xs":{"type":"array","items":{"type":"object","properties":{"n":{"type":"integer"}}}}},"required":["xs"]}`,
			`{"additionalProperties":false,"properties":{"xs":{"items":{"additionalProperties":false,"properties":{"n":{"type":["integer","null"]}},"required":["n"],"type":"object"},"type":"array"}},"required":["xs"],"type":"object"}`},
		"no type": {
			`{"type":"object","properties":{"a":{"anyOf":[{"type":"string"},{"type":"integer"}]}}}`,
			`{"additionalProperties":false,"properties":{"a":{"anyOf":[{"anyOf":[{"type":"string"},{"type":"integer"}]},{"type":"null"}]}},"required":["a"],"type":"object"}`},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := StrictSchema(c.in)
			if err != nil || got != c.want {
				t.Fatalf("StrictSchema =\n%s, %v\nwant\n%s", got, err, c.want)
			}
		})
	}
	if _, err := StrictSchema("{"); err == nil {
		t.Fatal("no error for a schema that is not JSON")
	}
}

func TestCodexCanChooseEveryOutcomeByKind(t *testing.T) {
	got, err := StrictSchema(resultSchemas["implement"])
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Properties struct {
			Outcome struct {
				AnyOf []struct {
					Properties json.RawMessage
					Required   []string
				}
			}
		}
	}
	if err := json.Unmarshal([]byte(got), &doc); err != nil {
		t.Fatal(err)
	}
	variants := doc.Properties.Outcome.AnyOf
	if len(variants) == 0 {
		t.Fatal("no outcome variants")
	}
	for _, v := range variants {
		if !strings.HasPrefix(string(v.Properties), `{"kind":`) || len(v.Required) == 0 || v.Required[0] != "kind" {
			t.Errorf("kind must come first in %v", v.Required)
		}
	}
}

// The rewrite of each result schema the dispatcher sends is a valid, strict
// JSON Schema, which takes a result with null for every optional field.
func TestStrictResultSchemas(t *testing.T) {
	for name, s := range resultSchemas {
		t.Run(name, func(t *testing.T) {
			got, err := StrictSchema(s)
			if err != nil {
				t.Fatal(err)
			}
			var doc any
			if err := json.Unmarshal([]byte(got), &doc); err != nil {
				t.Fatal(err)
			}
			checkStrict(t, "", doc)
			var js jsonschema.Schema
			if err := json.Unmarshal([]byte(got), &js); err != nil {
				t.Fatalf("not a JSON Schema: %v", err)
			}
			if _, err := js.Resolve(nil); err != nil {
				t.Fatalf("not a valid JSON Schema: %v", err)
			}
		})
	}
}

// A strict run returns null for an optional field; the typed result drops
// it, so the dispatcher's own schema check passes.
func TestCodexTypedResultPassesTheDispatcherCheck(t *testing.T) {
	question := `{"proposal":"p","ask":"a","options":[{"choice":"c","consequence":"q","then":null},{"choice":"d","consequence":"r","then":"close"}],"pick":"A","why":"w"}`
	cases := []struct {
		name, msg string
		decode    func([]byte) error
	}{
		{"implement done", `{"outcome":{"kind":"done","base_fails":null},"title":"t","summary":"s","criteria":[],"derived":[],"choices":[],"answers":[],"tested":"abc","reproduced":null,"discovered":[],"notes":""}`,
			func(b []byte) error { _, err := schema.Decode[contract.Implement](b); return err }},
		{"implement escalate, nested null", `{"outcome":{"kind":"escalate","question":` + question + `},"title":"t","summary":"s","criteria":[],"derived":[],"choices":[],"answers":[],"tested":"","reproduced":null,"discovered":[],"notes":""}`,
			func(b []byte) error { _, err := schema.Decode[contract.Implement](b); return err }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.decode([]byte(c.msg)) == nil {
				t.Fatal("the dispatcher's check takes the nulls: the case shows nothing")
			}
			got := typedResult(c.msg)
			if got == nil {
				t.Fatal("no typed result")
			}
			if err := c.decode(got); err != nil {
				t.Fatalf("%s: %v", got, err)
			}
		})
	}
}

func TestCodexTypedResultRejectsDuplicateProperties(t *testing.T) {
	for _, input := range []string{
		`{"label":"one","label":"two"}`,
		`{"nested":{"label":"one","label":"two"},"optional":null}`,
	} {
		if got := typedResult(input); got != nil {
			t.Errorf("typedResult(%s) = %s, want no result", input, got)
		}
	}
}
