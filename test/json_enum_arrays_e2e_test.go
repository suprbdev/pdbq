package e2e

import (
	"context"
	"slices"
	"testing"

	"github.com/suprbdev/pdbq/internal/config"
)

const jsonEnumSchemaSQL = `
DROP SCHEMA IF EXISTS jsonenum_e2e CASCADE;
CREATE SCHEMA jsonenum_e2e;
CREATE TYPE jsonenum_e2e.mood AS ENUM ('happy', 'very sad');
CREATE DOMAIN jsonenum_e2e.feeling AS jsonenum_e2e.mood;
CREATE DOMAIN jsonenum_e2e.payload AS json;
CREATE TYPE jsonenum_e2e.pair AS (ms jsonenum_e2e.mood[], js json[]);
CREATE TABLE jsonenum_e2e.items (
	id int PRIMARY KEY, moods jsonenum_e2e.mood[], pair jsonenum_e2e.pair,
	raw json, raws json[], docs jsonb[],
	feeling jsonenum_e2e.feeling, feelings jsonenum_e2e.feeling[], payloads jsonenum_e2e.payload[]
);
CREATE TABLE jsonenum_e2e.kids (
	id int PRIMARY KEY, item_id int REFERENCES jsonenum_e2e.items, moods jsonenum_e2e.mood[], raw json, doc jsonb,
	feeling jsonenum_e2e.feeling, flag bool, ref uuid
);
INSERT INTO jsonenum_e2e.items (id, moods, raw, raws, docs) VALUES
	(1, '{happy}', '{"k": 2}', ARRAY['{"k": 1}']::json[], ARRAY['{"k": 1}']::jsonb[]),
	(2, '{"very sad"}', '{"k": 1}', ARRAY['{"k": 2}']::json[], ARRAY['{"k": 2}']::jsonb[]),
	(3, NULL, NULL, NULL, NULL),
	(4, '{happy}', '{"k":2}', NULL, NULL),
	(5, NULL, '{"k": 3, "z": 1}', NULL, NULL),
	(6, NULL, NULL, NULL, NULL),
	(7, NULL, '{"k": 1}', NULL, NULL);
UPDATE jsonenum_e2e.items SET feeling = 'very sad', feelings = '{"very sad"}', payloads = ARRAY['{"k": 2}'::jsonenum_e2e.payload] WHERE id = 1;
UPDATE jsonenum_e2e.items SET feeling = 'happy', feelings = '{happy}', payloads = ARRAY['{"k":1}'::jsonenum_e2e.payload] WHERE id = 2;
INSERT INTO jsonenum_e2e.kids (id, item_id, raw, doc, feeling, flag, ref) VALUES
	(1, 1, '5', '5', 'very sad', true, '00000000-0000-0000-0000-000000000005'),
	(2, 1, '1', '1', 'happy', false, '00000000-0000-0000-0000-000000000001'),
	(3, 2, '3', '3', 'very sad', true, '00000000-0000-0000-0000-000000000003'),
	(4, 3, NULL, NULL, NULL, NULL, NULL);
CREATE FUNCTION jsonenum_e2e.mood_count(ms jsonenum_e2e.mood[]) RETURNS int
	STABLE LANGUAGE sql AS $$ SELECT cardinality(ms) $$;
CREATE FUNCTION jsonenum_e2e.log_moods(ms jsonenum_e2e.mood[]) RETURNS int
	VOLATILE LANGUAGE sql AS $$ SELECT cardinality(ms) $$;
CREATE FUNCTION jsonenum_e2e.items_calc(i jsonenum_e2e.items) RETURNS json
	STABLE LANGUAGE sql AS $$ SELECT i.raw $$;
`

// setupJSONEnum creates the jsonenum_e2e schema and serves it with every
// column filterable.
func setupJSONEnum(t *testing.T) string {
	t.Helper()
	conn := testConn(t)
	execAll(t, conn, jsonEnumSchemaSQL)
	t.Cleanup(func() { _, _ = conn.Exec(context.Background(), `DROP SCHEMA IF EXISTS jsonenum_e2e CASCADE`) })
	return testServer(t, func(c *config.Config) {
		c.Schema.Schemas = []string{"jsonenum_e2e"}
		c.Filters.IndexedOnly = false
	}).URL
}

// TestArrayInputs writes enum and json arrays through every kind of mutation,
// function argument and nested input.
func TestArrayInputs(t *testing.T) {
	url := setupJSONEnum(t)
	for _, tc := range []struct{ name, query, field, want string }{
		{"create", `mutation { createItem(input: {item: {id: 10, moods: [HAPPY, VERY_SAD]}}) { item { moods } } }`,
			"createItem", `{"item": {"moods": ["HAPPY", "VERY_SAD"]}}`},
		{"create empty", `mutation { createItem(input: {item: {id: 11, moods: []}}) { item { moods } } }`,
			"createItem", `{"item": {"moods": []}}`},
		{"update", `mutation { updateItemById(input: {id: 10, itemPatch: {moods: [VERY_SAD]}}) { item { moods } } }`,
			"updateItemById", `{"item": {"moods": ["VERY_SAD"]}}`},
		{"upsert", `mutation { upsertItemById(input: {item: {id: 10, moods: [HAPPY]}}) { item { moods } } }`,
			"upsertItemById", `{"item": {"moods": ["HAPPY"]}}`},
		{"create many", `mutation { createManyItems(input: {items: [{id: 12, moods: [HAPPY]}, {id: 13, moods: [VERY_SAD]}]}) { items { moods } } }`,
			"createManyItems", `{"items": [{"moods": ["HAPPY"]}, {"moods": ["VERY_SAD"]}]}`},
		{"update many", `mutation { updateManyItems(input: {filter: {id: {equalTo: 12}}, itemPatch: {moods: [VERY_SAD]}}) { items { moods } } }`,
			"updateManyItems", `{"items": [{"moods": ["VERY_SAD"]}]}`},
		{"nested create", `mutation { createKid(input: {kid: {id: 20, moods: [VERY_SAD], itemByItemId: {create: {id: 21, moods: [HAPPY]}}}}) { kid { moods itemByItemId { moods } } } }`,
			"createKid", `{"kid": {"moods": ["VERY_SAD"], "itemByItemId": {"moods": ["HAPPY"]}}}`},
		{"composite attribute", `mutation { createItem(input: {item: {id: 14, pair: {ms: [VERY_SAD], js: [{k: 1}]}}}) { item { pair { ms js } } } }`,
			"createItem", `{"item": {"pair": {"ms": ["VERY_SAD"], "js": [{"k": 1}]}}}`},
		{"json arrays", `mutation { createItem(input: {item: {id: 15, raws: [{k: 1}, [1, 2], "x"], docs: [{k: 1}, [1, 2], "x"]}}) { item { raws docs } } }`,
			"createItem", `{"item": {"raws": [{"k": 1}, [1, 2], "x"], "docs": [{"k": 1}, [1, 2], "x"]}}`},
		{"function argument", `{ moodCount(ms: [HAPPY, VERY_SAD]) }`, "moodCount", `2`},
		{"mutation argument", `mutation { logMoods(input: {ms: [VERY_SAD]}) { integer } }`, "logMoods", `{"integer": 1}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := post(t, url, tc.query, nil)
			requireNoErrors(t, res)
			if got := normalize(t, res.Data[tc.field]); got != normalizeStr(t, tc.want) {
				t.Errorf("got %s, want %s", got, tc.want)
			}
		})
	}
}

// TestJSONColumnComparisons filters, orders and de-duplicates by json values,
// which compare as jsonb so formatting differences do not matter, by domains
// over an enum, and by to-many columns whose type has no MIN or MAX.
func TestJSONColumnComparisons(t *testing.T) {
	url := setupJSONEnum(t)
	for _, tc := range []struct {
		args string
		want []int
	}{
		{`condition: {moods: [HAPPY]}`, []int{1, 4}},
		{`condition: {raw: {k: 2}}`, []int{1, 4}},
		{`condition: {raw: null}`, []int{3, 6}},
		{`condition: {raws: [{k: 1}]}`, []int{1}},
		{`condition: {docs: [{k: 1}]}`, []int{1}},
		{`filter: {raw: {equalTo: {k: 2}}}`, []int{1, 4}},
		{`filter: {raw: {contains: {z: 1}}}`, []int{5}},
		{`filter: {raw: {containedBy: {k: 1, y: 1}}}`, []int{2, 7}},
		{`filter: {raw: {containsKey: "z"}}`, []int{5}},
		{`filter: {calc: {containsKey: "z"}}`, []int{5}},
		{`filter: {raws: {equalTo: [{k: 2}]}}`, []int{2}},
		{`filter: {raws: {overlaps: [{k: 1}, {k: 3}]}}`, []int{1}},
		{`orderBy: [RAW_ASC]`, []int{2, 7, 1, 4, 5, 3, 6}},
		{`orderBy: [CALC_ASC]`, []int{2, 7, 1, 4, 5, 3, 6}},
		{`orderBy: [RAWS_DESC]`, []int{2, 1, 3, 4, 5, 6, 7}},
		{`orderBy: [KIDS_BY_ITEM_ID__RAW_ASC], first: 3`, []int{1, 2, 3}},
		{`orderBy: [KIDS_BY_ITEM_ID__DOC_DESC], first: 3`, []int{1, 2, 3}},
		{`condition: {feeling: HAPPY, feelings: [HAPPY], payloads: [{k: 1}]}`, []int{2}},
		{`filter: {feeling: {in: [HAPPY], distinctFrom: VERY_SAD}}`, []int{2}},
		{`filter: {feeling: {greaterThan: HAPPY}}`, []int{1}},
		{`filter: {feelings: {equalTo: [HAPPY], contains: [HAPPY]}}`, []int{2}},
		{`filter: {payloads: {equalTo: [{k: 2}], overlaps: [{k: 2}]}}`, []int{1}},
		{`orderBy: [KIDS_BY_ITEM_ID__FEELING_ASC], first: 3`, []int{1, 2, 3}},
		{`orderBy: [KIDS_BY_ITEM_ID__FLAG_ASC], first: 3`, []int{1, 2, 3}},
		{`orderBy: [KIDS_BY_ITEM_ID__REF_ASC], first: 3`, []int{1, 2, 3}},
		{`orderBy: [KIDS_BY_ITEM_ID__REF_DESC], first: 3`, []int{1, 2, 3}},
		{`distinctOn: [RAW], orderBy: [RAW_ASC]`, []int{2, 1, 5, 3}},
		{`distinctOn: [RAWS], orderBy: [RAWS_ASC]`, []int{1, 2, 3}},
	} {
		t.Run(tc.args, func(t *testing.T) {
			res := post(t, url, `{ allItems(`+tc.args+`) { totalCount nodes { id } } }`, nil)
			requireNoErrors(t, res)
			if got := docIDs(t, res.Data["allItems"]); !slices.Equal(got, tc.want) {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}

	t.Run("forward relation", func(t *testing.T) {
		res := post(t, url, `{ allKids(orderBy: [ITEM_BY_ITEM_ID__RAW_ASC]) { nodes { id } } }`, nil)
		requireNoErrors(t, res)
		if got := docIDs(t, res.Data["allKids"]); !slices.Equal(got, []int{3, 1, 2, 4}) {
			t.Errorf("got %v", got)
		}
	})

	conn := testConn(t)
	for _, tc := range []struct{ order, sql string }{
		{"RAW_ASC", "raw::jsonb, id"},
		{"RAW_DESC", "raw::jsonb DESC NULLS LAST, id"},
		{"FEELING_ASC", "feeling, id"},
		{"FEELING_DESC", "feeling DESC NULLS LAST, id"},
		{"KIDS_BY_ITEM_ID__RAW_DESC", `(SELECT raw::jsonb FROM jsonenum_e2e.kids WHERE item_id = i.id AND raw IS NOT NULL ORDER BY raw::jsonb DESC LIMIT 1) DESC NULLS LAST, id`},
	} {
		want := queryIDs(t, conn, `SELECT id FROM jsonenum_e2e.items i ORDER BY `+tc.sql)
		for _, backward := range []bool{false, true} {
			if got := ksWalk(t, url, "allItems", tc.order, backward); !slices.Equal(got, want) {
				t.Errorf("%s, backward %v: got %v, want %v", tc.order, backward, got, want)
			}
		}
	}
}
