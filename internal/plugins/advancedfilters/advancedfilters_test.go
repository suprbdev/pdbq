package advancedfilters_test

import (
	"context"
	"encoding/base64"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"testing"

	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/parser"
	"github.com/vektah/gqlparser/v2/validator"

	"github.com/suprbdev/pdbcore/introspect"
	"github.com/suprbdev/pdbcore/testutil"
	"github.com/suprbdev/pdbq/internal/compile"
	"github.com/suprbdev/pdbq/internal/inflect"
	"github.com/suprbdev/pdbq/internal/plugin"
	"github.com/suprbdev/pdbq/internal/plugins/advancedfilters"
	"github.com/suprbdev/pdbq/internal/schema"
)

// setup builds the fixture schema with the plugin applied.
func setup(t *testing.T, settings func(*advancedfilters.Settings)) *schema.Built {
	return setupCatalog(t, settings, testutil.FixtureCatalog())
}

func setupCatalog(t *testing.T, settings func(*advancedfilters.Settings), cat *introspect.Catalog) *schema.Built {
	t.Helper()
	s := advancedfilters.DefaultSettings()
	if settings != nil {
		settings(&s)
	}
	b := schema.New(cat, inflect.Default, schema.Options{
		FilterIndexedOnly: true,
		Functions:         true,
	})
	reg := plugin.NewRegistry(advancedfilters.New(s))
	if err := reg.TransformSchema(context.Background(), nil, b); err != nil {
		t.Fatal(err)
	}
	built, err := b.Build()
	if err != nil {
		t.Fatal(err)
	}
	return built
}

func compileRoot(t *testing.T, built *schema.Built, query string) *compile.Statement {
	t.Helper()
	doc, perr := parser.ParseQuery(&ast.Source{Input: query})
	if perr != nil {
		t.Fatalf("parse: %v", perr)
	}
	if errs := validator.ValidateWithRules(built.Schema, doc, nil); len(errs) > 0 {
		t.Fatalf("validate: %v", errs)
	}
	op := doc.Operations[0]
	vars, verr := validator.VariableValues(built.Schema, op, nil)
	if verr != nil {
		t.Fatalf("vars: %v", verr)
	}
	stmt, err := compile.New(built).Compile(context.Background(), &compile.Request{
		Field:    op.SelectionSet[0].(*ast.Field),
		Vars:     vars,
		Built:    built,
		MaxDepth: 15,
	})
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	return stmt
}

func TestSchemaSurface(t *testing.T) {
	built := setup(t, nil)
	sdl := built.SDL

	for _, want := range []string{
		"userByAuthorId: UserFilter",        // forward relation on PostFilter
		"userByAuthorIdExists: Boolean",     // forward existence variant
		"postsByAuthorId: PostToManyFilter", // reverse relation on UserFilter
		"postsByAuthorIdExists: Boolean",    // reverse existence variant
		"some: PostFilter",                  // quantifier wrapper
		"postCount: BigIntFilter",           // computed filter (int8 -> BigInt)
		"POST_COUNT_ASC",                    // computed ordering
		"POST_COUNT_DESC",
		"USER_BY_AUTHOR_ID__EMAIL_ASC",   // forward relational ordering
		"POSTS_BY_AUTHOR_ID__TITLE_DESC", // reverse relational ordering
	} {
		if !strings.Contains(sdl, want) {
			t.Errorf("SDL missing %q", want)
		}
	}
	// posts_excerpt takes an argument without a default: not filterable/orderable;
	// full_name/body are not indexed, so indexed-only drops their relational
	// order values like the tables' own.
	for _, reject := range []string{
		"excerpt: StringFilter", "EXCERPT_ASC",
		"USER_BY_AUTHOR_ID__FULL_NAME_ASC", "POSTS_BY_AUTHOR_ID__BODY_ASC",
	} {
		if strings.Contains(sdl, reject) {
			t.Errorf("SDL must not contain %q", reject)
		}
	}
}

func TestSettingsToggles(t *testing.T) {
	built := setup(t, func(s *advancedfilters.Settings) { s.Relations = false })
	if strings.Contains(built.SDL, "PostToManyFilter") {
		t.Error("relations: false must drop relation filter fields")
	}
	if !strings.Contains(built.SDL, "postCount: BigIntFilter") {
		t.Error("relations: false must keep computed filters")
	}

	built = setup(t, func(s *advancedfilters.Settings) { s.Computed = false })
	if strings.Contains(built.SDL, "POST_COUNT_ASC") {
		t.Error("computed: false must drop computed orderBy values")
	}
	if !strings.Contains(built.SDL, "userByAuthorId: UserFilter") {
		t.Error("computed: false must keep relation filters")
	}

	built = setup(t, func(s *advancedfilters.Settings) { s.RelationOrder = false })
	if strings.Contains(built.SDL, "USER_BY_AUTHOR_ID__EMAIL_ASC") {
		t.Error("relation_order: false must drop relational orderBy values")
	}
	if !strings.Contains(built.SDL, "userByAuthorId: UserFilter") {
		t.Error("relation_order: false must keep relation filters")
	}

	built = setup(t, func(s *advancedfilters.Settings) { s.Relations = false })
	if strings.Contains(built.SDL, "USER_BY_AUTHOR_ID__EMAIL_ASC") {
		t.Error("relations: false must drop relational orderBy values too")
	}
}

// Smart comments are honored straight off the catalog, independent of the
// smart_comments plugin.
func TestSmartCommentTags(t *testing.T) {
	cat := testutil.FixtureCatalog()
	cat.Table("public", "posts").ForeignKeys[0].Comment = "@omit filter"
	built := setupCatalog(t, nil, cat)
	if strings.Contains(built.SDL, "userByAuthorId: UserFilter") || strings.Contains(built.SDL, "PostToManyFilter") {
		t.Error("@omit filter on a FK must drop both relation filter directions")
	}

	cat = testutil.FixtureCatalog()
	built = setupCatalog(t, func(s *advancedfilters.Settings) { s.RelationsOptIn, s.ComputedOptIn = true, true }, cat)
	for _, reject := range []string{"userByAuthorId: UserFilter", "postCount: BigIntFilter", "POST_COUNT_ASC"} {
		if strings.Contains(built.SDL, reject) {
			t.Errorf("opt-in mode must suppress untagged surface %q", reject)
		}
	}

	cat = testutil.FixtureCatalog()
	cat.Table("public", "posts").ForeignKeys[0].Comment = "@filterable"
	built = setupCatalog(t, func(s *advancedfilters.Settings) { s.RelationsOptIn = true }, cat)
	if !strings.Contains(built.SDL, "userByAuthorId: UserFilter") {
		t.Error("@filterable must opt a FK into relations_opt_in mode")
	}
}

func TestForwardRelationFilter(t *testing.T) {
	built := setup(t, nil)
	stmt := compileRoot(t, built, `{
		allPosts(filter: {userByAuthorId: {email: {equalTo: "ada@example.com"}}}) { nodes { id } }
	}`)
	sql := stmt.SQL
	for _, want := range []string{
		`EXISTS (SELECT 1 FROM "public"."users" AS`,
		`."id" = `, // join on FK ref column
		`."email" = $`,
	} {
		if !strings.Contains(sql, want) {
			t.Errorf("SQL missing %q:\n%s", want, sql)
		}
	}
	if strings.Contains(sql, "ada@example.com") {
		t.Errorf("literal leaked into SQL:\n%s", sql)
	}
}

func TestBackwardRelationQuantifiers(t *testing.T) {
	built := setup(t, nil)
	stmt := compileRoot(t, built, `{
		allUsers(filter: {postsByAuthorId: {
			some:  {title: {startsWith: "A"}}
			none:  {title: {equalTo: "x"}}
			every: {title: {notEqualTo: "draft"}}
		}}) { nodes { id } }
	}`)
	sql := stmt.SQL
	if got := strings.Count(sql, `EXISTS (SELECT 1 FROM "public"."posts" AS`); got != 3 {
		t.Errorf("want 3 EXISTS subqueries, got %d:\n%s", got, sql)
	}
	if got := strings.Count(sql, "NOT EXISTS"); got != 2 {
		t.Errorf("want 2 NOT EXISTS (none + every), got %d:\n%s", got, sql)
	}
	if !strings.Contains(sql, "AND NOT (") {
		t.Errorf("every must negate the inner condition:\n%s", sql)
	}
}

func TestRelationExistenceFilter(t *testing.T) {
	built := setup(t, nil)

	plain := compileRoot(t, built, `{
		allUsers { nodes { id } }
	}`)
	stmt := compileRoot(t, built, `{
		allUsers(filter: {postsByAuthorIdExists: true}) { nodes { id } }
	}`)
	if !strings.Contains(stmt.SQL, `EXISTS (SELECT 1 FROM "public"."posts" AS`) {
		t.Errorf("exist: true missing EXISTS:\n%s", stmt.SQL)
	}
	if strings.Contains(stmt.SQL, "NOT EXISTS") {
		t.Errorf("exist: true must not compile to NOT EXISTS:\n%s", stmt.SQL)
	}
	if len(stmt.Args) != len(plain.Args) {
		t.Errorf("bare existence filter must not add parameters: %v vs %v", stmt.Args, plain.Args)
	}

	stmt = compileRoot(t, built, `{
		allUsers(filter: {postsByAuthorIdExists: false}) { nodes { id } }
	}`)
	if !strings.Contains(stmt.SQL, `NOT EXISTS (SELECT 1 FROM "public"."posts" AS`) {
		t.Errorf("exist: false missing NOT EXISTS:\n%s", stmt.SQL)
	}

	stmt = compileRoot(t, built, `{
		allPosts(filter: {userByAuthorIdExists: false}) { nodes { id } }
	}`)
	if !strings.Contains(stmt.SQL, `NOT EXISTS (SELECT 1 FROM "public"."users" AS`) {
		t.Errorf("forward exists: false missing NOT EXISTS:\n%s", stmt.SQL)
	}
}

func TestNestedRelationFilter(t *testing.T) {
	built := setup(t, nil)
	// Two levels: users having a post whose author (self-join back) matches.
	stmt := compileRoot(t, built, `{
		allUsers(filter: {postsByAuthorId: {some: {userByAuthorId: {mood: {equalTo: HAPPY}}}}}) { nodes { id } }
	}`)
	if got := strings.Count(stmt.SQL, "EXISTS (SELECT 1 FROM"); got != 2 {
		t.Errorf("want 2 nested EXISTS, got %d:\n%s", got, stmt.SQL)
	}
	// Enum coerced to its PG label as a parameter.
	found := false
	for _, a := range stmt.Args {
		if a == "happy" {
			found = true
		}
	}
	if !found {
		t.Errorf("enum arg not coerced: %v", stmt.Args)
	}
}

func TestForwardRelationOrder(t *testing.T) {
	built := setup(t, nil)
	stmt := compileRoot(t, built, `{
		allPosts(orderBy: [USER_BY_AUTHOR_ID__EMAIL_ASC], first: 5) { nodes { id } }
	}`)
	sql := stmt.SQL
	if !strings.Contains(sql, `(SELECT __ro."email" FROM "public"."users" AS __ro WHERE __ro."id" = `) {
		t.Errorf("SQL missing forward relational order subquery:\n%s", sql)
	}
	if strings.Contains(sql, "MIN(") || strings.Contains(sql, "MAX(") {
		t.Errorf("forward relational order must not aggregate:\n%s", sql)
	}
	// PK tiebreaker still appended.
	if !strings.Contains(sql, `."id" ASC`) {
		t.Errorf("SQL missing PK tiebreaker:\n%s", sql)
	}
}

func TestBackwardRelationOrder(t *testing.T) {
	built := setup(t, nil)
	stmt := compileRoot(t, built, `{
		allUsers(orderBy: [POSTS_BY_AUTHOR_ID__TITLE_DESC], first: 5) { nodes { id } }
	}`)
	if !strings.Contains(stmt.SQL, `(SELECT MAX(__ro."title") FROM "public"."posts" AS __ro WHERE __ro."author_id" = `) {
		t.Errorf("DESC must aggregate with MAX:\n%s", stmt.SQL)
	}

	stmt = compileRoot(t, built, `{
		allUsers(orderBy: [POSTS_BY_AUTHOR_ID__TITLE_ASC], first: 5) { nodes { id } }
	}`)
	if !strings.Contains(stmt.SQL, `(SELECT MIN(__ro."title") FROM "public"."posts" AS __ro WHERE __ro."author_id" = `) {
		t.Errorf("ASC must aggregate with MIN:\n%s", stmt.SQL)
	}
}

func TestRelationOrderWithKeysetCursor(t *testing.T) {
	built := setup(t, nil)
	cursor := base64.StdEncoding.EncodeToString([]byte(`["Post",1]`))
	stmt := compileRoot(t, built, fmt.Sprintf(`{
		allPosts(orderBy: [USER_BY_AUTHOR_ID__EMAIL_ASC], first: 2, after: %q) {
			nodes { id }
			pageInfo { hasNextPage endCursor }
		}
	}`, cursor))
	sql := stmt.SQL
	// The anchor subquery must evaluate the relational expression for the
	// cursor row, and the keyset predicate must compare it null-safely.
	if !strings.Contains(sql, `WHERE __ro."id" = __a.`) {
		t.Errorf("anchor missing relational expression over the anchor row:\n%s", sql)
	}
	if !strings.Contains(sql, "IS NOT DISTINCT FROM") {
		t.Errorf("relational keyset predicate must use null-safe equality:\n%s", sql)
	}
}

func TestRelationOrderSmartComments(t *testing.T) {
	cat := testutil.FixtureCatalog()
	cat.Table("public", "posts").ForeignKeys[0].Comment = "@omit order"
	built := setupCatalog(t, nil, cat)
	if strings.Contains(built.SDL, "USER_BY_AUTHOR_ID__EMAIL_ASC") || strings.Contains(built.SDL, "POSTS_BY_AUTHOR_ID__TITLE_ASC") {
		t.Error("@omit order on a FK must drop both relational order directions")
	}
	if !strings.Contains(built.SDL, "userByAuthorId: UserFilter") {
		t.Error("@omit order must keep the relation filter fields")
	}
}

func TestComputedFilterAndOrder(t *testing.T) {
	built := setup(t, nil)
	stmt := compileRoot(t, built, `{
		allUsers(filter: {postCount: {greaterThan: "1"}}, orderBy: [POST_COUNT_DESC], first: 2) {
			nodes { id }
		}
	}`)
	sql := stmt.SQL
	call := `"public"."users_post_count"(ROW(`
	if !strings.Contains(sql, call+"") {
		t.Errorf("SQL missing computed call:\n%s", sql)
	}
	if !strings.Contains(sql, ") > $") {
		t.Errorf("SQL missing computed comparison:\n%s", sql)
	}
	if !strings.Contains(sql, "DESC") || !strings.Contains(sql, `ORDER BY "public"."users_post_count"(ROW(`) {
		t.Errorf("SQL missing computed ORDER BY:\n%s", sql)
	}
	// PK tiebreaker still appended.
	if !strings.Contains(sql, `."id" ASC`) {
		t.Errorf("SQL missing PK tiebreaker:\n%s", sql)
	}
}

// computedOn returns a stable text function of a posts row and args.
func computedOn(name, comment string, args ...introspect.FuncArg) *introspect.Function {
	row := introspect.FuncArg{Name: "p", PGType: "posts", TypeSchema: "public", Mode: introspect.ArgModeIn}
	return &introspect.Function{
		Schema: "public", Name: name, Comment: comment, Args: append([]introspect.FuncArg{row}, args...),
		ReturnType: "text", ReturnTypeSchema: "pg_catalog", Volatility: introspect.VolatilityStable,
	}
}

func intArg(name string, hasDefault bool) introspect.FuncArg {
	return introspect.FuncArg{Name: name, PGType: "int4", TypeSchema: "pg_catalog", Mode: introspect.ArgModeIn, HasDefault: hasDefault}
}

func TestComputedWithDefaultedArguments(t *testing.T) {
	cat := testutil.FixtureCatalog()
	cat.Functions = append(cat.Functions,
		computedOn("posts_teaser", "", intArg("len", true), intArg("skip", true)),
		computedOn("posts_partial", "", intArg("len", false), intArg("skip", true)),
		computedOn("posts_twice", ""),
		computedOn("posts_twice", "", intArg("len", true)),
	)
	built := setupCatalog(t, nil, cat)
	for _, want := range []string{"teaser: StringFilter", "TEASER_ASC", "TEASER_DESC"} {
		if !strings.Contains(built.SDL, want) {
			t.Errorf("SDL missing %q", want)
		}
	}
	for _, reject := range []string{"partial: StringFilter", "PARTIAL_ASC"} {
		if strings.Contains(built.SDL, reject) {
			t.Errorf("SDL must not contain %q", reject)
		}
	}
	stmt := compileRoot(t, built, `{
		allPosts(filter: {teaser: {startsWith: "a"}}, orderBy: [TEASER_ASC], first: 2) {
			nodes { teaser(len: 3) }
		}
	}`)
	if want := `ORDER BY "public"."posts_teaser"(ROW(`; !strings.Contains(stmt.SQL, want) {
		t.Errorf("SQL missing %q:\n%s", want, stmt.SQL)
	}
	if n := strings.Count(stmt.SQL, `"len" =>`); n != 1 {
		t.Errorf("the field's argument appears %d times, want only in the selected field:\n%s", n, stmt.SQL)
	}
}

func TestComputedTaggedButNotExposedWarns(t *testing.T) {
	tagged := func(name, comment string, change func(*introspect.Function), args ...introspect.FuncArg) *introspect.Function {
		f := computedOn(name, comment, args...)
		if change != nil {
			change(f)
		}
		return f
	}
	cat := testutil.FixtureCatalog()
	cat.Functions = append(cat.Functions,
		tagged("posts_a", "@filterable", nil, intArg("len", false)),
		tagged("posts_b", "@behavior +orderBy", func(f *introspect.Function) { f.Volatility = introspect.VolatilityVolatile }),
		tagged("posts_c", "@sortable", func(f *introspect.Function) { f.ReturnsSet = true }),
		tagged("posts_d", "@behavior +filterBy", func(f *introspect.Function) { f.ReturnType = "_text" }),
		tagged("posts_e", "@filterable", func(f *introspect.Function) { f.Args = nil }),
		tagged("posts_f", "@filterable", nil, intArg("len", true)),
		tagged("posts_f", "", nil, intArg("skip", true), intArg("len", true)),
		tagged("posts_ok", "@filterable\n@sortable", nil, intArg("len", true)),
		tagged("posts_untagged", "", nil, intArg("len", false)),
	)
	var logs strings.Builder
	b := schema.New(cat, inflect.Default, schema.Options{
		FilterIndexedOnly: true, Functions: true, Logger: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})),
	})
	reg := plugin.NewRegistry(advancedfilters.New(advancedfilters.DefaultSettings()))
	if err := reg.TransformSchema(context.Background(), nil, b); err != nil {
		t.Fatal(err)
	}
	for name, reason := range map[string]string{
		"posts_a": "an argument after the row has no default",
		"posts_b": "it is volatile",
		"posts_c": "it returns a set",
		"posts_d": "it does not return a scalar",
		"posts_e": "its first argument is not a row of an exposed table",
		"posts_f": "an overload can be called with the row alone too",
	} {
		if !regexp.MustCompile(reason + `" function=public\.` + name + `\n`).MatchString(logs.String()) {
			t.Errorf("no warning %q for %s in:\n%s", reason, name, logs.String())
		}
	}
	for _, name := range []string{"posts_ok", "posts_untagged"} {
		if strings.Contains(logs.String(), name) {
			t.Errorf("unexpected warning for %s:\n%s", name, logs.String())
		}
	}
}

func TestComputedOrderWithKeysetCursor(t *testing.T) {
	built := setup(t, nil)
	cursor := base64.StdEncoding.EncodeToString([]byte(`["User",1]`))
	stmt := compileRoot(t, built, fmt.Sprintf(`{
		allUsers(orderBy: [POST_COUNT_ASC], first: 2, after: %q) {
			nodes { id }
			pageInfo { hasNextPage endCursor }
		}
	}`, cursor))
	sql := stmt.SQL
	// The anchor subquery must evaluate the computed expression for the
	// cursor row, and the keyset predicate must compare it (nullable form).
	if !strings.Contains(sql, `"public"."users_post_count"(ROW(__a.`) {
		t.Errorf("anchor missing computed expression:\n%s", sql)
	}
	if !strings.Contains(sql, "IS NOT DISTINCT FROM") {
		t.Errorf("computed keyset predicate must use null-safe equality:\n%s", sql)
	}
}

func TestRelationFilterOnBackwardRelationField(t *testing.T) {
	built := setup(t, nil)
	// Relation filter applied inside a nested child connection.
	stmt := compileRoot(t, built, `{
		userById(id: 1) {
			postsByAuthorId(filter: {userByAuthorId: {email: {equalTo: "x"}}}) { nodes { id } }
		}
	}`)
	if !strings.Contains(stmt.SQL, `EXISTS (SELECT 1 FROM "public"."users" AS`) {
		t.Errorf("nested connection filter missing EXISTS:\n%s", stmt.SQL)
	}
}
