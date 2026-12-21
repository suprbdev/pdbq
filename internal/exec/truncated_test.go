package exec

import (
	"encoding/json"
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

func TestRemoveCutMarks(t *testing.T) {
	for _, tc := range []struct{ name, raw, want, truncated string }{
		{"none", `[{"id" : 1}]`, `[{"id" : 1}]`, `null`},
		{"root", `[1, 2, MARK]`, `[1, 2]`, `[{"path":["f"],"limit":2}]`},
		{
			"nested",
			`{"a" : [{"b" : ["x,\"]", "y", MARK], "c" : 1}, {"b" : [], "c" : 2}, {"b" : [[1], {}, MARK]}, MARK], "d" : "}"}`,
			`{"a" : [{"b" : ["x,\"]", "y"], "c" : 1}, {"b" : [], "c" : 2}, {"b" : [[1], {}]}], "d" : "}"}`,
			`[{"path":["f","a",0,"b"],"limit":2},{"path":["f","a",2,"b"],"limit":2},{"path":["f","a"],"limit":2}]`,
		},
		{"mark text inside a string", `["MARK", "\\"]`, `["MARK", "\\"]`, `null`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mark := compile.CutMark
			if strings.HasPrefix(tc.name, "mark text") {
				mark = strings.ReplaceAll(mark, `"`, `\"`)
			}
			raw := strings.ReplaceAll(tc.raw, "MARK", mark)
			want := strings.ReplaceAll(tc.want, "MARK", mark)
			got, truncated := removeCutMarks([]byte(raw), "f", 2)
			if string(got) != want {
				t.Errorf("raw = %s, want %s", got, want)
			}
			if b, _ := json.Marshal(truncated); string(b) != tc.truncated {
				t.Errorf("truncated = %s, want %s", b, tc.truncated)
			}
		})
	}
}

// TestCostFunctionPaging prices a set-returning function's rows by its
// first argument when that pages them, else by the page-size cap; a
// parameter of the function named first does not count.
func TestCostFunctionPaging(t *testing.T) {
	cat := testutil.FixtureCatalog()
	for _, f := range cat.Functions {
		if f.Name == "users_recent_posts" {
			f.Args[1].Name = "first"
		}
	}
	cost := func(connections bool, q string) int {
		t.Helper()
		built, err := schema.New(cat, inflect.Default, schema.Options{Functions: true, FunctionConnections: connections}).Build()
		if err != nil {
			t.Fatal(err)
		}
		doc, perr := parser.ParseQuery(&ast.Source{Input: q})
		if perr != nil {
			t.Fatal(perr)
		}
		if errs := validator.ValidateWithRules(built.Schema, doc, nil); len(errs) > 0 {
			t.Fatal(errs)
		}
		_, c := newMeasurer(doc.Fragments, nil, 50, built, 0, 0).measure(doc.Operations[0].SelectionSet)
		return c
	}
	for _, tc := range []struct {
		connections bool
		query       string
		want        int
	}{
		{false, `{ searchPosts(term: "") { id title } }`, 1 + 50*2},
		{false, `{ searchPosts(term: "", first: 6) { id title } }`, 1 + 6*2},
		{false, `{ userById(id: 1) { recentPosts(first: 3) { id } } }`, 1 + 1 + 50},
		{true, `{ searchPosts(term: "") { nodes { id title } totalCount } }`, 1 + 50*3 + 1},
		{true, `{ searchPosts(term: "", first: 6) { nodes { id title } totalCount } }`, 1 + 6*3 + 1},
	} {
		if got := cost(tc.connections, tc.query); got != tc.want {
			t.Errorf("%s: cost %d, want %d", tc.query, got, tc.want)
		}
	}
}

// TestCostSimpleLists prices a plain list like the rows of the connection
// next to it: by first, else by the page-size cap or @costMultiplier.
func TestCostSimpleLists(t *testing.T) {
	built, err := schema.New(testutil.FixtureCatalog(), inflect.Default, schema.Options{SimpleLists: true}).Build()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		query string
		want  int
	}{
		{`{ allUsersList { id email } }`, 1 + 50*2},
		{`{ allUsersList(first: 6) { id email } }`, 1 + 6*2},
		{`{ allUsersList(first: 6) { postsByAuthorIdList(first: 3) { id } } }`, 1 + 6*(1+3)},
		{`{ allUsersList(first: 6) { postsByAuthorIdList { id } } }`, 1 + 6*(1+50)},
		{`{ allCommentsList(first: 6) { commentsByParentIdList { id } } }`, 1 + 6*(1+3)},
		{`{ allUsersList(first: 6) { prevAddresses { city } } }`, 1 + 6*(1+10)},
	} {
		doc, perr := parser.ParseQuery(&ast.Source{Input: tc.query})
		if perr != nil {
			t.Fatal(perr)
		}
		if errs := validator.ValidateWithRules(built.Schema, doc, nil); len(errs) > 0 {
			t.Fatal(errs)
		}
		if _, got := newMeasurer(doc.Fragments, nil, 50, built, 0, 0).measure(doc.Operations[0].SelectionSet); got != tc.want {
			t.Errorf("%s: cost %d, want %d", tc.query, got, tc.want)
		}
	}
}
