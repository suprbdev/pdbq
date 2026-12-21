package e2e

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/suprbdev/pdbq/internal/config"
)

const textFiltersSQL = `
DROP SCHEMA IF EXISTS text187 CASCADE;
CREATE SCHEMA text187;
CREATE TABLE text187.item (id int PRIMARY KEY, name text, code char(8), short varchar(40));
INSERT INTO text187.item (id, name, code, short) VALUES
	(1, '100% Wool', 'Ab', 'x'), (2, '1000 wool socks', 'aB', 'X'), (3, 'a_b', 'c', 'y'),
	(4, 'aXb', 'd', 'y'), (5, 'back\slash', 'e', 'y'), (6, 'BACKSLASH', 'f', 'y'), (7, 'ÉCOLE', 'g', 'y'), (8, NULL, NULL, NULL);
`

func TestTextFilters(t *testing.T) {
	conn := testConn(t)
	execAll(t, conn, textFiltersSQL)
	t.Cleanup(func() { _, _ = conn.Exec(context.Background(), `DROP SCHEMA IF EXISTS text187 CASCADE`) })
	hs := testServer(t, func(c *config.Config) {
		c.Schema.Schemas = []string{"text187"}
		c.Filters.IndexedOnly = false
	})

	for _, tc := range []struct {
		column, op, operand string
		want                []int
	}{
		{"name", "includes", "0%", []int{1}},
		{"name", "includes", "wool", []int{2}},
		{"name", "includes", "", []int{1, 2, 3, 4, 5, 6, 7}},
		{"name", "includesInsensitive", "0% w", []int{1}},
		{"name", "includesInsensitive", "WOOL", []int{1, 2}},
		{"name", "includesInsensitive", "_", []int{3}},
		{"name", "includesInsensitive", `\`, []int{5}},
		{"name", "startsWith", "back", []int{5}},
		{"name", "startsWithInsensitive", "BACK", []int{5, 6}},
		{"name", "startsWithInsensitive", "A_", []int{3}},
		{"name", "endsWithInsensitive", "SLASH", []int{5, 6}},
		{"name", "endsWithInsensitive", "%", []int{}},
		{"name", "equalToInsensitive", "A_B", []int{3}},
		{"name", "equalToInsensitive", "100% WOOL", []int{1}},
		{"name", "equalToInsensitive", "100%", []int{}},
		{"name", "equalToInsensitive", `BACK\SLASH`, []int{5}},
		{"code", "equalToInsensitive", "AB", []int{1, 2}},
		{"short", "equalToInsensitive", "X", []int{1, 2}},
		{"short", "includesInsensitive", "X", []int{1, 2}},
	} {
		t.Run(tc.column+" "+tc.op+" "+tc.operand, func(t *testing.T) {
			run := func(filter string) []int {
				t.Helper()
				res := post(t, hs.URL, `query ($q: String) { allItems(filter: `+filter+`, orderBy: [ID_ASC]) { nodes { id } } }`, map[string]any{"q": tc.operand})
				if len(res.Errors) > 0 {
					t.Fatalf("errors: %v", res.Errors)
				}
				var data struct{ Nodes []struct{ ID int } }
				if err := json.Unmarshal(res.Data["allItems"], &data); err != nil {
					t.Fatal(err)
				}
				ids := []int{}
				for _, n := range data.Nodes {
					ids = append(ids, n.ID)
				}
				return ids
			}
			if got := run(`{` + tc.column + `: {` + tc.op + `: $q}}`); !slices.Equal(got, tc.want) {
				t.Errorf("got %v, want %v", got, tc.want)
			}
			rest := []int{}
			for id := 1; id <= 7; id++ {
				if !slices.Contains(tc.want, id) {
					rest = append(rest, id)
				}
			}
			if got := run(`{not: {` + tc.column + `: {` + tc.op + `: $q}}}`); !slices.Equal(got, rest) {
				t.Errorf("negated: got %v, want %v", got, rest)
			}
		})
	}
}
