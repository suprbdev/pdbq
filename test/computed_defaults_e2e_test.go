package e2e

import (
	"fmt"
	"testing"

	"github.com/suprbdev/pdbq/internal/config"
)

const computedDefaultsSchemaSQL = `
DROP SCHEMA IF EXISTS compdef_e2e CASCADE;
CREATE SCHEMA compdef_e2e;
SET search_path TO compdef_e2e;
CREATE TABLE items (id int PRIMARY KEY, name text NOT NULL, price int NOT NULL);
INSERT INTO items VALUES (1, 'a', 30), (2, 'b', 10), (3, 'c', 20);
CREATE FUNCTION items_scaled(i items, factor int DEFAULT 2, plus int DEFAULT 1) RETURNS int STABLE LANGUAGE sql AS $$
	SELECT i.price * factor + plus $$;
CREATE FUNCTION items_summed(i items, VARIADIC extra int[] DEFAULT '{}') RETURNS int STABLE LANGUAGE sql AS $$
	SELECT i.price + coalesce((SELECT sum(e) FROM unnest(extra) e), 0)::int $$;
RESET search_path;
`

// TestComputedDefaultsFilterAndOrder: a computed column whose arguments after
// the row all have defaults filters and orders with those defaults, whatever
// the selected field is given.
func TestComputedDefaultsFilterAndOrder(t *testing.T) {
	execAll(t, testConn(t), computedDefaultsSchemaSQL)
	t.Cleanup(func() { execAll(t, testConn(t), `DROP SCHEMA IF EXISTS compdef_e2e CASCADE`) })
	url := testServer(t, func(c *config.Config) { c.Schema.Schemas = []string{"compdef_e2e"} }).URL

	for _, tc := range []struct {
		name, args string
		want       []string
	}{
		{"order", `orderBy: [SCALED_ASC]`, []string{"b", "c", "a"}},
		{"filter", `filter: {scaled: {greaterThan: 21}}, orderBy: [SCALED_DESC]`, []string{"a", "c"}},
		{"variadic", `filter: {summed: {lessThan: 30}}, orderBy: [SUMMED_DESC]`, []string{"c", "b"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := emails(t, url, `{ allItems(`+tc.args+`) { nodes { name } } }`, "allItems", "name")
			if fmt.Sprint(got) != fmt.Sprint(tc.want) {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}

	res := post(t, url, `{ allItems(orderBy: [SCALED_DESC], first: 1) { nodes { name scaled(factor: -1) } } }`, nil)
	requireNoErrors(t, res)
	if got, want := normalize(t, res.Data["allItems"]), normalizeStr(t, `{"nodes": [{"name": "a", "scaled": -29}]}`); got != want {
		t.Errorf("field arguments must not change the ordering: got %s, want %s", got, want)
	}
}
