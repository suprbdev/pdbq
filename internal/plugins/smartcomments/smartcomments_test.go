package smartcomments_test

import (
	"context"
	"strings"
	"testing"

	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/parser"
	"github.com/vektah/gqlparser/v2/validator"

	"github.com/suprbdev/pdbcore/introspect"
	"github.com/suprbdev/pdbcore/testutil"
	"github.com/suprbdev/pdbq/internal/compile"
	"github.com/suprbdev/pdbq/internal/plugin"
	"github.com/suprbdev/pdbq/internal/plugins/advancedfilters"
	"github.com/suprbdev/pdbq/internal/plugins/nestedmutations"
	"github.com/suprbdev/pdbq/internal/plugins/simplenames"
	"github.com/suprbdev/pdbq/internal/plugins/smartcomments"
	"github.com/suprbdev/pdbq/internal/schema"
)

// build runs the full pipeline (catalog hooks -> inflection -> schema hooks)
// over a fixture catalog mutated by prep, with the smart_comments plugin plus
// any extras registered.
func build(t *testing.T, prep func(*introspect.Catalog), extra ...plugin.Plugin) *schema.Built {
	t.Helper()
	cat := testutil.FixtureCatalog()
	if prep != nil {
		prep(cat)
	}
	reg := plugin.NewRegistry(append([]plugin.Plugin{smartcomments.New()}, extra...)...)
	if err := reg.TransformCatalog(context.Background(), nil, cat); err != nil {
		t.Fatal(err)
	}
	b := schema.New(cat, reg.Inflector(nil), schema.Options{
		FilterIndexedOnly: true,
		Functions:         true,
	})
	if err := reg.TransformSchema(context.Background(), nil, b); err != nil {
		t.Fatal(err)
	}
	built, err := b.Build()
	if err != nil {
		t.Fatal(err)
	}
	return built
}

func wantSDL(t *testing.T, sdl string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(sdl, w) {
			t.Errorf("SDL missing %q", w)
		}
	}
}

func rejectSDL(t *testing.T, sdl string, reject ...string) {
	t.Helper()
	for _, r := range reject {
		if strings.Contains(sdl, r) {
			t.Errorf("SDL must not contain %q", r)
		}
	}
}

func TestOmitTable(t *testing.T) {
	built := build(t, func(c *introspect.Catalog) {
		c.Table("public", "metrics").Comment = "@omit"
	})
	rejectSDL(t, built.SDL, "Metric", "allMetrics")
}

func TestOmitTableActions(t *testing.T) {
	built := build(t, func(c *introspect.Catalog) {
		c.Table("public", "users").Comment = "@omit update,delete"
		c.Table("public", "posts").Comment = "@omit all"
	})
	sdl := built.SDL
	wantSDL(t, sdl, "createUser(", "postById(")
	rejectSDL(t, sdl, "updateUserById(", "deleteUserById(", "allPosts(")
	// Backward relation survives @omit all.
	wantSDL(t, sdl, "postsByAuthorId(")
}

func TestOmitTableReadAndMany(t *testing.T) {
	built := build(t, func(c *introspect.Catalog) {
		c.Table("public", "posts").Comment = "@omit read,many"
	})
	sdl := built.SDL
	// No root entry points, no relation lists — but the type remains for the
	// forward relation and mutations.
	rejectSDL(t, sdl, "allPosts(", "postById(", "postsByAuthorId")
	wantSDL(t, sdl, "type Post ", "createPost(")
}

func TestOmitTableFilterAndOrder(t *testing.T) {
	built := build(t, func(c *introspect.Catalog) {
		c.Table("public", "posts").Comment = "@omit filter,order"
	}, advancedfilters.New(advancedfilters.DefaultSettings()))
	sdl := built.SDL
	rejectSDL(t, sdl, "PostFilter", "PostsOrderBy")
	// advanced_filters must not resurrect relation filters into a deleted input.
	rejectSDL(t, sdl, "PostToManyFilter")
	wantSDL(t, sdl, "UserFilter")
}

func TestOmitColumn(t *testing.T) {
	built := build(t, func(c *introspect.Catalog) {
		u := c.Table("public", "users")
		u.Column("settings").Comment = "@omit"
		u.Column("email").Comment = "@omit update"
		u.Column("balance").Comment = "@omit create,read"
	})
	sdl := built.SDL
	rejectSDL(t, sdl, "settings: JSON")
	// email still readable/creatable/filterable, not updatable.
	wantSDL(t, sdl, "email: String!", "email: StringFilter", "EMAIL_ASC")
	typ := sdlBlock(t, sdl, "input UserPatch {")
	if strings.Contains(typ, "email") {
		t.Errorf("UserPatch must not contain email:\n%s", typ)
	}
	create := sdlBlock(t, sdl, "input UserInput {")
	if strings.Contains(create, "balance") {
		t.Errorf("UserInput must not contain balance:\n%s", create)
	}
	user := sdlBlock(t, sdl, "type User implements Node {")
	if strings.Contains(user, "balance") {
		t.Errorf("type User must not contain balance:\n%s", user)
	}
}

// TestKeyOrderValues checks that the PRIMARY_KEY orderBy values follow
// @omit order on a key column, that a column renamed to primary_key keeps its
// own values, and that NATURAL does not keep an emptied enum alive.
func TestKeyOrderValues(t *testing.T) {
	built := build(t, nil)
	wantSDL(t, sdlBlock(t, built.SDL, "enum PostsOrderBy "), "NATURAL\n", "PRIMARY_KEY_ASC\n", "PRIMARY_KEY_DESC\n")

	built = build(t, func(c *introspect.Catalog) {
		c.Table("public", "posts").Column("id").Comment = "@omit order"
	})
	block := sdlBlock(t, built.SDL, "enum PostsOrderBy ")
	wantSDL(t, block, "NATURAL\n", "TITLE_ASC\n")
	rejectSDL(t, block, "PRIMARY_KEY")

	built = build(t, func(c *introspect.Catalog) {
		c.Table("public", "posts").Column("title").Comment = "@name primary_key"
	})
	if spec := built.OrderBy["PostsOrderBy"]["PRIMARY_KEY_DESC"]; spec.Column != "title" || spec.PrimaryKey {
		t.Errorf("PRIMARY_KEY_DESC of a renamed column: %+v", spec)
	}

	built = build(t, func(c *introspect.Catalog) {
		for _, col := range c.Table("public", "posts").Columns {
			col.Comment = "@omit order"
		}
	})
	rejectSDL(t, built.SDL, "enum PostsOrderBy ")
}

func TestNameTable(t *testing.T) {
	built := build(t, func(c *introspect.Catalog) {
		c.Table("public", "users").Comment = "@name customers\nA customer."
	})
	sdl := built.SDL
	wantSDL(t, sdl,
		"type Customer implements Node", "allCustomers(", "customerById(", "customerByEmail(",
		"CustomerFilter", "CustomersOrderBy", "createCustomer(", "CustomerInput",
		"customerByAuthorId: Customer", // forward relation retargets the renamed type
		`"""A customer."""`,            // tag line stripped from the description
	)
	rejectSDL(t, sdl, "type User ", "allUsers(", "@name")
}

func TestNameColumn(t *testing.T) {
	built := build(t, func(c *introspect.Catalog) {
		c.Table("public", "users").Column("mood").Comment = "@name vibe"
	})
	sdl := built.SDL
	wantSDL(t, sdl, "vibe: Mood", "vibe: MoodFilter", "VIBE_ASC", "VIBE_DESC")
	rejectSDL(t, sdl, "mood: MoodFilter", "MOOD_ASC")
	if strings.Contains(sdlBlock(t, sdl, "type User implements Node {"), "mood:") {
		t.Error("type User must not keep the old column name")
	}
}

func TestNameEnumAndFunction(t *testing.T) {
	built := build(t, func(c *introspect.Catalog) {
		c.Enum("public", "mood").Comment = "@name feeling"
		c.Functions[0].Comment = "@name findPosts" // search_posts
	})
	wantSDL(t, built.SDL, "enum Feeling", "mood: Feeling", "findPosts(")
	rejectSDL(t, built.SDL, "enum Mood", "searchPosts(")
}

// TestNameEnumTable: a table-backed enum (@enum table) carries its table
// comment, so @name renames it through the normal enum path and the tag lines
// are stripped from the description.
func TestNameEnumTable(t *testing.T) {
	built := build(t, func(c *introspect.Catalog) {
		c.Enum("public", "event_type").Comment = "@enum\n@name eventKind\nKind of event."
	})
	wantSDL(t, built.SDL, "enum EventKind", "typeCode: EventKind!", `"""Kind of event."""`)
	rejectSDL(t, built.SDL, "enum EventType", "@enum")
}

func TestEnumName(t *testing.T) {
	for _, comment := range []string{"@enum\n@enumName eventKind_v5", "@enum\n@name kinds\n@enumName eventKind_v5"} {
		built := build(t, func(c *introspect.Catalog) {
			c.Enum("public", "event_type").Comment = comment
		})
		wantSDL(t, built.SDL, "enum eventKind_v5", "typeCode: eventKind_v5!")
		rejectSDL(t, built.SDL, "enum EventType", "enum Kinds", "@enum")
	}
}

// keepEnumTable puts the fixture's event_type @enum table back in the catalog,
// as introspection leaves it with "@behavior +*".
func keepEnumTable(c *introspect.Catalog, comment string) {
	c.EnumByRef("public.event_type").Comment = comment
	c.Tables = append(c.Tables, &introspect.Table{
		Schema: "public", Name: "event_type", Kind: introspect.RelTable, Comment: comment,
		Columns: []*introspect.Column{
			{Name: "code", Position: 1, PGType: "text", TypeSchema: "pg_catalog", BaseTypeSchema: "pg_catalog", NotNull: true},
		},
		PrimaryKey: &introspect.Constraint{Name: "event_type_pkey", Columns: []string{"code"}},
		Privileges: introspect.Privileges{Select: true},
	})
}

// TestKeptEnumTableNames: the enum of a readable @enum table never shares the
// name of the table's object type.
func TestKeptEnumTableNames(t *testing.T) {
	for _, tc := range []struct{ tags, object, enum string }{
		{"", "EventType", "EventTypeEnum"},
		{"@name kind", "Kind", "KindEnum"},
		{"@name kinds", "Kind", "Kinds"},
		{"@enumName EventKind", "EventType", "EventKind"},
		{"@enumName EventType", "EventType", "EventTypeEnum"},
	} {
		built := build(t, func(c *introspect.Catalog) {
			keepEnumTable(c, "@enum\n@behavior +*\n"+tc.tags)
		})
		wantSDL(t, built.SDL, "type "+tc.object+" implements Node {", "enum "+tc.enum+" ", "typeCode: "+tc.enum+"!")
	}
}

func TestBehaviorOmitAll(t *testing.T) {
	built := build(t, func(c *introspect.Catalog) {
		c.Table("public", "comments").Comment = "@behavior -* +select"
		c.Table("public", "users").Column("email").Comment = "@behavior -*"
		c.Table("public", "places").ForeignKeys[0].Comment = "@behavior -*"
		c.Functions[0].Comment = "@behavior -*" // search_posts
	})
	wantSDL(t, built.SDL, "type Place implements Node {", "allPosts(")
	rejectSDL(t, built.SDL, "type Comment ", "allComments(", "email:", "placesByOwnerId", "searchPosts(")
}

func TestDeprecated(t *testing.T) {
	built := build(t, func(c *introspect.Catalog) {
		c.Table("public", "users").Column("balance").Comment = "@deprecated use credits\nLegacy balance."
		for _, f := range c.Functions {
			if f.Name == "users_post_count" {
				f.Comment = "@deprecated"
			}
		}
	})
	sdl := built.SDL
	wantSDL(t, sdl,
		`balance: BigInt! @deprecated(reason: "use credits")`,
		`postCount: BigInt @deprecated(reason: "No longer supported")`,
		`"""Legacy balance."""`,
	)
	rejectSDL(t, sdl, "@deprecated use credits")
}

func TestOmitFunction(t *testing.T) {
	built := build(t, func(c *introspect.Catalog) {
		c.Functions[0].Comment = "@omit" // search_posts
	})
	rejectSDL(t, built.SDL, "searchPosts")
}

func TestViewKeysAndRelations(t *testing.T) {
	built := build(t, func(c *introspect.Catalog) {
		m := c.Table("public", "metrics")
		m.Comment = "@primaryKey name\n@unique value\n@foreignKey (value) references users (id)"
		m.Column("value").Comment = "@notNull"
	})
	sdl := built.SDL
	wantSDL(t, sdl,
		"metricByName(", "metricByValue(", // logical PK + unique lookups
		"value: Int!",     // @notNull
		"user: User",      // forward relation from the logical FK
		"metricsByValue(", // backward relation on User
	)
	// nodeId requires the logical PK.
	if !strings.Contains(sdlBlock(t, sdl, "type Metric implements Node {"), "nodeId: ID!") {
		t.Error("Metric must implement Node via @primaryKey")
	}

	// The logical PK must compile: single-row lookup by key.
	stmt := compileRoot(t, built, `{ metricByName(name: "rps") { name value } }`)
	if !strings.Contains(stmt.SQL, `"name" = $1`) {
		t.Errorf("lookup must key on the logical PK:\n%s", stmt.SQL)
	}
}

func TestFieldNameOnForeignKey(t *testing.T) {
	built := build(t, func(c *introspect.Catalog) {
		c.Table("public", "posts").ForeignKeys[0].Comment = "@fieldName writer\n@foreignFieldName authored"
	}, advancedfilters.New(advancedfilters.DefaultSettings()))
	sdl := built.SDL
	wantSDL(t, sdl, "writer: User", "authored(", "writer: UserFilter", "authored: PostToManyFilter")
	rejectSDL(t, sdl, "userByAuthorId: User", "postsByAuthorId")
}

func TestForeignKeyNameSharedByTables(t *testing.T) {
	built := build(t, func(c *introspect.Catalog) {
		for table, comment := range map[string]string{
			"posts":  "@fieldName writer\n@foreignFieldName authored",
			"places": "@fieldName keeper\n@foreignFieldName venues",
		} {
			for _, fk := range c.Table("public", table).ForeignKeys {
				if fk.RefTable == "users" {
					fk.Name, fk.Comment = "user_fk", comment
				}
			}
		}
	}, advancedfilters.New(advancedfilters.DefaultSettings()))
	user := sdlBlock(t, built.SDL, "type User implements Node {")
	wantSDL(t, user, "authored(", "venues(")
	wantSDL(t, sdlBlock(t, built.SDL, "type Post implements Node {"), "writer: User")
	wantSDL(t, sdlBlock(t, built.SDL, "type Place implements Node {"), "keeper: User")
	wantSDL(t, built.SDL, "authored: PostToManyFilter", "venues: PlaceToManyFilter")
}

// TestOmitForeignKeyNameSharedByTables: an @omit on a foreign key holds for
// its own table only, whatever the tags of the key of the same name on another
// table, and in whichever order the tables are read.
func TestOmitForeignKeyNameSharedByTables(t *testing.T) {
	for _, tc := range []struct{ omitted, tagged, typ, omittedRel, taggedRel string }{
		{"posts", "places", "Post", "postsByAuthorId", "placesByOwnerId"},
		{"places", "posts", "Place", "placesByOwnerId", "postsByAuthorId"},
	} {
		for _, tag := range []string{"", "@omit many", "@omit filter"} {
			t.Run(tc.omitted+" "+tag, func(t *testing.T) {
				built := build(t, func(c *introspect.Catalog) {
					for table, comment := range map[string]string{tc.omitted: "@omit", tc.tagged: tag} {
						for _, fk := range c.Table("public", table).ForeignKeys {
							if fk.RefTable == "users" {
								fk.Name, fk.Comment = "user_fk", comment
							}
						}
					}
				}, advancedfilters.New(advancedfilters.DefaultSettings()))
				rejectSDL(t, built.SDL, tc.omittedRel)
				rejectSDL(t, sdlBlock(t, built.SDL, "type "+tc.typ+" implements Node {"), ": User")
				if tag != "@omit many" {
					wantSDL(t, sdlBlock(t, built.SDL, "type User implements Node {"), tc.taggedRel+"(")
				}
			})
		}
	}
}

func TestOmitManyOnForeignKey(t *testing.T) {
	built := build(t, func(c *introspect.Catalog) {
		c.Table("public", "posts").ForeignKeys[0].Comment = "@omit many"
	})
	wantSDL(t, built.SDL, "userByAuthorId: User")
	rejectSDL(t, built.SDL, "postsByAuthorId(")
}

func TestOmitForeignKey(t *testing.T) {
	built := build(t, func(c *introspect.Catalog) {
		c.Table("public", "posts").ForeignKeys[0].Comment = "@omit"
	}, advancedfilters.New(advancedfilters.DefaultSettings()))
	rejectSDL(t, built.SDL, "userByAuthorId: User", "postsByAuthorId", "PostToManyFilter")
}

func TestOmitUniqueConstraint(t *testing.T) {
	built := build(t, func(c *introspect.Catalog) {
		c.Table("public", "users").Uniques[0].Comment = "@omit"
	})
	rejectSDL(t, built.SDL, "userByEmail(")
	// Filterability persists via the backing unique index.
	wantSDL(t, built.SDL, "email: StringFilter")
}

func TestFilterableColumn(t *testing.T) {
	built := build(t, func(c *introspect.Catalog) {
		u := c.Table("public", "users")
		u.Column("full_name").Comment = "@filterable"
		u.Column("created_at").Comment = "@sortable\n@omit filter"
	})
	sdl := built.SDL
	wantSDL(t, sdl, "fullName: StringFilter", "FULL_NAME_ASC", "CREATED_AT_DESC")
	rejectSDL(t, sdl, "createdAt: DatetimeFilter")
}

func TestAdvancedFilterOmits(t *testing.T) {
	built := build(t, func(c *introspect.Catalog) {
		c.Table("public", "posts").ForeignKeys[0].Comment = "@omit filter"
		for _, f := range c.Functions {
			if f.Name == "users_post_count" {
				f.Comment = "@omit order"
			}
		}
	}, advancedfilters.New(advancedfilters.DefaultSettings()))
	sdl := built.SDL
	// Selection fields stay; only the filter surface goes.
	wantSDL(t, sdl, "userByAuthorId: User", "postsByAuthorId(", "postCount: BigIntFilter")
	rejectSDL(t, sdl, "userByAuthorId: UserFilter", "postsByAuthorId: PostToManyFilter", "POST_COUNT_ASC")
}

func TestAdvancedFilterOptIn(t *testing.T) {
	optIn := func(tags string) string {
		return build(t, func(c *introspect.Catalog) {
			for _, f := range c.Functions {
				if f.Name == "users_post_count" {
					f.Comment = tags
				}
			}
		}, advancedfilters.New(advancedfilters.Settings{Relations: true, Computed: true, RelationOrder: true, RelationsOptIn: true, ComputedOptIn: true})).SDL
	}
	sdl := optIn("@filterable\n@sortable")
	wantSDL(t, sdl, "postCount: BigIntFilter", "POST_COUNT_ASC")
	rejectSDL(t, sdl, "userByAuthorId: UserFilter", "PostToManyFilter")
	sdl = optIn("@filterable")
	wantSDL(t, sdl, "postCount: BigIntFilter")
	rejectSDL(t, sdl, "POST_COUNT_ASC")
	sdl = optIn("@sortable")
	wantSDL(t, sdl, "POST_COUNT_ASC")
	rejectSDL(t, sdl, "postCount: BigIntFilter")
	sdl = optIn("@behavior +filterBy +orderBy")
	wantSDL(t, sdl, "postCount: BigIntFilter", "POST_COUNT_ASC")
	rejectSDL(t, sdl, "userByAuthorId: UserFilter", "PostToManyFilter")
	sdl = optIn("@behavior +filterBy")
	wantSDL(t, sdl, "postCount: BigIntFilter")
	rejectSDL(t, sdl, "POST_COUNT_ASC")
	sdl = optIn("@behavior +orderBy")
	wantSDL(t, sdl, "POST_COUNT_ASC")
	rejectSDL(t, sdl, "postCount: BigIntFilter")
	sdl = optIn("@behavior -* +filterBy")
	rejectSDL(t, sdl, "postCount", "POST_COUNT_ASC")
}

func TestComposesWithOtherBuiltins(t *testing.T) {
	built := build(t, func(c *introspect.Catalog) {
		c.Table("public", "users").Comment = "@name customers"
		c.Table("public", "posts").ForeignKeys[0].Comment = "@fieldName writer\n@foreignFieldName authored"
	}, simplenames.New(simplenames.Settings{Enabled: true}), nestedmutations.New(nestedmutations.DefaultSettings()))
	sdl := built.SDL
	// @name feeds simple_names: short root fields derive from the new name.
	wantSDL(t, sdl, "customers(", "customer(", "updateCustomer(")
	rejectSDL(t, sdl, "allCustomers(", "users(")
	// @fieldName flows through the shared inflection, so the nested_mutations
	// input field aligns with the renamed selection field.
	if !strings.Contains(sdlBlock(t, sdl, "input PostInput {"), "writer:") {
		t.Error("nested_mutations input must use the @fieldName name")
	}
	wantSDL(t, sdl, "authored(")
}

// sdlBlock extracts one type/input block from the SDL for scoped assertions.
func sdlBlock(t *testing.T, sdl, header string) string {
	t.Helper()
	i := strings.Index(sdl, header)
	if i < 0 {
		t.Fatalf("SDL missing block %q", header)
	}
	rest := sdl[i:]
	end := strings.Index(rest, "\n}")
	if end < 0 {
		t.Fatalf("unterminated block %q", header)
	}
	return rest[:end]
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

func TestNestedMutationsHonorOmittedForeignKeyColumns(t *testing.T) {
	omit := func(action string) *schema.Built {
		return build(t, func(c *introspect.Catalog) {
			c.Table("public", "posts").Column("author_id").Comment = "@omit " + action
		}, nestedmutations.New(nestedmutations.DefaultSettings()))
	}
	sdl := omit("create").SDL
	if strings.Contains(sdlBlock(t, sdl, "input PostInput {"), "userByAuthorId:") {
		t.Error("PostInput must not set an omitted FK column through userByAuthorId")
	}
	if strings.Contains(sdlBlock(t, sdl, "input UserPostsByAuthorIdNestedInput {"), "create:") {
		t.Error("backward create must not fill an FK column omitted from the child create input")
	}
	wantSDL(t, sdlBlock(t, sdl, "input UserPostsByAuthorIdNestedInput {"), "connectById: [PostConnectByIdInput!]")
	wantSDL(t, sdlBlock(t, sdl, "input PostUserByAuthorIdNestedPatchInput {"), "connectById:", "updateById:")

	sdl = omit("update").SDL
	patch := sdlBlock(t, sdl, "input PostUserByAuthorIdNestedPatchInput {")
	rejectSDL(t, patch, "connectById:", "create:")
	wantSDL(t, patch, "updateById:", "deleteById:")
	bwd := sdlBlock(t, sdl, "input UserPostsByAuthorIdNestedPatchInput {")
	rejectSDL(t, bwd, "connectById:")
	wantSDL(t, bwd, "create:", "updateById:")
	wantSDL(t, sdlBlock(t, sdl, "input PostInput {"), "userByAuthorId: PostUserByAuthorIdNestedInput")
}

func TestOmitReadColumnLeavesRowInput(t *testing.T) {
	built := build(t, func(c *introspect.Catalog) {
		u := c.Table("public", "users")
		u.Column("settings").Comment = "@omit read"
		u.Column("email").Comment = "@omit create,update"
	})
	in := sdlBlock(t, built.SDL, "input UserRowInput {")
	if strings.Contains(in, "settings") || !strings.Contains(in, "email: String") || !strings.Contains(in, "id: Int") {
		t.Errorf("UserRowInput:\n%s", in)
	}
	wantSDL(t, built.SDL, "pickFirst(a: String, b: String): String", "userGreeting(greeting: String, u: UserRowInput): String")

	built = build(t, func(c *introspect.Catalog) {
		for _, col := range c.Table("public", "users").Columns {
			col.Comment = "@omit read"
		}
	})
	if strings.Contains(built.SDL, "input UserRowInput") {
		t.Error("UserRowInput without fields must be removed")
	}
	wantSDL(t, built.SDL, "userGreeting(greeting: String): String")
}
