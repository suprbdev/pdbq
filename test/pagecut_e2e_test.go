package e2e

import (
	"context"
	"testing"

	"github.com/suprbdev/pdbq/internal/config"
)

const pageCutSchemaSQL = `
DROP SCHEMA IF EXISTS pagecut_e2e CASCADE;
CREATE SCHEMA pagecut_e2e;
SET search_path TO pagecut_e2e, public;
CREATE SEQUENCE calls;
CREATE TABLE shelf (id int PRIMARY KEY);
CREATE TABLE item (id int PRIMARY KEY, shelf_id int NOT NULL REFERENCES shelf, kind int NOT NULL);
CREATE INDEX ON item (shelf_id);
CREATE INDEX ON item (kind);
INSERT INTO shelf SELECT generate_series(1, 5);
INSERT INTO item SELECT g, 1 + g % 5, g % 4 FROM generate_series(1, 40) g;
CREATE FUNCTION item_ticked(i item) RETURNS int STABLE LANGUAGE plpgsql AS $$
	BEGIN PERFORM nextval('pagecut_e2e.calls'); RETURN i.id; END $$;
CREATE FUNCTION shelf_ticked(s shelf) RETURNS int STABLE LANGUAGE plpgsql AS $$
	BEGIN PERFORM nextval('pagecut_e2e.calls'); RETURN s.id; END $$;
CREATE FUNCTION some_items() RETURNS SETOF item STABLE LANGUAGE sql AS 'SELECT * FROM pagecut_e2e.item ORDER BY id';
ANALYZE shelf, item;
RESET search_path;
`

// TestFieldsComputedForReturnedRowsOnly counts the calls of a computed
// column: one per row in the response, none for the look-ahead row behind
// pageInfo or for the rows offset and distinctOn skip.
func TestFieldsComputedForReturnedRowsOnly(t *testing.T) {
	conn := testConn(t)
	execAll(t, conn, pageCutSchemaSQL)
	t.Cleanup(func() { execAll(t, testConn(t), `DROP SCHEMA IF EXISTS pagecut_e2e CASCADE`) })
	url := testServer(t, func(c *config.Config) { c.Schema.Schemas = []string{"pagecut_e2e"} }).URL

	for _, tc := range []struct {
		name, query, want string
		calls             int
	}{
		{"nodes", `{ r: allItems(first: 1) { nodes { ticked } } }`, `{"nodes": [{"ticked": 1}]}`, 1},
		{"look-ahead row", `{ r: allItems(first: 1) { nodes { ticked } pageInfo { hasNextPage } } }`,
			`{"nodes": [{"ticked": 1}], "pageInfo": {"hasNextPage": true}}`, 1},
		{"last page", `{ r: allItems(first: 2, offset: 38) { nodes { ticked } pageInfo { hasNextPage hasPreviousPage } } }`,
			`{"nodes": [{"ticked": 39}, {"ticked": 40}], "pageInfo": {"hasNextPage": false, "hasPreviousPage": true}}`, 2},
		{"empty page", `{ r: allItems(first: 0) { nodes { ticked } pageInfo { hasNextPage } } }`,
			`{"nodes": [], "pageInfo": {"hasNextPage": true}}`, 0},
		{"offset", `{ r: allItems(first: 1, offset: 5) { nodes { ticked } } }`, `{"nodes": [{"ticked": 6}]}`, 1},
		{"offset and look-ahead row", `{ r: allItems(first: 1, offset: 5) { edges { node { ticked } } pageInfo { hasNextPage } } }`,
			`{"edges": [{"node": {"ticked": 6}}], "pageInfo": {"hasNextPage": true}}`, 1},
		{"last", `{ r: allItems(last: 2) { nodes { ticked } pageInfo { hasNextPage hasPreviousPage } } }`,
			`{"nodes": [{"ticked": 39}, {"ticked": 40}], "pageInfo": {"hasNextPage": false, "hasPreviousPage": true}}`, 2},
		{"cursors only", `{ r: allItems(first: 1) { nodes { ticked } pageInfo { hasPreviousPage } } }`,
			`{"nodes": [{"ticked": 1}], "pageInfo": {"hasPreviousPage": false}}`, 1},
		{"distinctOn", `{ r: allItems(first: 2, offset: 1, distinctOn: [KIND], orderBy: [KIND_ASC]) { nodes { ticked } } }`,
			`{"nodes": [{"ticked": 1}, {"ticked": 2}]}`, 2},
		{"distinctOn and look-ahead row", `{ r: allItems(first: 2, offset: 1, distinctOn: [KIND], orderBy: [KIND_ASC]) { nodes { ticked } pageInfo { hasNextPage } } }`,
			`{"nodes": [{"ticked": 1}, {"ticked": 2}], "pageInfo": {"hasNextPage": true}}`, 2},
		{"distinctOn last page", `{ r: allItems(first: 2, offset: 3, distinctOn: [KIND], orderBy: [KIND_ASC]) { nodes { ticked } pageInfo { hasNextPage } } }`,
			`{"nodes": [{"ticked": 3}], "pageInfo": {"hasNextPage": false}}`, 1},
		{"to-one relation", `{ r: allItems(first: 1) { nodes { shelfByShelfId { ticked } } pageInfo { hasNextPage } } }`,
			`{"nodes": [{"shelfByShelfId": {"ticked": 2}}], "pageInfo": {"hasNextPage": true}}`, 1},
		{"nested connections", `{ r: allShelfs(first: 2) { nodes { itemsByShelfId(first: 1) { nodes { ticked } pageInfo { hasNextPage } } } pageInfo { hasNextPage } } }`,
			`{"nodes": [{"itemsByShelfId": {"nodes": [{"ticked": 5}], "pageInfo": {"hasNextPage": true}}},
				{"itemsByShelfId": {"nodes": [{"ticked": 1}], "pageInfo": {"hasNextPage": true}}}], "pageInfo": {"hasNextPage": true}}`, 2},
		{"function list", `{ r: someItems(first: 2, offset: 3) { ticked shelfByShelfId { id } } }`,
			`[{"ticked": 4, "shelfByShelfId": {"id": 5}}, {"ticked": 5, "shelfByShelfId": {"id": 1}}]`, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			execAll(t, conn, `ALTER SEQUENCE pagecut_e2e.calls RESTART`)
			res := post(t, url, tc.query, nil)
			requireNoErrors(t, res)
			if got, want := normalize(t, res.Data["r"]), normalizeStr(t, tc.want); got != want {
				t.Errorf("got %s, want %s", got, want)
			}
			var next int
			if err := conn.QueryRow(context.Background(), `SELECT nextval('pagecut_e2e.calls')`).Scan(&next); err != nil {
				t.Fatal(err)
			}
			if calls := next - 1; calls != tc.calls {
				t.Errorf("computed column called %d times, want %d", calls, tc.calls)
			}
		})
	}
}
