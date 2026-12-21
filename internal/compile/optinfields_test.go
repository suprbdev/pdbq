package compile_test

import (
	"context"
	"testing"

	"github.com/suprbdev/pdbcore/testutil"
	"github.com/suprbdev/pdbq/internal/inflect"
	"github.com/suprbdev/pdbq/internal/plugin"
	"github.com/suprbdev/pdbq/internal/plugins/advancedfilters"
	"github.com/suprbdev/pdbq/internal/plugins/nestedmutations"
	postgisplugin "github.com/suprbdev/pdbq/internal/plugins/postgis"
	"github.com/suprbdev/pdbq/internal/schema"
)

// buildOptInFields builds the fixture catalog with schema.simple_lists and
// schema.node_id_fields and the plugins extending connections and updates.
func buildOptInFields(t testing.TB) (*schema.Built, *plugin.Registry) {
	t.Helper()
	b := schema.New(testutil.FixtureCatalog(), inflect.Default, schema.Options{
		FilterIndexedOnly: true, Functions: true, SimpleLists: true, NodeIDFields: true,
	})
	reg := plugin.NewRegistry(advancedfilters.New(advancedfilters.DefaultSettings()),
		nestedmutations.New(nestedmutations.DefaultSettings()), postgisplugin.New(postgisplugin.Settings{}))
	if err := reg.TransformSchema(context.Background(), nil, b); err != nil {
		t.Fatal(err)
	}
	built, err := b.Build()
	if err != nil {
		t.Fatal(err)
	}
	return built, reg
}
