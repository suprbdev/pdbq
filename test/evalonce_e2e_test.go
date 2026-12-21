package e2e

import (
	"context"
	"testing"

	"github.com/suprbdev/pdbq/internal/config"
)

const evalOnceSchemaSQL = `
DROP SCHEMA IF EXISTS evalonce_e2e CASCADE;
CREATE SCHEMA evalonce_e2e;
SET search_path TO evalonce_e2e, public;
CREATE SEQUENCE calls;
CREATE TYPE pair AS (a int, b int, c int);
CREATE TYPE mood AS ENUM ('happy', 'very sad');
CREATE TABLE items (id int PRIMARY KEY, loc geometry(Point, 4326));
INSERT INTO items VALUES (1);
CREATE FUNCTION tick() RETURNS int STABLE LANGUAGE plpgsql AS $$
	BEGIN RETURN nextval('evalonce_e2e.calls'); END $$;
CREATE FUNCTION one_point() RETURNS geometry STABLE LANGUAGE plpgsql AS $$
	BEGIN PERFORM evalonce_e2e.tick(); RETURN ST_SetSRID(ST_MakePoint(1, 2), 4326); END $$;
CREATE FUNCTION one_pair() RETURNS pair STABLE LANGUAGE plpgsql AS $$
	BEGIN PERFORM evalonce_e2e.tick(); RETURN ROW(1, 2, 3)::evalonce_e2e.pair; END $$;
CREATE FUNCTION one_pair_list() RETURNS pair[] STABLE LANGUAGE plpgsql AS $$
	BEGIN PERFORM evalonce_e2e.tick(); RETURN ARRAY[ROW(1, 2, 3), ROW(4, 5, 6)]::evalonce_e2e.pair[]; END $$;
CREATE FUNCTION one_span() RETURNS interval STABLE LANGUAGE plpgsql AS $$
	BEGIN PERFORM evalonce_e2e.tick(); RETURN interval '1 day 2 hours'; END $$;
CREATE FUNCTION one_range() RETURNS int4range STABLE LANGUAGE plpgsql AS $$
	BEGIN PERFORM evalonce_e2e.tick(); RETURN int4range(1, 5); END $$;
CREATE FUNCTION items_point(i items) RETURNS geometry STABLE LANGUAGE plpgsql AS $$
	BEGIN PERFORM evalonce_e2e.tick(); RETURN ST_SetSRID(ST_MakePoint(1, 2), 4326); END $$;
CREATE FUNCTION items_pair(i items) RETURNS pair STABLE LANGUAGE plpgsql AS $$
	BEGIN PERFORM evalonce_e2e.tick(); RETURN ROW(1, 2, 3)::evalonce_e2e.pair; END $$;
CREATE FUNCTION items_moods(i items) RETURNS mood[] STABLE LANGUAGE plpgsql AS $$
	BEGIN PERFORM evalonce_e2e.tick(); RETURN ARRAY['happy', 'very sad']::evalonce_e2e.mood[]; END $$;
CREATE FUNCTION items_range(i items) RETURNS int4range STABLE LANGUAGE plpgsql AS $$
	BEGIN PERFORM evalonce_e2e.tick(); RETURN int4range(1, 5); END $$;
RESET search_path;
`

// TestFunctionValuesEvaluatedOnce: a function whose value is taken apart into
// several output fields is called once per row, not once per field.
func TestFunctionValuesEvaluatedOnce(t *testing.T) {
	conn := testConn(t)
	execAll(t, conn, evalOnceSchemaSQL)
	t.Cleanup(func() { execAll(t, testConn(t), `DROP SCHEMA IF EXISTS evalonce_e2e CASCADE`) })
	url := testServer(t, func(c *config.Config) {
		c.Schema.Schemas = []string{"evalonce_e2e"}
		c.Plugins.Settings.Postgis.TypedGeometry = true
	}).URL

	for _, tc := range []struct{ name, query, field, want string }{
		{"typed geometry", `{ onePoint { __typename srid geojson ... on GeometryPoint { x y } } }`, "onePoint",
			`{"__typename": "GeometryPoint", "srid": 4326, "geojson": {"type": "Point", "coordinates": [1, 2]}, "x": 1, "y": 2}`},
		{"composite", `{ onePair { a b c } }`, "onePair", `{"a": 1, "b": 2, "c": 3}`},
		{"composite array", `{ onePairList { a b c } }`, "onePairList", `[{"a": 1, "b": 2, "c": 3}, {"a": 4, "b": 5, "c": 6}]`},
		{"interval", `{ oneSpan { days hours } }`, "oneSpan", `{"days": 1, "hours": 2}`},
		{"range", `{ oneRange { start { value inclusive } end { value inclusive } } }`, "oneRange",
			`{"start": {"value": 1, "inclusive": true}, "end": {"value": 5, "inclusive": false}}`},
		{"computed typed geometry", `{ itemById(id: 1) { point { __typename srid ... on GeometryPoint { x y } } } }`, "itemById",
			`{"point": {"__typename": "GeometryPoint", "srid": 4326, "x": 1, "y": 2}}`},
		{"computed composite", `{ itemById(id: 1) { pair { a b c } } }`, "itemById", `{"pair": {"a": 1, "b": 2, "c": 3}}`},
		{"computed enum array", `{ itemById(id: 1) { moods } }`, "itemById", `{"moods": ["HAPPY", "VERY_SAD"]}`},
		{"computed range", `{ itemById(id: 1) { range { start { value } end { value } } } }`, "itemById",
			`{"range": {"start": {"value": 1}, "end": {"value": 5}}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			execAll(t, conn, `ALTER SEQUENCE evalonce_e2e.calls RESTART`)
			res := post(t, url, tc.query, nil)
			requireNoErrors(t, res)
			if got, want := normalize(t, res.Data[tc.field]), normalizeStr(t, tc.want); got != want {
				t.Errorf("%s = %s, want %s", tc.field, got, want)
			}
			var next int
			if err := conn.QueryRow(context.Background(), `SELECT nextval('evalonce_e2e.calls')`).Scan(&next); err != nil {
				t.Fatal(err)
			}
			if calls := next - 1; calls != 1 {
				t.Errorf("function called %d times, want 1", calls)
			}
		})
	}
}
