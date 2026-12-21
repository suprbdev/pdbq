package e2e

import (
	"testing"

	"github.com/suprbdev/pdbq/internal/config"
)

const compositeRelSchemaSQL = `
DROP SCHEMA IF EXISTS comprel_e2e CASCADE;
CREATE SCHEMA comprel_e2e;
SET search_path TO comprel_e2e;
CREATE TABLE cities (id int PRIMARY KEY, name text NOT NULL);
CREATE TABLE spots (id int PRIMARY KEY, name text NOT NULL, city_id int REFERENCES cities);
INSERT INTO cities VALUES (1, 'Oslo');
INSERT INTO spots VALUES (1, 'pier', 1), (2, 'park', NULL);
CREATE TYPE spot_hit AS (spot_id int, score float8);
COMMENT ON TYPE spot_hit IS '@foreignKey (spot_id) references spots (id)|@fieldName spot';
CREATE TYPE hit_group AS (label text, hits spot_hit[], best spot_hit);
CREATE FUNCTION hits() RETURNS SETOF spot_hit STABLE LANGUAGE sql AS $$
	VALUES (1, 0.9::float8), (2, 0.5), (99, 0.1), (NULL, 0) $$;
CREATE FUNCTION no_hit() RETURNS spot_hit STABLE LANGUAGE sql AS $$ SELECT NULL::comprel_e2e.spot_hit $$;
CREATE FUNCTION hit_groups() RETURNS SETOF hit_group STABLE LANGUAGE sql AS $$
	SELECT 'all', ARRAY[ROW(2, 0.5), ROW(1, 0.9)]::comprel_e2e.spot_hit[], ROW(1, 0.9)::comprel_e2e.spot_hit $$;
CREATE FUNCTION spots_nearest(s spots) RETURNS spot_hit STABLE LANGUAGE sql AS $$
	SELECT o.id, 1::float8 FROM comprel_e2e.spots o WHERE o.id <> s.id ORDER BY o.id LIMIT 1 $$;
CREATE FUNCTION add_spot(id int, name text) RETURNS spot_hit VOLATILE LANGUAGE sql AS $$
	INSERT INTO comprel_e2e.spots VALUES (id, name, 1) RETURNING ROW(id, 1)::comprel_e2e.spot_hit $$;
CREATE FUNCTION add_two(id int) RETURNS SETOF spot_hit VOLATILE LANGUAGE sql AS $$
	INSERT INTO comprel_e2e.spots VALUES (id, 'x', NULL), (id + 1, 'y', NULL) RETURNING id, 1::float8 $$;
CREATE FUNCTION add_list(id int) RETURNS spot_hit[] VOLATILE LANGUAGE sql AS $$
	INSERT INTO comprel_e2e.spots VALUES (id, 'l', NULL) RETURNING ARRAY[ROW(id, 1)::comprel_e2e.spot_hit, NULL] $$;
CREATE FUNCTION add_out(id int, OUT n int, OUT hit spot_hit) VOLATILE LANGUAGE sql AS $$
	INSERT INTO comprel_e2e.spots VALUES (id, 'o', NULL) RETURNING 7, ROW(id, 1)::comprel_e2e.spot_hit $$;
CREATE FUNCTION add_none() RETURNS spot_hit VOLATILE LANGUAGE sql AS $$ SELECT NULL::comprel_e2e.spot_hit $$;
RESET search_path;
`

// TestCompositeRelations: a foreignKey smart comment on a composite type
// resolves to the referenced row wherever a value of the type is read,
// including rows the volatile function returning it wrote.
func TestCompositeRelations(t *testing.T) {
	execAll(t, testConn(t), compositeRelSchemaSQL)
	t.Cleanup(func() { execAll(t, testConn(t), `DROP SCHEMA IF EXISTS comprel_e2e CASCADE`) })
	url := testServer(t, func(c *config.Config) { c.Schema.Schemas = []string{"comprel_e2e"} }).URL

	for _, tc := range []struct{ name, query, field, want string }{
		{"set", `{ hits { score spot { name cityByCityId { name } } } }`, "hits",
			`[{"score": 0.9, "spot": {"name": "pier", "cityByCityId": {"name": "Oslo"}}},
			  {"score": 0.5, "spot": {"name": "park", "cityByCityId": null}},
			  {"score": 0.1, "spot": null}, {"score": 0, "spot": null}]`},
		{"null value", `{ noHit { spot { name } } }`, "noHit", `null`},
		{"nested values", `{ hitGroups { label hits { spot { name } } best { spot { name } } } }`, "hitGroups",
			`[{"label": "all", "hits": [{"spot": {"name": "park"}}, {"spot": {"name": "pier"}}], "best": {"spot": {"name": "pier"}}}]`},
		{"computed column", `{ spotById(id: 1) { nearest { spot { name } } } }`, "spotById", `{"nearest": {"spot": {"name": "park"}}}`},
		{"mutation", `mutation { addSpot(input: {id: 10, name: "new"}) { clientMutationId spotHit { spotId spot { name cityByCityId { name } } } } }`, "addSpot",
			`{"clientMutationId": null, "spotHit": {"spotId": 10, "spot": {"name": "new", "cityByCityId": {"name": "Oslo"}}}}`},
		{"mutation with query", `mutation { addSpot(input: {id: 11, name: "q"}) { spotHit { spot { name } } query { spotById(id: 11) { name } } } }`, "addSpot",
			`{"spotHit": {"spot": {"name": "q"}}, "query": {"spotById": {"name": "q"}}}`},
		{"set mutation", `mutation { addTwo(input: {id: 20}) { spotHits { spot { name } } } }`, "addTwo",
			`{"spotHits": [{"spot": {"name": "x"}}, {"spot": {"name": "y"}}]}`},
		{"array mutation", `mutation { addList(input: {id: 30}) { spotHits { spot { name } } } }`, "addList",
			`{"spotHits": [{"spot": {"name": "l"}}, null]}`},
		{"record mutation", `mutation { addOut(input: {id: 40}) { result { n hit { spot { name } } } } }`, "addOut",
			`{"result": {"n": 7, "hit": {"spot": {"name": "o"}}}}`},
		{"null mutation", `mutation { addNone(input: {}) { spotHit { spot { name } } } }`, "addNone", `{"spotHit": null}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := post(t, url, tc.query, nil)
			requireNoErrors(t, res)
			if got, want := normalize(t, res.Data[tc.field]), normalizeStr(t, tc.want); got != want {
				t.Errorf("%s:\n got %s\nwant %s", tc.field, got, want)
			}
		})
	}
}
