package e2e

import (
	"testing"

	"github.com/suprbdev/pdbq/internal/config"
)

const aggregatesUniqueSchemaSQL = `
DROP SCHEMA IF EXISTS agguniq_e2e CASCADE;
CREATE SCHEMA agguniq_e2e;
SET search_path TO agguniq_e2e, public;
CREATE COLLATION nocase (provider = icu, locale = 'und-u-ks-level2', deterministic = false);
CREATE TABLE item (id int PRIMARY KEY, code text UNIQUE, late int UNIQUE DEFERRABLE,
	kind text, price numeric, loose text COLLATE nocase);
CREATE INDEX ON item (kind); CREATE INDEX ON item (price); CREATE INDEX ON item (loose);
INSERT INTO item VALUES
	(1, 'a', 1, 'x', 1.0, 'Red'), (2, NULL, 2, 'x', 1.00, 'red'), (3, NULL, 3, 'y', 2, 'BLUE'), (4, 'd', NULL, NULL, 2, 'blue');
CREATE FUNCTION twice() RETURNS SETOF item STABLE LANGUAGE sql AS
	'SELECT i.* FROM agguniq_e2e.item i, generate_series(1, 2)';
COMMENT ON FUNCTION twice() IS '@connection';
CREATE TABLE parent (id int PRIMARY KEY, n int);
CREATE TABLE child () INHERITS (parent);
INSERT INTO parent VALUES (1, 1);
INSERT INTO child VALUES (1, 1);
RESET search_path;
`

// TestAggregatesOverUniqueColumns checks that distinctCount counts distinct
// values where it is computed without DISTINCT (unique columns) and where it
// must not be (rows returned twice, keys that allow duplicates), and that
// group keys stay stable where equal values differ.
func TestAggregatesOverUniqueColumns(t *testing.T) {
	conn := testConn(t)
	execAll(t, conn, aggregatesUniqueSchemaSQL)
	t.Cleanup(func() { execAll(t, testConn(t), `DROP SCHEMA IF EXISTS agguniq_e2e CASCADE`) })
	url := testServer(t, func(c *config.Config) {
		c.Schema.Schemas = []string{"agguniq_e2e"}
		c.Aggregates.Enabled = true
	}).URL

	for _, tc := range []struct{ name, query, want string }{
		{"unique columns", `{ r: allItems { aggregates { count distinctCount { id code late } } } }`,
			`{"aggregates": {"count": "4", "distinctCount": {"id": "4", "code": "2", "late": "3"}}}`},
		{"no rows", `{ r: allItems(filter: {id: {lessThan: 0}}) { aggregates { count distinctCount { id } } } }`,
			`{"aggregates": {"count": "0", "distinctCount": {"id": "0"}}}`},
		{"rows returned twice", `{ r: twice { aggregates { count distinctCount { id code } } groupedAggregates(groupBy: [KIND], having: {distinctCount: {id: {equalTo: "2"}}}) { keys count } } }`,
			`{"aggregates": {"count": "8", "distinctCount": {"id": "4", "code": "2"}}, "groupedAggregates": [{"keys": ["x"], "count": "4"}]}`},
		{"inheritance parent", `{ r: allParents { aggregates { count distinctCount { id } } } }`,
			`{"aggregates": {"count": "2", "distinctCount": {"id": "1"}}}`},
		{"text keys", `{ r: allItems { groupedAggregates(groupBy: [KIND], having: {distinctCount: {id: {greaterThan: "0"}}}) { keys count distinctCount { id } } } }`,
			`{"groupedAggregates": [{"keys": ["x"], "count": "2", "distinctCount": {"id": "2"}},
				{"keys": ["y"], "count": "1", "distinctCount": {"id": "1"}}, {"keys": [null], "count": "1", "distinctCount": {"id": "1"}}]}`},
		{"numeric keys", `{ r: allItems { groupedAggregates(groupBy: [PRICE]) { keys count } } }`,
			`{"groupedAggregates": [{"keys": ["1.0"], "count": "2"}, {"keys": ["2"], "count": "2"}]}`},
		{"nondeterministic collation", `{ r: allItems { groupedAggregates(groupBy: [LOOSE]) { keys count } } }`,
			`{"groupedAggregates": [{"keys": ["BLUE"], "count": "2"}, {"keys": ["Red"], "count": "2"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := post(t, url, tc.query, nil)
			requireNoErrors(t, res)
			if got, want := normalize(t, res.Data["r"]), normalizeStr(t, tc.want); got != want {
				t.Errorf("got %s, want %s", got, want)
			}
		})
	}
}
