// Package schema turns a Go struct into the JSON Schema an agent's result
// must match, and checks a result against it. The Go type is the single
// source of truth: the schema handed to `claude -p --json-schema` and the
// check the dispatcher runs on what comes back are both derived from it.
//
// Only the subset the factory's result types use is supported: structs,
// strings, ints, bools, slices and pointers to structs. Every object is
// closed (no extra properties) and every field is required unless its json
// tag says omitempty. Struct tags add constraints:
//
//	enum:"a,b,c"   string, or each string of a slice, must be one of these
//	min:"1"        int minimum, or minimum string length, or minimum items
//	max:"4"        int maximum, or maximum items
//	pattern:"^x"   string must match the regular expression
//	desc:"..."     description shown to the agent
//	schema:"-"     field is kept in JSON, omitted from the agent schema
//
// An embedded struct adds its fields to the object, as in encoding/json. A
// type that implements Typed gives its own schema, so values and words many
// fields share are defined once; a field's tags still constrain it. A Typed
// type may return a Union, an object that is one of several shapes, so the
// schema itself says which fields go with which kind.
package schema

import (
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// For returns the JSON Schema for T as a compact JSON string.
func For[T any]() string {
	b, err := json.Marshal(build(reflect.TypeFor[T]()))
	if err != nil {
		panic(err) // the schema is built from plain maps; this cannot fail
	}
	return string(b)
}

// Typed is a type that gives its own JSON Schema, from its zero value.
type Typed interface{ JSONSchema() map[string]any }

var typed = reflect.TypeFor[Typed]()

func build(t reflect.Type) map[string]any {
	if t.Implements(typed) {
		return reflect.Zero(t).Interface().(Typed).JSONSchema()
	}
	switch t.Kind() {
	case reflect.Pointer:
		return build(t.Elem())
	case reflect.Struct:
		props := map[string]any{}
		required := []string{}
		for _, f := range fields(t) {
			s := build(f.typ)
			constrain(s, f)
			props[f.name] = s
			if !f.optional {
				required = append(required, f.name)
			}
		}
		return map[string]any{"type": "object", "properties": props, "required": required, "additionalProperties": false}
	case reflect.Slice:
		return map[string]any{"type": "array", "items": build(t.Elem())}
	case reflect.String:
		return map[string]any{"type": "string"}
	case reflect.Int, reflect.Int64:
		return map[string]any{"type": "integer"}
	case reflect.Bool:
		return map[string]any{"type": "boolean"}
	}
	panic(fmt.Sprintf("schema: unsupported type %s", t))
}

// Variant is one shape of a Union: the value its tag property takes, and the
// struct whose fields the shape holds besides the tag.
type Variant struct {
	Tag    string
	Fields reflect.Type
}

// Union is the schema of an object that is exactly one of variants, told
// apart by the string property tag. Each variant is a closed object that
// requires tag, set to its own value, and its own fields. It goes below the
// result's top level: Claude refuses a schema whose root is a union.
func Union(tag string, variants ...Variant) map[string]any {
	shapes := make([]any, len(variants))
	for i, v := range variants {
		s := build(v.Fields)
		props := s["properties"].(map[string]any)
		if _, ok := props[tag]; ok {
			panic(fmt.Sprintf("schema: variant %s already has a %q field", v.Tag, tag))
		}
		props[tag] = map[string]any{"type": "string", "enum": []string{v.Tag}}
		s["required"] = append([]string{tag}, s["required"].([]string)...)
		shapes[i] = s
	}
	return map[string]any{"anyOf": shapes}
}

type field struct {
	name     string
	index    int
	typ      reflect.Type
	optional bool
	tag      reflect.StructTag
}

func fields(t reflect.Type) []field {
	var out []field
	for i := 0; i < t.NumField(); i++ {
		sf := t.Field(i)
		name, opts, _ := strings.Cut(sf.Tag.Get("json"), ",")
		// An embedded struct with no json name adds its fields, as
		// encoding/json does, exported or not.
		if sf.Anonymous && name == "" && sf.Type.Kind() == reflect.Struct {
			out = append(out, fields(sf.Type)...)
			continue
		}
		if !sf.IsExported() || sf.Tag.Get("schema") == "-" || name == "-" {
			continue
		}
		if name == "" {
			name = sf.Name
		}
		out = append(out, field{name: name, index: i, typ: sf.Type, optional: strings.Contains(opts, "omitempty"), tag: sf.Tag})
	}
	return out
}

func constrain(s map[string]any, f field) {
	if d := f.tag.Get("desc"); d != "" {
		s["description"] = d
	}
	if e := f.tag.Get("enum"); e != "" {
		t := s // on a slice, each item must be one of them
		if items, ok := s["items"].(map[string]any); ok {
			t = items
		}
		t["enum"] = strings.Split(e, ",")
	}
	if p := f.tag.Get("pattern"); p != "" {
		s["pattern"] = p
	}
	num := func(k string) (int, bool) {
		v := f.tag.Get(k)
		if v == "" {
			return 0, false
		}
		n, err := strconv.Atoi(v)
		if err != nil {
			panic(fmt.Sprintf("schema: %s:%q on %s is not a number", k, v, f.name))
		}
		return n, true
	}
	kind := s["type"]
	if n, ok := num("min"); ok {
		switch kind {
		case "integer":
			s["minimum"] = n
		case "string":
			s["minLength"] = n
		case "array":
			s["minItems"] = n
		}
	}
	if n, ok := num("max"); ok {
		switch kind {
		case "integer":
			s["maximum"] = n
		case "string":
			s["maxLength"] = n
		case "array":
			s["maxItems"] = n
		}
	}
}

// Decode checks raw against T's schema and decodes it. Every violation is
// reported, each with its JSON path, so an agent can fix them all at once.
func Decode[T any](raw []byte) (T, error) {
	var v T
	var doc any
	// The validator and typed decoder must see the same object. In v1 a
	// repeated field can replace a map value but merge into a struct field.
	if err := jsonv2.Unmarshal(raw, &doc); err != nil {
		return v, Errors{"/: not valid JSON: " + err.Error()}
	}
	var errs Errors
	check(build(reflect.TypeFor[T]()), doc, "", &errs)
	if len(errs) > 0 {
		return v, errs
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return v, Errors{"/: " + err.Error()}
	}
	return v, nil
}

// Errors is a list of violations, one per line.
type Errors []string

func (e Errors) Error() string { return strings.Join(e, "\n") }

func check(s map[string]any, v any, path string, errs *Errors) {
	if shapes, ok := s["anyOf"].([]any); ok {
		checkUnion(shapes, v, path, errs)
		return
	}
	switch s["type"] {
	case "object":
		checkObject(s, v, path, errs)
	case "array":
		checkArray(s, v, path, errs)
	case "string":
		checkString(s, v, path, errs)
	case "integer":
		checkInteger(s, v, path, errs)
	case "boolean":
		if _, ok := v.(bool); !ok {
			reporter(path, errs)("must be true or false")
		}
	}
}

// reporter adds violations at path to errs.
func reporter(path string, errs *Errors) func(format string, a ...any) {
	at := path
	if at == "" {
		at = "/"
	}
	return func(format string, a ...any) { *errs = append(*errs, at+": "+fmt.Sprintf(format, a...)) }
}

func checkObject(s map[string]any, v any, path string, errs *Errors) {
	bad := reporter(path, errs)
	obj, ok := v.(map[string]any)
	if !ok {
		bad("must be an object")
		return
	}
	props := s["properties"].(map[string]any)
	for _, k := range s["required"].([]string) {
		if _, ok := obj[k]; !ok {
			bad("missing required field %q", k)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(obj)) {
		ps, ok := props[k]
		if !ok {
			bad("unknown field %q", k)
			continue
		}
		check(ps.(map[string]any), obj[k], path+"/"+k, errs)
	}
}

// checkUnion passes v when it matches one of shapes. Otherwise it reports
// the errors of the shape whose tag v names, so an agent sees what that kind
// needs, or the tags v may take when it names none.
func checkUnion(shapes []any, v any, path string, errs *Errors) {
	var tags []string
	for _, sh := range shapes {
		s := sh.(map[string]any)
		var shapeErrs Errors
		check(s, v, path, &shapeErrs)
		if len(shapeErrs) == 0 {
			return
		}
		tag, value := unionTag(s)
		tags = append(tags, value)
		if obj, ok := v.(map[string]any); ok && obj[tag] == value {
			*errs = append(*errs, shapeErrs...)
			return
		}
	}
	reporter(path, errs)("must be one of its kinds: %s", strings.Join(tags, ", "))
}

// unionTag is the tag property of one Union shape and the value it requires.
func unionTag(s map[string]any) (tag, value string) {
	for k, p := range s["properties"].(map[string]any) {
		if e, ok := p.(map[string]any)["enum"].([]string); ok && len(e) == 1 && s["required"].([]string)[0] == k {
			return k, e[0]
		}
	}
	panic("schema: a union shape without its tag")
}

func checkArray(s map[string]any, v any, path string, errs *Errors) {
	bad := reporter(path, errs)
	arr, ok := v.([]any)
	if !ok {
		bad("must be an array")
		return
	}
	if n, ok := s["minItems"].(int); ok && len(arr) < n {
		bad("needs at least %d items, has %d", n, len(arr))
	}
	if n, ok := s["maxItems"].(int); ok && len(arr) > n {
		bad("allows at most %d items, has %d", n, len(arr))
	}
	for i, x := range arr {
		check(s["items"].(map[string]any), x, path+"/"+strconv.Itoa(i), errs)
	}
}

func checkString(s map[string]any, v any, path string, errs *Errors) {
	bad := reporter(path, errs)
	str, ok := v.(string)
	if !ok {
		bad("must be a string")
		return
	}
	if n, ok := s["minLength"].(int); ok && len([]rune(strings.TrimSpace(str))) < n {
		bad("needs at least %d characters besides spaces", n)
	}
	if n, ok := s["maxLength"].(int); ok && len([]rune(str)) > n {
		bad("must be at most %d characters", n)
	}
	if e, ok := s["enum"].([]string); ok && !contains(e, str) {
		bad("must be one of %s, got %q", strings.Join(e, ", "), str)
	}
	if p, ok := s["pattern"].(string); ok && !regexp.MustCompile(p).MatchString(str) {
		bad("must match %s, got %q", p, str)
	}
}

func checkInteger(s map[string]any, v any, path string, errs *Errors) {
	bad := reporter(path, errs)
	f, ok := v.(float64)
	if !ok || f != float64(int64(f)) {
		bad("must be an integer")
		return
	}
	if n, ok := s["minimum"].(int); ok && int(f) < n {
		bad("must be at least %d, got %d", n, int(f))
	}
	if n, ok := s["maximum"].(int); ok && int(f) > n {
		bad("must be at most %d, got %d", n, int(f))
	}
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}
