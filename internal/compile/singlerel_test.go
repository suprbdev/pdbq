package compile_test

import (
	"context"
	"testing"

	"github.com/suprbdev/pdbcore/introspect"
	"github.com/suprbdev/pdbcore/testutil"
	"github.com/suprbdev/pdbq/internal/inflect"
	"github.com/suprbdev/pdbq/internal/plugin"
	"github.com/suprbdev/pdbq/internal/plugins/advancedfilters"
	"github.com/suprbdev/pdbq/internal/plugins/nestedmutations"
	"github.com/suprbdev/pdbq/internal/schema"
)

// buildSingleRelations builds the fixture catalog plus public.profiles,
// whose primary key references users, with schema.single_relations and the
// relation plugins (advanced_filters, nested_mutations).
func buildSingleRelations(t testing.TB) (*schema.Built, *plugin.Registry) {
	t.Helper()
	cat := testutil.FixtureCatalog()
	cat.Tables = append(cat.Tables, &introspect.Table{
		Schema: "public", Name: "profiles", Kind: introspect.RelTable,
		Privileges: introspect.Privileges{Select: true, Insert: true, Update: true, Delete: true},
		Columns: []*introspect.Column{
			{Name: "user_id", Position: 1, PGType: "int4", TypeSchema: "pg_catalog", NotNull: true},
			{Name: "bio", Position: 2, PGType: "text", TypeSchema: "pg_catalog"},
		},
		PrimaryKey: &introspect.Constraint{Name: "profiles_pkey", Columns: []string{"user_id"}},
		ForeignKeys: []*introspect.ForeignKey{{
			Name: "profiles_user_id_fkey", Columns: []string{"user_id"},
			RefSchema: "public", RefTable: "users", RefColumns: []string{"id"},
		}},
		Indexes: []*introspect.Index{
			{Name: "profiles_bio_idx", Columns: []string{"bio"}, Method: "btree"},
			{Name: "profiles_pkey", Columns: []string{"user_id"}, Unique: true, Method: "btree"},
		},
	})
	b := schema.New(cat, inflect.Default, schema.Options{FilterIndexedOnly: true, Functions: true, SingleRelations: true})
	reg := plugin.NewRegistry(advancedfilters.New(advancedfilters.DefaultSettings()), nestedmutations.New(nestedmutations.DefaultSettings()))
	if err := reg.TransformSchema(context.Background(), nil, b); err != nil {
		t.Fatal(err)
	}
	built, err := b.Build()
	if err != nil {
		t.Fatal(err)
	}
	return built, reg
}
