package schema_test

import (
	"strings"
	"testing"

	"github.com/suprbdev/pdbcore/introspect"
	"github.com/suprbdev/pdbcore/testutil"
	"github.com/suprbdev/pdbq/internal/inflect"
	"github.com/suprbdev/pdbq/internal/schema"
)

// TestFunctionConnections covers how set-returning functions are declared:
// lists with first and offset by default, connections over the returned
// table with schema.function_connections or a connection smart comment, and
// a parameter named like a paging argument winning over it.
func TestFunctionConnections(t *testing.T) {
	const (
		list = "searchPosts(term: String, first: Int, offset: Int): [Post!]!"
		conn = "searchPosts(term: String, first: Int, offset: Int, after: Cursor, filter: PostFilter): PostConnection!"
	)
	param := func(name string) func(*introspect.Function) {
		return func(f *introspect.Function) { f.Args[0].Name = name }
	}
	comment := func(c string) func(*introspect.Function) {
		return func(f *introspect.Function) { f.Comment = c }
	}
	for _, tc := range []struct {
		name   string
		on     bool
		mutate func(*introspect.Function)
		want   string
	}{
		{"list by default", false, nil, list},
		{"setting", true, nil, conn},
		{"tag", false, comment("@connection\nFinds posts."), conn},
		{"tag off", true, comment("@connection off"), list},
		{"parameter named after", true, param("after"), "searchPosts(after: String, first: Int, offset: Int): [Post!]!"},
		{"parameter named first", true, param("first"), "searchPosts(first: String): [Post!]!"},
		{"parameter named offset", false, param("offset"), "searchPosts(offset: String): [Post!]!"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cat := testutil.FixtureCatalog()
			for _, f := range cat.Functions {
				if f.Name == "search_posts" && tc.mutate != nil {
					tc.mutate(f)
				}
			}
			built, err := schema.New(cat, inflect.Default, schema.Options{
				FilterIndexedOnly: true, Functions: true, FunctionConnections: tc.on,
			}).Build()
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(built.SDL, "  "+tc.want+"\n") {
				t.Errorf("SDL lacks %q", tc.want)
			}
			recent := "recentPosts(n: Int, first: Int, offset: Int): [Post!]!"
			if tc.on {
				recent = "recentPosts(n: Int, first: Int, offset: Int, after: Cursor, filter: PostFilter): PostConnection!"
			}
			for _, want := range []string{recent, "tagWords(first: Int, offset: Int): [String!]!"} {
				if !strings.Contains(built.SDL, "  "+want+"\n") {
					t.Errorf("SDL lacks %q", want)
				}
			}
		})
	}
}
