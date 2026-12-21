package compile_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/suprbdev/pdbcore/introspect"
	"github.com/suprbdev/pdbcore/testutil"
	"github.com/suprbdev/pdbq/internal/plugin"
	"github.com/suprbdev/pdbq/internal/plugins/smartcomments"
	"github.com/suprbdev/pdbq/internal/schema"
)

const postMatchKey = "@foreignKey (post_id) references posts (id)|@fieldName post"

// compositeRelCatalog is the fixture plus the composite post_match, whose
// comment is given, the composite match_group nesting it, and stable and
// volatile functions returning them.
func compositeRelCatalog(comment string) *introspect.Catalog {
	cat := testutil.FixtureCatalog()
	col := func(pos int, name, typ, typeSchema string) *introspect.Column {
		return &introspect.Column{Name: name, Position: pos, PGType: typ, TypeSchema: typeSchema, BaseTypeSchema: typeSchema}
	}
	cat.Composites = append(cat.Composites, &introspect.Composite{
		Schema: "public", Name: "post_match", Comment: comment,
		Fields: []*introspect.Column{col(1, "post_id", "int4", "pg_catalog"), col(2, "score", "float8", "pg_catalog")},
	}, &introspect.Composite{
		Schema: "public", Name: "match_group",
		Fields: []*introspect.Column{col(1, "label", "text", "pg_catalog"), col(2, "best", "post_match", "public")},
	})
	fn := func(name, ret string, set bool, vol introspect.Volatility, args ...introspect.FuncArg) *introspect.Function {
		return &introspect.Function{
			Schema: "public", Name: name, Args: args, Volatility: vol,
			ReturnType: ret, ReturnTypeSchema: "public", ReturnsSet: set,
		}
	}
	stable, volatile := introspect.VolatilityStable, introspect.VolatilityVolatile
	out := fn("record_out", "record", false, volatile)
	out.ReturnTypeSchema = "pg_catalog"
	out.ReturnColumns = []introspect.FuncArg{
		{Name: "n", PGType: "int4", TypeSchema: "pg_catalog", Mode: introspect.ArgModeOut},
		{Name: "hit", PGType: "post_match", TypeSchema: "public", Mode: introspect.ArgModeOut},
	}
	cat.Functions = append(cat.Functions,
		fn("match_posts", "post_match", true, stable),
		fn("best_match", "post_match", false, stable),
		fn("match_list", "_post_match", false, stable),
		fn("match_group", "match_group", false, stable),
		fn("posts_closest", "post_match", false, stable, introspect.FuncArg{Name: "p", PGType: "posts", TypeSchema: "public", Mode: introspect.ArgModeIn}),
		fn("record_match", "post_match", false, volatile, introspect.FuncArg{Name: "post_id", PGType: "int4", TypeSchema: "pg_catalog", Mode: introspect.ArgModeIn}),
		fn("record_matches", "post_match", true, volatile),
		out,
	)
	return cat
}

func buildCompositeRel(t testing.TB, cat *introspect.Catalog) (*schema.Built, error) {
	t.Helper()
	reg := plugin.NewRegistry(smartcomments.New())
	if err := reg.TransformCatalog(context.Background(), nil, cat); err != nil {
		t.Fatalf("catalog hooks: %v", err)
	}
	b := schema.New(cat, reg.Inflector(nil), schema.Options{FilterIndexedOnly: true, Functions: true})
	if err := reg.TransformSchema(context.Background(), nil, b); err != nil {
		t.Fatalf("plugins: %v", err)
	}
	return b.Build()
}

func TestCompositeRelationSchema(t *testing.T) {
	built, err := buildCompositeRel(t, compositeRelCatalog(postMatchKey))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := sdlFields(sdlBody(built.SDL, "PostMatch")), []string{"postId", "score", "post"}; !slices.Equal(got, want) {
		t.Errorf("PostMatch = %q, want %q", got, want)
	}
	if body := sdlBody(built.SDL, "Post"); strings.Contains(body, "PostMatch!") || strings.Contains(body, "postMatches") {
		t.Errorf("the referenced table must not get a relation back:\n%s", body)
	}
	if strings.Contains(built.SDL, "input PostMatchInput {\n  postId: Int\n  score: Float\n  post") {
		t.Error("the relation must not be part of the input type")
	}

	built, err = buildCompositeRel(t, compositeRelCatalog(strings.TrimSuffix(postMatchKey, "|@fieldName post")))
	if err != nil {
		t.Fatal(err)
	}
	if body := sdlBody(built.SDL, "PostMatch"); !strings.Contains(body, "postByPostId: Post") {
		t.Errorf("default relation name missing:\n%s", body)
	}

	cat := compositeRelCatalog(postMatchKey)
	cat.Table("public", "posts").Comment = "@omit"
	if built, err = buildCompositeRel(t, cat); err != nil {
		t.Fatal(err)
	}
	if body := sdlBody(built.SDL, "PostMatch"); strings.Contains(body, "post:") {
		t.Errorf("a relation to an omitted table must not exist:\n%s", body)
	}

	_, err = buildCompositeRel(t, compositeRelCatalog(strings.Replace(postMatchKey, "@fieldName post", "@fieldName score", 1)))
	if err == nil || !strings.Contains(err.Error(), `relation field "score"`) || !strings.Contains(err.Error(), "an attribute field") {
		t.Errorf("err = %v, want a naming conflict", err)
	}
}
