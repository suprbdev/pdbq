package e2e

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/suprbdev/pdbq/internal/config"
)

// TestSingleRelations covers schema.single_relations: a backward relation
// over a foreign key that is a primary key or unique constraint is a
// nullable object, and one over a partial unique index stays a connection.
func TestSingleRelations(t *testing.T) {
	conn := testConn(t)
	execAll(t, conn,
		`CREATE TABLE sr_one (id integer PRIMARY KEY, name text NOT NULL)`,
		`CREATE TABLE sr_one_ext (one_id integer PRIMARY KEY REFERENCES sr_one, v text, ref uuid, flag boolean)`,
		`CREATE TABLE sr_badge (id integer PRIMARY KEY, one_id integer UNIQUE REFERENCES sr_one)`,
		`CREATE TABLE sr_current (id integer PRIMARY KEY, one_id integer REFERENCES sr_one, active boolean NOT NULL)`,
		`CREATE UNIQUE INDEX sr_current_active ON sr_current (one_id) WHERE active`,
		`INSERT INTO sr_one VALUES (1, 'first'), (2, 'second'), (3, 'third')`,
		`INSERT INTO sr_one_ext VALUES
			(1, 'x', '00000000-0000-0000-0000-000000000001', false),
			(3, 'y', '00000000-0000-0000-0000-000000000003', true)`,
		`INSERT INTO sr_badge VALUES (10, 1), (11, NULL)`,
		`INSERT INTO sr_current VALUES (20, 1, true), (21, 1, false)`,
	)
	t.Cleanup(func() {
		_, _ = conn.Exec(context.Background(), `DROP TABLE sr_current, sr_badge, sr_one_ext, sr_one`)
	})
	hs := testServer(t, func(c *config.Config) {
		c.Schema.SingleRelations = true
		c.Filters.IndexedOnly = false
	})
	query := func(t *testing.T, q, want string) {
		t.Helper()
		res := post(t, hs.URL, q, nil)
		requireNoErrors(t, res)
		b, _ := json.Marshal(res.Data)
		if got := normalize(t, b); got != normalizeStr(t, want) {
			t.Errorf("got  %s\nwant %s", got, want)
		}
	}

	t.Run("selection", func(t *testing.T) {
		query(t, `{ allSrOnes(orderBy: [ID_ASC], first: 2) { nodes {
			id
			srOneExtByOneId { v srOneByOneId { name } }
			srBadgeByOneId { id }
			srCurrentsByOneId(orderBy: [ID_ASC]) { nodes { id } }
		} } }`, `{"allSrOnes": {"nodes": [
			{"id": 1, "srOneExtByOneId": {"v": "x", "srOneByOneId": {"name": "first"}}, "srBadgeByOneId": {"id": 10},
			 "srCurrentsByOneId": {"nodes": [{"id": 20}, {"id": 21}]}},
			{"id": 2, "srOneExtByOneId": null, "srBadgeByOneId": null, "srCurrentsByOneId": {"nodes": []}}
		]}}`)
	})
	t.Run("filters", func(t *testing.T) {
		query(t, `{
			match: allSrOnes(filter: {srOneExtByOneId: {v: {equalTo: "y"}}}) { nodes { id } }
			missing: allSrOnes(filter: {srOneExtByOneIdExists: false}) { nodes { id } }
			not: allSrOnes(filter: {not: {srOneExtByOneId: {v: {equalTo: "y"}}}}, orderBy: [ID_ASC]) { nodes { id } }
		}`, `{"match": {"nodes": [{"id": 3}]}, "missing": {"nodes": [{"id": 2}]}, "not": {"nodes": [{"id": 1}, {"id": 2}]}}`)
	})
	t.Run("ordering by columns without MIN or MAX", func(t *testing.T) {
		query(t, `{
			ref: allSrOnes(orderBy: [SR_ONE_EXT_BY_ONE_ID__REF_DESC]) { nodes { id } }
			flag: allSrOnes(orderBy: [SR_ONE_EXT_BY_ONE_ID__FLAG_DESC]) { nodes { id } }
		}`, `{"ref": {"nodes": [{"id": 3}, {"id": 1}, {"id": 2}]}, "flag": {"nodes": [{"id": 3}, {"id": 1}, {"id": 2}]}}`)
	})
	t.Run("nested mutation", func(t *testing.T) {
		query(t, `mutation { createSrOne(input: {srOne: {id: 4, name: "fourth", srOneExtByOneId: {create: {v: "z"}}}}) {
			srOne { name srOneExtByOneId { v } }
		} }`, `{"createSrOne": {"srOne": {"name": "fourth", "srOneExtByOneId": {"v": "z"}}}}`)
	})
}
