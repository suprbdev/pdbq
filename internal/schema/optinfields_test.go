package schema_test

import (
	"context"
	"strings"
	"testing"

	"github.com/suprbdev/pdbcore/introspect"
	"github.com/suprbdev/pdbcore/testutil"
	"github.com/suprbdev/pdbq/internal/plugin"
	"github.com/suprbdev/pdbq/internal/plugins/simplenames"
	"github.com/suprbdev/pdbq/internal/plugins/smartcomments"
	"github.com/suprbdev/pdbq/internal/schema"
)

// buildOptIn builds the fixture catalog changed by prep with opts, through
// smart_comments and simple_names (enabled when simple).
func buildOptIn(t *testing.T, opts schema.Options, simple bool, prep func(*introspect.Catalog)) (*schema.Built, error) {
	t.Helper()
	cat := testutil.FixtureCatalog()
	if prep != nil {
		prep(cat)
	}
	reg := plugin.NewRegistry(smartcomments.New(), simplenames.New(simplenames.Settings{Enabled: simple}))
	if err := reg.TransformCatalog(context.Background(), nil, cat); err != nil {
		t.Fatal(err)
	}
	opts.FilterIndexedOnly, opts.Functions = true, true
	b := schema.New(cat, reg.Inflector(nil), opts)
	if err := reg.TransformSchema(context.Background(), nil, b); err != nil {
		t.Fatal(err)
	}
	return b.Build()
}

// requireOptIn builds with buildOptIn and checks which fields, written as
// they start in the SDL, the schema has.
func requireOptIn(t *testing.T, opts schema.Options, simple bool, prep func(*introspect.Catalog), want, reject []string) {
	t.Helper()
	built, err := buildOptIn(t, opts, simple, prep)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range want {
		if !strings.Contains(built.SDL, "\n  "+w) {
			t.Errorf("SDL lacks %q", w)
		}
	}
	for _, r := range reject {
		if strings.Contains(built.SDL, "\n  "+r) {
			t.Errorf("SDL has %q", r)
		}
	}
}

func TestSimpleLists(t *testing.T) {
	const args = "(first: Int, offset: Int, orderBy: [PostsOrderBy!], distinctOn: [PostsDistinctOn!], filter: PostFilter, condition: PostCondition): [Post!]!\n"
	on := schema.Options{SimpleLists: true}
	comment := func(table, constraint string) func(*introspect.Catalog) {
		return func(c *introspect.Catalog) {
			posts := c.Table("public", "posts")
			posts.Comment = table
			posts.ForeignKeys[0].Comment = constraint
		}
	}
	for _, tc := range []struct {
		name         string
		opts         schema.Options
		simple       bool
		prep         func(*introspect.Catalog)
		want, reject []string
	}{
		{name: "off", reject: []string{"allPostsList", "postsByAuthorIdList"}},
		{name: "on", opts: on, want: []string{
			"allPosts(", "allPostsList" + args, "postsByAuthorId(", "postsByAuthorIdList" + args,
			"allMetricsList(", "commentsByParentIdList(",
		}},
		{name: "simple names", opts: on, simple: true, want: []string{"posts(", "postsList" + args}, reject: []string{"allPostsList"}},
		{name: "table tag", prep: comment("@list", ""), want: []string{"allPostsList(", "postsByAuthorIdList("}, reject: []string{"allUsersList", "commentsByPostIdList"}},
		{name: "table tag off", opts: on, prep: comment("@list off", ""), want: []string{"allUsersList(", "commentsByPostIdList("}, reject: []string{"allPostsList", "postsByAuthorIdList"}},
		{name: "constraint tag", prep: comment("", "@list"), want: []string{"postsByAuthorIdList("}, reject: []string{"allPostsList"}},
		{name: "constraint tag over table tag", prep: comment("@list", "@list off"), want: []string{"allPostsList("}, reject: []string{"postsByAuthorIdList"}},
		{name: "renamed relation", opts: on, prep: comment("", "@foreignFieldName writings"), want: []string{"writings(", "writingsList("}},
		{name: "omit all", opts: on, prep: comment("@omit all", ""), want: []string{"postsByAuthorIdList("}, reject: []string{"allPostsList"}},
		{name: "omit read", opts: on, prep: comment("@omit read", ""), reject: []string{"allPostsList"}},
		{name: "omit many", opts: on, prep: comment("@omit many", ""), want: []string{"allPostsList("}, reject: []string{"postsByAuthorIdList"}},
		{name: "omit many on the constraint", opts: on, prep: comment("", "@omit many"), reject: []string{"postsByAuthorIdList"}},
		{name: "omit filter and order", opts: on, prep: comment("@omit filter,order", ""), want: []string{"allPostsList(first: Int, offset: Int): [Post!]!"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireOptIn(t, tc.opts, tc.simple, tc.prep, tc.want, tc.reject)
		})
	}
}

func TestNodeIDFields(t *testing.T) {
	on := schema.Options{NodeIDFields: true}
	comment := func(c string) func(*introspect.Catalog) {
		return func(cat *introspect.Catalog) { cat.Table("public", "users").Comment = c }
	}
	names := []string{"userByNodeId(", "updateUserByNodeId(", "deleteUserByNodeId("}
	for _, tc := range []struct {
		name         string
		opts         schema.Options
		simple       bool
		prep         func(*introspect.Catalog)
		want, reject []string
	}{
		{name: "off", reject: names},
		{name: "on", opts: on, want: []string{
			"userByNodeId(nodeId: ID!): User\n",
			"updateUserByNodeId(input: UpdateUserByNodeIdInput!): UpdateUserPayload!\n",
			"deleteUserByNodeId(input: DeleteUserByNodeIdInput!): DeleteUserPayload!\n",
		}, reject: []string{"metricByNodeId"}},
		{name: "simple names", opts: on, simple: true, want: names},
		{name: "renamed table", opts: on, prep: comment("@name members"), want: []string{"memberByNodeId(", "updateMemberByNodeId(", "deleteMemberByNodeId("}},
		{name: "omit read", opts: on, prep: comment("@omit read"), want: names[1:], reject: names[:1]},
		{name: "omit update", opts: on, prep: comment("@omit update"), want: []string{names[0], names[2]}, reject: names[1:2]},
		{name: "omit delete", opts: on, prep: comment("@omit delete"), want: names[:2], reject: names[2:]},
		{name: "omit the key", opts: on, prep: func(c *introspect.Catalog) {
			c.Table("public", "users").Column("id").Comment = "@omit"
		}, want: []string{"userByEmail(", "postByNodeId("}, reject: names},
		{name: "node_id column", opts: on, prep: func(c *introspect.Catalog) {
			c.Tables = append(c.Tables, func() *introspect.Table {
				tbl := namingTable("devices", []string{"id", "node_id"}, []string{"node_id"})
				tbl.Uniques = []*introspect.Constraint{{Name: "devices_node_id_key", Columns: []string{"node_id"}}}
				return tbl
			}())
		}, want: []string{"deviceByNodeId(nodeId: String!): Device\n", "userByNodeId("}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireOptIn(t, tc.opts, tc.simple, tc.prep, tc.want, tc.reject)
		})
	}

	built, err := buildOptIn(t, on, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	for header, want := range map[string]string{
		"input UpdateUserByNodeIdInput": "nodeId: ID!\n",
		"input DeleteUserByNodeIdInput": "nodeId: ID!\n",
	} {
		if in := sdlType(built.SDL, header); !strings.Contains(in, want) || !strings.Contains(in, "clientMutationId: String\n") || strings.Contains(in, "  id:") {
			t.Errorf("%s:\n%s", header, in)
		}
	}
	if in := sdlType(built.SDL, "input UpdateUserByNodeIdInput"); !strings.Contains(in, "userPatch: UserPatch!\n") {
		t.Errorf("update input lacks the patch:\n%s", in)
	}
}

// TestOptInFieldConflicts checks that a field of schema.simple_lists or
// schema.node_id_fields named like another field fails the build whichever
// of the two is generated first, and that nothing fails while they are off.
func TestOptInFieldConflicts(t *testing.T) {
	function := func(name string, volatility introspect.Volatility, args ...introspect.FuncArg) func(*introspect.Catalog) {
		return func(c *introspect.Catalog) {
			c.Functions = append(c.Functions, &introspect.Function{
				Schema: "public", Name: name, Args: args,
				ReturnType: "text", ReturnTypeSchema: "pg_catalog", Volatility: volatility,
			})
		}
	}
	lists, nodeIDs := schema.Options{SimpleLists: true}, schema.Options{NodeIDFields: true}
	for _, tc := range []struct {
		name string
		opts schema.Options
		prep func(*introspect.Catalog)
		want string
	}{
		{"root list and function", lists, function("all_users_list", introspect.VolatilityStable),
			`type Query: field "allUsersList" is both the list of table public.users and the function public.all_users_list`},
		{"relation list and column", lists, func(c *introspect.Catalog) {
			c.Tables = append(c.Tables, namingTable("teams", []string{"id", "members_by_team_id_list"}, nil),
				namingTable("members", []string{"id", "team_id"}, nil, fkey("members_team_id_fkey", []string{"team_id"}, "teams")))
		}, `type Team: relation field "membersByTeamIdList" of constraint members_team_id_fkey conflicts with a column field of the same name`},
		{"relation list and computed column", lists,
			function("users_posts_by_author_id_list", introspect.VolatilityStable, introspect.FuncArg{Name: "u", PGType: "users", TypeSchema: "public"}),
			`relation field "postsByAuthorIdList" of constraint posts_author_id_fkey conflicts with the computed column public.users_posts_by_author_id_list`},
		{"lookup and function", nodeIDs, function("user_by_node_id", introspect.VolatilityStable),
			`type Query: field "userByNodeId" is both the nodeId field of table public.users and the function public.user_by_node_id`},
		{"mutation and function", nodeIDs, function("update_user_by_node_id", introspect.VolatilityVolatile),
			`type Mutation: field "updateUserByNodeId" is both the nodeId field of table public.users and the function public.update_user_by_node_id`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := buildOptIn(t, tc.opts, false, tc.prep)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %v\nwant %s", err, tc.want)
			}
			if _, err := buildOptIn(t, schema.Options{}, false, tc.prep); err != nil {
				t.Errorf("with the options off: %v", err)
			}
		})
	}
}
