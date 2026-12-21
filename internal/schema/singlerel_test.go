package schema_test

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
	"github.com/suprbdev/pdbq/internal/plugins/nestedmutations"
	"github.com/suprbdev/pdbq/internal/plugins/simplenames"
	"github.com/suprbdev/pdbq/internal/plugins/smartcomments"
	"github.com/suprbdev/pdbq/internal/schema"
)

func key(name string, cols ...string) *introspect.Constraint {
	return &introspect.Constraint{Name: name, Columns: cols}
}

// singleCatalog adds child tables of users to the fixture: profiles
// (primary key = foreign key) and badges (unique constraint, plus a second
// foreign key that is not unique).
func singleCatalog() *introspect.Catalog {
	cat := testutil.FixtureCatalog()
	profiles := namingTable("profiles", []string{"user_id", "bio"}, []string{"bio"},
		fkey("profiles_user_id_fkey", []string{"user_id"}, "users"))
	profiles.PrimaryKey = key("profiles_pkey", "user_id")
	badges := namingTable("badges", []string{"id", "holder_id", "issuer_id"}, nil,
		fkey("badges_holder_id_fkey", []string{"holder_id"}, "users"),
		fkey("badges_issuer_id_fkey", []string{"issuer_id"}, "users"))
	badges.Uniques = []*introspect.Constraint{key("badges_holder_id_key", "holder_id")}
	cat.Tables = append(cat.Tables, profiles, badges)
	return cat
}

// buildSingle builds cat with every relation plugin.
func buildSingle(t *testing.T, cat *introspect.Catalog, single, simple bool) (*schema.Built, error) {
	t.Helper()
	agg := aggregates.DefaultSettings()
	agg.Enabled = true
	reg := plugin.NewRegistry(
		smartcomments.New(),
		simplenames.New(simplenames.Settings{Enabled: simple}),
		advancedfilters.New(advancedfilters.DefaultSettings()),
		aggregates.New(agg, false),
		nestedmutations.New(nestedmutations.DefaultSettings()),
	)
	if err := reg.TransformCatalog(context.Background(), nil, cat); err != nil {
		t.Fatal(err)
	}
	b := schema.New(cat, reg.Inflector(nil), schema.Options{FilterIndexedOnly: true, Functions: true, SingleRelations: single})
	if err := reg.TransformSchema(context.Background(), nil, b); err != nil {
		t.Fatal(err)
	}
	return b.Build()
}

func requireSingle(t *testing.T, cat *introspect.Catalog, single, simple bool, want, reject []string) {
	t.Helper()
	built, err := buildSingle(t, cat, single, simple)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range want {
		if !strings.Contains(built.SDL, w) {
			t.Errorf("SDL missing %q", w)
		}
	}
	for _, r := range reject {
		if strings.Contains(built.SDL, r) {
			t.Errorf("SDL has %q", r)
		}
	}
}

func TestSingleRelations(t *testing.T) {
	t.Run("off", func(t *testing.T) {
		requireSingle(t, singleCatalog(), false, false,
			[]string{"  profilesByUserId(", "  badgesByHolderId(", "profilesByUserId: ProfileToManyFilter", "PROFILES_BY_USER_ID__COUNT_ASC"},
			[]string{"profileByUserId: Profile\n", "badgeByHolderId: Badge\n"})
	})
	t.Run("on", func(t *testing.T) {
		requireSingle(t, singleCatalog(), true, false,
			[]string{
				"  profileByUserId: Profile\n", "  badgeByHolderId: Badge\n",
				"  badgesByIssuerId(", "  postsByAuthorId(",
				"  profileByUserId: ProfileFilter\n", "  profileByUserIdExists: Boolean\n",
				"  badgesByIssuerId: BadgeToManyFilter\n",
				"  PROFILE_BY_USER_ID__USER_ID_ASC\n", "  BADGES_BY_ISSUER_ID__COUNT_ASC\n",
				"  profileByUserId: UserProfileByUserIdNestedInput\n",
			},
			[]string{"profilesByUserId", "badgesByHolderId", "ProfileToManyFilter", "PROFILE_BY_USER_ID__COUNT", "BADGE_BY_HOLDER_ID__COUNT"})
	})
	t.Run("simple names", func(t *testing.T) {
		requireSingle(t, singleCatalog(), true, true,
			[]string{"  profile: Profile\n", "  badgeByHolderId: Badge\n", "  badgesByIssuerId("},
			[]string{"  profiles: ProfileToManyFilter"})
	})
	t.Run("smart comments", func(t *testing.T) {
		cat := singleCatalog()
		cat.Table("public", "profiles").ForeignKeys[0].Comment = "@foreignFieldName details"
		cat.Table("public", "badges").ForeignKeys[0].Comment = "@omit many"
		requireSingle(t, cat, true, false,
			[]string{"  details: Profile\n", "  details: ProfileFilter\n", "  detailsExists: Boolean\n"},
			[]string{"profileByUserId: Profile\n", "badgeByHolderId: Badge\n", "badgeByHolderIdExists"})
	})
	t.Run("hidden key column", func(t *testing.T) {
		cat := singleCatalog()
		cat.Table("public", "profiles").Column("user_id").Comment = "@omit read"
		requireSingle(t, cat, true, false, []string{"  profileByUserId: Profile\n"}, []string{"profilesByUserId"})
	})
}

func TestSingleRelationKeys(t *testing.T) {
	for _, tc := range []struct {
		name   string
		edit   func(child *introspect.Table)
		single bool
	}{
		{"no key", func(*introspect.Table) {}, false},
		{"primary key", func(c *introspect.Table) { c.PrimaryKey = key("k", "a", "b") }, true},
		{"unique in another order", func(c *introspect.Table) { c.Uniques = append(c.Uniques, key("k", "b", "a")) }, true},
		{"key over part of the columns", func(c *introspect.Table) { c.PrimaryKey = key("k", "a") }, false},
		{"key over more columns", func(c *introspect.Table) { c.PrimaryKey = key("k", "a", "b", "c") }, false},
		{"unique index only", func(c *introspect.Table) {
			c.Indexes = append(c.Indexes, &introspect.Index{Name: "i", Columns: []string{"a", "b"}, Unique: true, Method: "btree"})
		}, false},
		{"WITHOUT OVERLAPS key", func(c *introspect.Table) {
			c.PrimaryKey = &introspect.Constraint{Name: "k", Columns: []string{"a", "b"}, WithoutOverlaps: true}
		}, false},
		{"PERIOD foreign key", func(c *introspect.Table) {
			c.PrimaryKey = key("k", "a", "b")
			c.ForeignKeys[0].Period = true
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parent := namingTable("parents", []string{"a", "b"}, nil)
			parent.PrimaryKey = key("parents_pkey", "a", "b")
			child := namingTable("children", []string{"a", "b", "c"}, nil,
				fkey("children_fkey", []string{"a", "b"}, "parents", "a", "b"))
			tc.edit(child)
			cat := &introspect.Catalog{Schemas: []string{"public"}, Tables: []*introspect.Table{parent, child}}
			b := schema.New(cat, inflect.Default, schema.Options{SingleRelations: true})
			name, single := b.BackwardRelation(child, child.ForeignKeys[0])
			want := "childrenByAAndB"
			if tc.single {
				want = "childByAAndB"
			}
			if single != tc.single || name != want {
				t.Errorf("BackwardRelation = %q, %v; want %q, %v", name, single, want, tc.single)
			}
		})
	}
}

// TestSingleRelationSelfReference checks that a unique self-reference, whose
// two directions share the verbose name, is a build error naming the fix.
func TestSingleRelationSelfReference(t *testing.T) {
	catalog := func(comment string) *introspect.Catalog {
		cat := testutil.FixtureCatalog()
		steps := namingTable("steps", []string{"id", "next_id"}, nil, fkey("steps_next_id_fkey", []string{"next_id"}, "steps"))
		steps.Uniques = []*introspect.Constraint{key("steps_next_id_key", "next_id")}
		steps.ForeignKeys[0].Comment = comment
		cat.Tables = append(cat.Tables, steps)
		return cat
	}
	if _, err := buildSingle(t, catalog(""), true, false); err == nil || !strings.Contains(err.Error(), "@foreignFieldName smart comment on constraint steps_next_id_fkey") {
		t.Errorf("err = %v, want a naming conflict suggesting @foreignFieldName", err)
	}
	requireSingle(t, catalog("@foreignFieldName previousStep"), true, false,
		[]string{"  stepByNextId: Step\n", "  previousStep: Step\n"}, nil)
	requireSingle(t, catalog(""), true, true, []string{"  next: Step\n", "  step: Step\n"}, nil)
}
