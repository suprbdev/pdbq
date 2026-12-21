package compile_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/parser"
	"github.com/vektah/gqlparser/v2/validator"

	"github.com/suprbdev/pdbcore/testutil"

	"github.com/suprbdev/pdbq/internal/compile"
	"github.com/suprbdev/pdbq/internal/inflect"
	"github.com/suprbdev/pdbq/internal/schema"
)

// compileConnectionField compiles query on the fixture catalog with fields added to
// the connections of public.posts.
func compileConnectionField(t *testing.T, query string, vars map[string]any, fields ...schema.ConnectionField) (*compile.Statement, error) {
	t.Helper()
	b := schema.New(testutil.FixtureCatalog(), inflect.Default, schema.Options{})
	b.Inputs["ProbeInput"] = &schema.Input{Name: "ProbeInput", Fields: []*schema.InputField{
		{Name: "n", Type: "Int", Default: "3"}, {Name: "f", Type: "[Float!]"},
	}}
	b.Objects["Probe"] = &schema.Object{Name: "Probe", Fields: []*schema.Field{{Name: "a", Type: "Int"}, {Name: "b", Type: "Int"}}}
	for _, f := range fields {
		if err := b.AddConnectionField("public.posts", f); err != nil {
			t.Fatal(err)
		}
	}
	built, err := b.Build()
	if err != nil {
		t.Fatal(err)
	}
	doc, perr := parser.ParseQuery(&ast.Source{Input: query})
	if perr != nil {
		t.Fatal(perr)
	}
	if errs := validator.ValidateWithRules(built.Schema, doc, nil); len(errs) > 0 {
		t.Fatal(errs)
	}
	return compile.New(built).Compile(context.Background(), &compile.Request{
		Field: doc.Operations[0].SelectionSet[0].(*ast.Field), Fragments: doc.Fragments,
		Vars: vars, Built: built, MaxDepth: 15, MaxPageSize: 100,
	})
}

func TestConnectionFieldArgs(t *testing.T) {
	var got map[string]any
	probe := schema.ConnectionField{
		Name: "probe", Type: "Int",
		Args: []schema.Arg{
			{Name: "i", Type: "Int", Default: "10"}, {Name: "f", Type: "Float"}, {Name: "id", Type: "ID"},
			{Name: "list", Type: "[Int!]"}, {Name: "in", Type: "ProbeInput"},
		},
		Compile: func(c *schema.ConnectionFieldContext) (string, error) { got = c.Args; return "SELECT 1", nil },
	}
	for _, tc := range []struct {
		name, query string
		vars        map[string]any
		want        map[string]any
	}{
		{"defaults", `{ allPosts { probe } }`, nil, map[string]any{"i": int64(10)}},
		{"literals", `{ allPosts { probe(i: 1, f: 2, id: 7, list: [1, 2], in: {f: [1, 2.5]}) } }`, nil, map[string]any{
			"i": int64(1), "f": 2.0, "id": "7", "list": []any{int64(1), int64(2)},
			"in": map[string]any{"n": int64(3), "f": []any{1.0, 2.5}}}},
		{"variables", `query ($i: Int, $l: [Int!], $in: ProbeInput) { allPosts { probe(i: $i, list: $l, in: $in) } }`,
			map[string]any{"i": 4.0, "l": []any{5.0}, "in": map[string]any{"n": 6.0}},
			map[string]any{"i": int64(4), "list": []any{int64(5)}, "in": map[string]any{"n": int64(6)}}},
		{"unset variable", `query ($i: Int, $f: Float) { allPosts { probe(i: $i, f: $f) } }`, map[string]any{}, map[string]any{"i": int64(10)}},
		{"single value for a list, null", `{ allPosts { probe(list: 5, i: null) } }`, nil, map[string]any{"i": nil, "list": []any{int64(5)}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := compileConnectionField(t, tc.query, tc.vars, probe); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got  %#v\nwant %#v", got, tc.want)
			}
		})
	}
	if _, err := compileConnectionField(t, `query ($i: Int) { allPosts { probe(i: $i) } }`, map[string]any{"i": 1.5}, probe); err == nil {
		t.Error("1.5 was accepted for an Int")
	}
}

func TestConnectionFieldErrors(t *testing.T) {
	with := func(typ string, f schema.ConnectionFieldFunc) schema.ConnectionField {
		return schema.ConnectionField{Name: "probe", Type: typ, Args: []schema.Arg{{Name: "i", Type: "Int"}}, Compile: f}
	}
	for _, tc := range []struct {
		name, query string
		field       schema.ConnectionField
		want        string
	}{
		{"unknown column", `{ allPosts { probe } }`, with("Int", func(c *schema.ConnectionFieldContext) (string, error) {
			return "SELECT " + c.Column("nope"), nil
		}), `no column "nope"`},
		{"not an orderBy argument", `{ allPosts { probe(i: 1) } }`, with("Int", func(c *schema.ConnectionFieldContext) (string, error) {
			return c.OrderBy("i")
		}), "does not take an orderBy enum"},
		{"object of a scalar", `{ allPosts { probe } }`, with("Int", func(c *schema.ConnectionFieldContext) (string, error) {
			return c.Object(nil)
		}), "does not return an object"},
		{"missing value", `{ allPosts { probe { a b } } }`, with("Probe", func(c *schema.ConnectionFieldContext) (string, error) {
			return c.Object(map[string]string{"a": "1"})
		}), "no value for Probe.b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := compileConnectionField(t, tc.query, nil, tc.field); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestAddConnectionField(t *testing.T) {
	noop := func(*schema.ConnectionFieldContext) (string, error) { return "SELECT 1", nil }
	cat := testutil.FixtureCatalog()
	cat.Table("public", "posts").Column("title").Comment = "@omit read"
	b := schema.New(cat, inflect.Default, schema.Options{})
	for _, tc := range []struct {
		name, table string
		field       schema.ConnectionField
		hidden, ok  bool
	}{
		{"added", "public.posts", schema.ConnectionField{Name: "x", Type: "Int", Compile: noop, Columns: []string{"id"}}, false, true},
		{"taken", "public.posts", schema.ConnectionField{Name: "totalCount", Type: "Int", Compile: noop}, false, false},
		{"incomplete", "public.posts", schema.ConnectionField{Name: "y", Type: "Int"}, false, false},
		{"unknown table", "public.nope", schema.ConnectionField{Name: "x", Type: "Int", Compile: noop}, true, false},
		{"hidden column", "public.posts", schema.ConnectionField{Name: "z", Type: "Int", Compile: noop, Columns: []string{"title"}}, true, false},
	} {
		err := b.AddConnectionField(tc.table, tc.field)
		if (err == nil) != tc.ok || errors.Is(err, schema.ErrNotExposed) != tc.hidden {
			t.Errorf("%s: err = %v", tc.name, err)
		}
	}
	if m := b.Objects["PostConnection"].Field("x").Meta; m.ScanCost != schema.DefaultConnectionFieldCost {
		t.Errorf("ScanCost = %d", m.ScanCost)
	}
}
