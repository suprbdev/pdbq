package aggregates_test

import (
	"context"
	"strings"
	"testing"

	"github.com/suprbdev/pdbcore/introspect"
	"github.com/suprbdev/pdbcore/testutil"
	"github.com/suprbdev/pdbq/internal/inflect"
	"github.com/suprbdev/pdbq/internal/plugin"
	"github.com/suprbdev/pdbq/internal/plugins/advancedfilters"
	"github.com/suprbdev/pdbq/internal/plugins/aggregates"
	postgisplugin "github.com/suprbdev/pdbq/internal/plugins/postgis"
	"github.com/suprbdev/pdbq/internal/plugins/smartcomments"
	"github.com/suprbdev/pdbq/internal/schema"
)

// build builds cat with advanced_filters, postgis and, when withPlugin is
// set, the aggregates plugin configured by settings.
func build(t *testing.T, cat *introspect.Catalog, withPlugin bool, disabled map[string]bool, settings func(*aggregates.Settings)) *schema.Built {
	t.Helper()
	b := schema.New(cat, inflect.Default, schema.Options{FilterIndexedOnly: true, Functions: true})
	plugins := []plugin.Plugin{advancedfilters.New(advancedfilters.DefaultSettings()), postgisplugin.New(postgisplugin.DefaultSettings())}
	if withPlugin {
		s := aggregates.DefaultSettings()
		if settings != nil {
			settings(&s)
		}
		plugins = append(plugins, aggregates.New(s, false))
	}
	if err := plugin.NewRegistry(plugins...).TransformSchema(context.Background(), disabled, b); err != nil {
		t.Fatal(err)
	}
	built, err := b.Build()
	if err != nil {
		t.Fatal(err)
	}
	return built
}

func enabled(t *testing.T, cat *introspect.Catalog, settings func(*aggregates.Settings)) string {
	t.Helper()
	return build(t, cat, true, nil, func(s *aggregates.Settings) {
		s.Enabled = true
		if settings != nil {
			settings(s)
		}
	}).SDL
}

func enabledSettings() aggregates.Settings {
	s := aggregates.DefaultSettings()
	s.Enabled = true
	return s
}

func requireSDL(t *testing.T, sdl string, want, reject []string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(sdl, w) {
			t.Errorf("SDL missing %q", w)
		}
	}
	for _, r := range reject {
		if strings.Contains(sdl, r) {
			t.Errorf("SDL must not contain %q", r)
		}
	}
}

// TestDisabledByteIdentical asserts the opt-in contract: without
// enabled: true (and without @aggregates tags) the plugin leaves the schema
// byte-identical, as does disabling it by name.
func TestDisabledByteIdentical(t *testing.T) {
	base := build(t, testutil.FixtureCatalog(), false, nil, nil).SDL
	for name, sdl := range map[string]string{
		"default settings": build(t, testutil.FixtureCatalog(), true, nil, nil).SDL,
		"enabled: false":   build(t, testutil.FixtureCatalog(), true, nil, func(s *aggregates.Settings) { s.Enabled = false }).SDL,
		"plugins.disabled": build(t, testutil.FixtureCatalog(), true, map[string]bool{"aggregates": true}, func(s *aggregates.Settings) { s.Enabled = true }).SDL,
	} {
		if sdl != base {
			t.Errorf("%s: schema differs from the plugin-less schema", name)
		}
	}
	tagged := func() *introspect.Catalog { return tagTable(testutil.FixtureCatalog(), "posts", "@aggregates") }
	if build(t, tagged(), true, map[string]bool{"aggregates": true}, nil).SDL != build(t, tagged(), false, nil, nil).SDL {
		t.Error("plugins.disabled must win over an @aggregates tag")
	}
}

func TestSchemaSurface(t *testing.T) {
	sdl := enabled(t, testutil.FixtureCatalog(), nil)
	requireSDL(t, sdl, []string{
		"aggregates: PostAggregates",
		"groupedAggregates(\"\"\"The method to use when grouping `Post` for these aggregates.\"\"\" groupBy: [PostGroupBy!]!, \"\"\"Conditions on the grouped aggregates.\"\"\" having: PostHavingInput): [PostAggregates!]",
		"keys: [String]",
		"sum: PostSumAggregates",
		"distinctCount: PostDistinctCountAggregates",
		"stddevSample: PostStddevSampleAggregates",
		"variancePopulation: PostVariancePopulationAggregates",
		"type PostSumAggregates {\n  \"\"\"Sum of id across the matching connection.\"\"\"\n  id: BigInt!",
		"type UserSumAggregates {\n  \"\"\"Sum of id across the matching connection.\"\"\"\n  id: BigInt!\n  \"\"\"Sum of balance across the matching connection.\"\"\"\n  balance: BigFloat!",
		"type PostAverageAggregates {\n  \"\"\"Mean average of id across the matching connection.\"\"\"\n  id: BigFloat",
		"createdAt: Datetime",
		"enum PostGroupBy {\n  AUTHOR_ID\n  TITLE\n}",
		"input PostHavingInput {\n  and: [PostHavingInput!]\n  or: [PostHavingInput!]\n  not: PostHavingInput\n  sum: PostHavingSumInput",
		"input HavingBigIntFilter {\n  equalTo: BigInt",
		"input HavingIntFilter {\n  equalTo: Int",
		"POSTS_BY_AUTHOR_ID__COUNT_ASC",
		"POSTS_BY_AUTHOR_ID__SUM_ID_DESC",
		"POSTS_BY_AUTHOR_ID__DISTINCT_COUNT_TITLE_ASC",
		"POSTS_BY_AUTHOR_ID__STDDEV_SAMPLE_AUTHOR_ID_DESC",
		"aggregates: PostAggregatesFilter",
		"input PostAggregatesFilter {",
		"filter: PostFilter",
		"input PostSumAggregateFilter {\n  id: BigIntFilter",
		"stExtent: PlaceStExtentAggregates",
		"stCentroid: PlaceStCentroidAggregates",
		"type PlaceStCentroidAggregates {",
		"location: GeoJSON",
	}, []string{
		"PostSumAggregates {\n  \"\"\"Sum of title",
		"_ST_EXTENT_", "PlaceStExtentAggregateFilter", "PlaceHavingStExtentInput",
		"PlaceStUnionAggregates", "PlaceStCollectAggregates",
		"POSTS_BY_AUTHOR_ID__DISTINCT_COUNT_BODY_ASC",
	})
	requireSDL(t, sdl, []string{"enum UserGroupBy {\n  MOOD\n  SETTINGS\n  TAGS\n  MOODS\n}"}, nil)
}

// visitsCatalog is the fixture catalog plus public.visits, whose columns have
// the types groupBy derives values from (and some it does not).
func visitsCatalog() *introspect.Catalog {
	col := func(pos int, name, typ string) *introspect.Column {
		return &introspect.Column{Name: name, Position: pos, PGType: typ, TypeSchema: "pg_catalog"}
	}
	cat := testutil.FixtureCatalog()
	days := col(6, "days", "_date")
	days.IsArray = true
	cat.Tables = append(cat.Tables, &introspect.Table{
		Schema: "public", Name: "visits", Kind: introspect.RelTable,
		Columns: []*introspect.Column{
			col(1, "id", "int4"), col(2, "visited_on", "date"), col(3, "local_at", "timestamp"), col(4, "seen_at", "timestamptz"),
			col(5, "opens", "time"), days, col(7, "ref_on", "date"), col(8, "visited_on_day_of_week", "int4"),
		},
		PrimaryKey: &introspect.Constraint{Name: "visits_pkey", Columns: []string{"id"}},
		Uniques:    []*introspect.Constraint{{Name: "visits_ref_on_key", Columns: []string{"ref_on"}}},
		Indexes:    []*introspect.Index{{Name: "visits_pkey", Columns: []string{"id"}, Unique: true, Method: "btree"}},
	})
	return cat
}

// buildVisits builds cat with the smart_comments and aggregates plugins and
// the columns of public.visits in allow orderable.
func buildVisits(t *testing.T, cat *introspect.Catalog, allow ...string) *schema.Built {
	t.Helper()
	reg := plugin.NewRegistry(smartcomments.New(), aggregates.New(enabledSettings(), false))
	if err := reg.TransformCatalog(context.Background(), nil, cat); err != nil {
		t.Fatal(err)
	}
	b := schema.New(cat, reg.Inflector(nil), schema.Options{FilterIndexedOnly: true, AllowColumns: map[string][]string{"public.visits": allow}})
	if err := reg.TransformSchema(context.Background(), nil, b); err != nil {
		t.Fatal(err)
	}
	built, err := b.Build()
	if err != nil {
		t.Fatal(err)
	}
	return built
}

// TestCalendarDerivatives checks the groupBy values derived from each date
// and timestamp type, their SQL and the type of their keys.
func TestCalendarDerivatives(t *testing.T) {
	built := buildVisits(t, visitsCatalog(), "visited_on", "local_at", "seen_at", "opens", "days", "ref_on")
	const weekday = "  \"\"\"The day of the week, from 1 (Monday) to 7 (Sunday).\"\"\"\n"
	stamp := func(base string) string {
		return "  " + base + "\n  " + base + "_TRUNCATED_TO_HOUR\n  " + base + "_TRUNCATED_TO_DAY\n  " + base + "_TRUNCATED_TO_WEEK\n  " +
			base + "_TRUNCATED_TO_MONTH\n  " + base + "_TRUNCATED_TO_QUARTER\n  " + base + "_TRUNCATED_TO_YEAR\n" +
			weekday + "  " + base + "_DAY_OF_WEEK\n  \"\"\"The hour of the day, from 0 to 23.\"\"\"\n  " + base + "_HOUR_OF_DAY\n"
	}
	requireSDL(t, built.SDL, []string{
		"enum VisitGroupBy {\n  VISITED_ON\n  VISITED_ON_TRUNCATED_TO_WEEK\n  VISITED_ON_TRUNCATED_TO_MONTH\n" +
			"  VISITED_ON_TRUNCATED_TO_QUARTER\n  VISITED_ON_TRUNCATED_TO_YEAR\n" + weekday + "  VISITED_ON_DAY_OF_WEEK\n" +
			stamp("LOCAL_AT") + stamp("SEEN_AT") + "  OPENS\n  DAYS\n}",
	}, nil)
	for name, want := range map[string]struct{ sql, typ string }{
		"VISITED_ON":                      {"", "date"},
		"VISITED_ON_TRUNCATED_TO_WEEK":    {"date_trunc('week', x::timestamp)::date", "date"},
		"VISITED_ON_TRUNCATED_TO_MONTH":   {"date_trunc('month', x::timestamp)::date", "date"},
		"VISITED_ON_TRUNCATED_TO_QUARTER": {"date_trunc('quarter', x::timestamp)::date", "date"},
		"VISITED_ON_TRUNCATED_TO_YEAR":    {"date_trunc('year', x::timestamp)::date", "date"},
		"VISITED_ON_DAY_OF_WEEK":          {"extract(isodow FROM x)::int", "int4"},
		"LOCAL_AT_TRUNCATED_TO_HOUR":      {"date_trunc('hour', x)", "timestamp"},
		"LOCAL_AT_TRUNCATED_TO_WEEK":      {"date_trunc('week', x)", "timestamp"},
		"LOCAL_AT_HOUR_OF_DAY":            {"extract(hour FROM x)::int", "int4"},
		"SEEN_AT_TRUNCATED_TO_DAY":        {"date_trunc('day', x)", "timestamptz"},
		"SEEN_AT_TRUNCATED_TO_YEAR":       {"date_trunc('year', x)", "timestamptz"},
		"SEEN_AT_DAY_OF_WEEK":             {"extract(isodow FROM x)::int", "int4"},
	} {
		gb := built.GroupBy["VisitGroupBy"][name]
		if gb == nil {
			t.Errorf("%s: no binding", name)
			continue
		}
		sql := ""
		if gb.SQL != nil {
			sql = gb.SQL("x")
		}
		if typ := gb.ResultColumn().PGType; sql != want.sql || typ != want.typ {
			t.Errorf("%s = %q of type %s, want %q of type %s", name, sql, typ, want.sql, want.typ)
		}
	}
}

// TestCalendarDerivativePolicies checks that the derived values follow their
// column: they are gone with it (filters.indexed_only, @omit order, @behavior
// -groupBy), take its @name, and lose to a column value of the same name.
func TestCalendarDerivativePolicies(t *testing.T) {
	cat := visitsCatalog()
	visits := cat.Table("public", "visits")
	visits.Column("local_at").Comment = "@behavior -groupBy"
	visits.Column("seen_at").Comment = "@omit order"
	built := buildVisits(t, cat, "visited_on", "local_at", "seen_at", "visited_on_day_of_week")
	requireSDL(t, built.SDL, []string{
		"enum VisitGroupBy {\n  VISITED_ON\n  VISITED_ON_TRUNCATED_TO_WEEK\n  VISITED_ON_TRUNCATED_TO_MONTH\n" +
			"  VISITED_ON_TRUNCATED_TO_QUARTER\n  VISITED_ON_TRUNCATED_TO_YEAR\n  VISITED_ON_DAY_OF_WEEK\n}",
	}, nil)
	if gb := built.GroupBy["VisitGroupBy"]["VISITED_ON_DAY_OF_WEEK"]; gb == nil || gb.SQL != nil {
		t.Error("the visited_on_day_of_week column must keep its value over the derived one")
	}

	cat = visitsCatalog()
	cat.Table("public", "visits").Column("visited_on").Comment = "@name begins"
	requireSDL(t, buildVisits(t, cat, "visited_on").SDL, []string{"  BEGINS_TRUNCATED_TO_MONTH\n"}, []string{"VISITED_ON"})
	requireSDL(t, buildVisits(t, visitsCatalog()).SDL, []string{"type VisitAggregates {"}, []string{"VisitGroupBy"})
}

func TestSettings(t *testing.T) {
	sdl := enabled(t, testutil.FixtureCatalog(), func(s *aggregates.Settings) { s.Grouped, s.Order, s.Filters, s.Spatial = false, false, false, false })
	requireSDL(t, sdl, []string{"aggregates: PostAggregates"}, []string{
		"groupedAggregates(", "PostGroupBy", "PostHavingInput", "POSTS_BY_AUTHOR_ID__COUNT_ASC",
		"PostAggregatesFilter", "stExtent",
	})
}

// TestSmartTags covers per-table opt-in/out and per-column exclusion.
func TestSmartTags(t *testing.T) {
	cat := tagTable(testutil.FixtureCatalog(), "posts", "@aggregates")
	sdl := build(t, cat, true, nil, nil).SDL
	requireSDL(t, sdl, []string{"aggregates: PostAggregates", "POSTS_BY_AUTHOR_ID__COUNT_ASC"},
		[]string{"UserAggregates", "PlaceAggregates"})

	cat = tagTable(testutil.FixtureCatalog(), "posts", "@aggregates off")
	cat = tagTable(cat, "places", "@omit aggregates")
	cat = tagTable(cat, "users", "@behavior -aggregates:orderBy -groupedAggregates")
	sdl = enabled(t, cat, nil)
	requireSDL(t, sdl, []string{"aggregates: UserAggregates", "aggregates: CommentAggregates"},
		[]string{"PostAggregates", "PlaceAggregates", "UserGroupBy", "USERS_BY"})
	if strings.Contains(sdl, "POSTS_BY_AUTHOR_ID__COUNT") {
		t.Error("an opted-out child table must not drive relational ordering")
	}

	cat = testutil.FixtureCatalog()
	posts := cat.Table("public", "posts")
	posts.Column("author_id").Comment = "@omit aggregates"
	posts.Column("title").Comment = "@behavior -groupBy"
	sdl = enabled(t, cat, nil)
	requireSDL(t, sdl, []string{"POSTS_BY_AUTHOR_ID__DISTINCT_COUNT_TITLE_ASC", "Distinct count of title"},
		[]string{"POSTS_BY_AUTHOR_ID__SUM_AUTHOR_ID", "Sum of authorId", "PostGroupBy"})
}

// TestBindings checks the metadata the compiler reads.
func TestBindings(t *testing.T) {
	built := build(t, testutil.FixtureCatalog(), true, nil, func(s *aggregates.Settings) { s.Enabled, s.ScanCost = true, 7 })
	if m := built.Meta["PostConnection"]["aggregates"]; m == nil || m.Kind != schema.KindAggregates || m.ScanCost != 7 {
		t.Errorf("aggregates meta: %+v", m)
	}
	if m := built.Meta["PostConnection"]["groupedAggregates"]; m == nil || m.Kind != schema.KindGroupedAggregates {
		t.Errorf("groupedAggregates meta: %+v", m)
	}
	v := built.Meta["PostSumAggregates"]["id"]
	if v == nil || v.Kind != schema.KindAggregateValue || v.Aggregate.SQL(`t."id"`) != `coalesce(sum(t."id"), '0')` || v.Aggregate.ResultType != "int8" {
		t.Errorf("sum binding: %+v", v)
	}
	if a := built.InputAggregates["PostHavingSumInput"]["id"]; a == nil || a.Spec != "sum" {
		t.Errorf("having binding: %+v", a)
	}
	if a := built.InputAggregates["PostSumAggregateFilter"]["id"]; a == nil || a.Spec != "sum" {
		t.Errorf("relation filter binding: %+v", a)
	}
	spec := built.OrderBy["UsersOrderBy"]["POSTS_BY_AUTHOR_ID__COUNT_DESC"]
	if spec.Relation == nil || spec.Relation.Aggregate == nil || spec.Relation.Aggregate.SQL("") != "count(*)" || !spec.Desc {
		t.Errorf("count order binding: %+v", spec)
	}
	extent := built.Meta["PlaceStExtentAggregates"]["area"]
	if extent == nil || extent.Aggregate.SQL(`t."area"`) != `ST_SetSRID(ST_Extent(t."area"::geometry)::geometry, min(ST_SRID(t."area")))` {
		t.Errorf("unconstrained geography extent: %s", extent.Aggregate.SQL(`t."area"`))
	}
	if loc := built.Meta["PlaceStExtentAggregates"]["location"]; loc.Aggregate.SQL(`t."location"`) != `ST_SetSRID(ST_Extent(t."location")::geometry, 4326)` {
		t.Errorf("typmod SRID extent: %s", loc.Aggregate.SQL(`t."location"`))
	}
	if order := built.OrderBy["UsersOrderBy"]["POSTS_BY_AUTHOR_ID__SUM_ID_ASC"]; order.Relation == nil || order.Relation.Aggregate.Cost != 7 {
		t.Errorf("relational aggregate order cost: %+v", order.Relation)
	}
}

func tagTable(cat *introspect.Catalog, table, comment string) *introspect.Catalog {
	cat.Table("public", table).Comment = comment
	return cat
}

// TestTypedGeometry checks that spatial aggregates keep the GeoJSON scalar
// when spatial columns read as typed geometry objects.
func TestTypedGeometry(t *testing.T) {
	b := schema.New(testutil.FixtureCatalog(), inflect.Default, schema.Options{FilterIndexedOnly: true})
	reg := plugin.NewRegistry(postgisplugin.New(postgisplugin.Settings{Filters: true, Derived: true, Ordering: true, Projection: true, TypedGeometry: true}), aggregates.New(enabledSettings(), false))
	if err := reg.TransformSchema(context.Background(), nil, b); err != nil {
		t.Fatal(err)
	}
	built, err := b.Build()
	if err != nil {
		t.Fatal(err)
	}
	requireSDL(t, built.SDL, []string{"type PlaceStExtentAggregates {\n  \"\"\"Bounding box (ST_Extent) of location across the matching connection.\"\"\"\n  location: GeoJSON"}, nil)
}

func TestUnionCollect(t *testing.T) {
	built := build(t, testutil.FixtureCatalog(), true, nil, func(s *aggregates.Settings) { s.Enabled, s.SpatialUnionCollect, s.ScanCost = true, true, 3 })
	requireSDL(t, built.SDL, []string{"stUnion: PlaceStUnionAggregates", "stCollect: PlaceStCollectAggregates"}, nil)
	if m := built.Meta["PlaceStUnionAggregates"]["location"]; m == nil || m.ScanCost != 30 {
		t.Errorf("stUnion must carry 10x the scan cost: %+v", m)
	}
}

// TestColumnPolicies covers the column sets behind having, relational
// ordering/filtering and grouping: @omit filter / @omit order, money as
// numeric, the btree allowlist and derivative name collisions.
func TestColumnPolicies(t *testing.T) {
	cat := testutil.FixtureCatalog()
	posts := cat.Table("public", "posts")
	posts.Column("author_id").Comment = "@omit filter"
	posts.Column("title").Comment = "@omit order"
	users := cat.Table("public", "users")
	users.Columns = append(users.Columns,
		&introspect.Column{Name: "doc", Position: 20, PGType: "json", TypeSchema: "pg_catalog"},
		&introspect.Column{Name: "fee", Position: 21, PGType: "money", TypeSchema: "pg_catalog"},
		&introspect.Column{Name: "created_at_truncated_to_day", Position: 22, PGType: "text", TypeSchema: "pg_catalog"},
	)
	reg := plugin.NewRegistry(smartcomments.New(), advancedfilters.New(advancedfilters.DefaultSettings()), aggregates.New(enabledSettings(), false))
	if err := reg.TransformCatalog(context.Background(), nil, cat); err != nil {
		t.Fatal(err)
	}
	b := schema.New(cat, reg.Inflector(nil), schema.Options{
		FilterIndexedOnly: true,
		AllowColumns:      map[string][]string{"public.users": {"created_at", "doc", "fee", "created_at_truncated_to_day"}},
	})
	if err := reg.TransformSchema(context.Background(), nil, b); err != nil {
		t.Fatal(err)
	}
	built, err := b.Build()
	if err != nil {
		t.Fatal(err)
	}
	requireSDL(t, built.SDL, []string{
		"POSTS_BY_AUTHOR_ID__SUM_AUTHOR_ID_ASC",
		"input PostSumAggregateFilter {\n  id: BigIntFilter\n}",
		"input PostHavingSumInput {\n  id: HavingBigIntFilter\n}",
		"input PostDistinctCountAggregateFilter {\n  id: BigIntFilter\n  title: BigIntFilter",
		"fee: BigFloat!",
		"enum UserGroupBy {\n  MOOD\n  SETTINGS\n  TAGS\n  CREATED_AT\n  CREATED_AT_TRUNCATED_TO_HOUR\n  CREATED_AT_TRUNCATED_TO_WEEK\n  CREATED_AT_TRUNCATED_TO_MONTH\n  CREATED_AT_TRUNCATED_TO_QUARTER\n  CREATED_AT_TRUNCATED_TO_YEAR\n" +
			"  \"\"\"The day of the week, from 1 (Monday) to 7 (Sunday).\"\"\"\n  CREATED_AT_DAY_OF_WEEK\n" +
			"  \"\"\"The hour of the day, from 0 to 23.\"\"\"\n  CREATED_AT_HOUR_OF_DAY\n  MOODS\n  FEE\n  CREATED_AT_TRUNCATED_TO_DAY\n}",
	}, []string{
		"POSTS_BY_AUTHOR_ID__DISTINCT_COUNT_TITLE", "USER_BY_AUTHOR_ID__TITLE_ASC",
		"Distinct count of doc",
	})
	if gb := built.GroupBy["UserGroupBy"]["CREATED_AT_TRUNCATED_TO_DAY"]; gb == nil || gb.SQL != nil {
		t.Error("the created_at_truncated_to_day column must keep its value over the derivative")
	}
	if a := built.Meta["UserSumAggregates"]["fee"].Aggregate; a.ResultType != "numeric" || a.SQL("x") != "(coalesce(sum(x), '0'))::numeric" {
		t.Errorf("money sum: %s %s", a.ResultType, a.SQL("x"))
	}
}

func TestRelationsOptIn(t *testing.T) {
	for _, tag := range []string{"@sortable", "@behavior +orderBy"} {
		t.Run(tag, func(t *testing.T) { testRelationsOptIn(t, tag) })
	}
}

func testRelationsOptIn(t *testing.T, tag string) {
	cat := testutil.FixtureCatalog()
	for _, fk := range cat.Table("public", "places").ForeignKeys {
		fk.Comment = tag
	}
	for _, fk := range cat.Table("public", "comments").ForeignKeys {
		if fk.Name == "comments_post_id_fkey" {
			fk.Comment = "@omit many"
		}
	}
	b := schema.New(cat, inflect.Default, schema.Options{FilterIndexedOnly: true})
	if err := aggregates.New(enabledSettings(), true).TransformSchema(context.Background(), b); err != nil {
		t.Fatal(err)
	}
	built, err := b.Build()
	if err != nil {
		t.Fatal(err)
	}
	requireSDL(t, built.SDL, []string{"PLACES_BY_OWNER_ID__COUNT_ASC"}, []string{"POSTS_BY_AUTHOR_ID__COUNT_ASC", "COMMENTS_BY_POST_ID__COUNT_ASC"})
}

func TestHavingFilterNameClash(t *testing.T) {
	cat := testutil.FixtureCatalog()
	cat.Tables = append(cat.Tables, &introspect.Table{
		Schema: "public", Name: "having_big_int_filters", Kind: "r",
		Columns: []*introspect.Column{{Name: "id", Position: 1, PGType: "int4", TypeSchema: "pg_catalog", NotNull: true}},
	})
	sdl := enabled(t, cat, nil)
	requireSDL(t, sdl, []string{"type HavingBigIntFilter {", "input PostHavingMaxInput {\n  id: HavingIntFilter"},
		[]string{"input HavingBigIntFilter", "PostHavingSumInput"})
}

func TestHavingFilterCollidesWithTableFilter(t *testing.T) {
	cat := testutil.FixtureCatalog()
	cat.Tables = append(cat.Tables, &introspect.Table{
		Schema: "public", Name: "having_big_ints", Kind: "r",
		Columns:    []*introspect.Column{{Name: "id", Position: 1, PGType: "int4", TypeSchema: "pg_catalog", NotNull: true}},
		PrimaryKey: &introspect.Constraint{Name: "having_big_ints_pkey", Columns: []string{"id"}},
	})
	b := schema.New(cat, inflect.Default, schema.Options{FilterIndexedOnly: true})
	if err := aggregates.New(enabledSettings(), true).TransformSchema(context.Background(), b); err != nil {
		t.Fatal(err)
	}
	_, err := b.Build()
	if err == nil || !strings.Contains(err.Error(), "public.having_big_ints") || !strings.Contains(err.Error(), "HavingBigIntFilter") {
		t.Fatalf("Build error = %v, want the HavingBigIntFilter collision", err)
	}
}
