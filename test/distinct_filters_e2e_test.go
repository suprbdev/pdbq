package e2e

import (
	"context"
	"slices"
	"testing"

	"github.com/suprbdev/pdbq/internal/config"
)

const distinctSchemaSQL = `
DROP SCHEMA IF EXISTS distinct_e2e CASCADE;
CREATE SCHEMA distinct_e2e;
CREATE TYPE distinct_e2e.mood AS ENUM ('happy', 'very sad');
CREATE DOMAIN distinct_e2e.label AS text;
CREATE TABLE distinct_e2e.items (
	id int PRIMARY KEY,
	name text, short varchar(10), num numeric, big int8, flag bool, at timestamptz, uid uuid,
	mood distinct_e2e.mood, label distinct_e2e.label, doc jsonb, raw json, ip inet, span int4range,
	gap interval, tags text[], moods distinct_e2e.mood[], labels distinct_e2e.label[], gaps interval[],
	spans int4range[], multi int4multirange
);
INSERT INTO distinct_e2e.items VALUES
	(1, 'a', 'a', 1.5, 10, true, '2026-01-01Z', '00000000-0000-0000-0000-000000000001', 'happy', 'a',
		'{"k": 1}', '{"k": 1}', '10.0.0.1', '[1,5)', '1 day', '{a,b}', '{happy}', '{a,b}', '{1 day}', '{"[1,5)"}', '{[1,5)}'),
	(2, 'b', 'b', 2.5, 20, false, '2026-02-01Z', '00000000-0000-0000-0000-000000000002', 'very sad', 'b',
		'{"k": 2}', '{"k": 2}', '10.0.0.2', '[2,6)', '2 days', '{b}', '{"very sad"}', '{b}', '{2 days}', '{"[2,6)"}', '{[2,6)}');
INSERT INTO distinct_e2e.items (id) VALUES (3);
CREATE FUNCTION distinct_e2e.items_upper_name(i distinct_e2e.items) RETURNS text
	STABLE LANGUAGE sql AS $$ SELECT upper(i.name) $$;
`

// TestDistinctFilters checks that distinctFrom and notDistinctFrom treat NULL
// as an ordinary value on every type equalTo accepts, that they stay exact
// complements under not, and that equalTo keeps SQL's NULL semantics. Row 1
// holds the operand, row 2 another value and row 3 NULL.
func TestDistinctFilters(t *testing.T) {
	conn := testConn(t)
	execAll(t, conn, distinctSchemaSQL)
	t.Cleanup(func() { _, _ = conn.Exec(context.Background(), `DROP SCHEMA IF EXISTS distinct_e2e CASCADE`) })
	hs := testServer(t, func(c *config.Config) {
		c.Schema.Schemas = []string{"distinct_e2e"}
		c.Filters.IndexedOnly = false
	})

	for _, tc := range []struct{ field, operand string }{
		{"name", `"a"`},
		{"short", `"a"`},
		{"num", `"1.5"`},
		{"big", `"10"`},
		{"flag", `true`},
		{"at", `"2026-01-01T00:00:00Z"`},
		{"uid", `"00000000-0000-0000-0000-000000000001"`},
		{"mood", `HAPPY`},
		{"label", `"a"`},
		{"doc", `{k: 1}`},
		{"raw", `{k: 1}`},
		{"ip", `"10.0.0.1"`},
		{"span", `{start: {value: 1, inclusive: true}, end: {value: 5, inclusive: false}}`},
		{"gap", `{days: 1}`},
		{"tags", `["a", "b"]`},
		{"moods", `[HAPPY]`},
		{"labels", `["a", "b"]`},
		{"gaps", `[{days: 1}]`},
		{"spans", `["[1,5)"]`},
		{"multi", `[{start: {value: 1, inclusive: true}, end: {value: 5, inclusive: false}}]`},
		{"upperName", `"A"`},
	} {
		t.Run(tc.field, func(t *testing.T) {
			for _, c := range []struct {
				filter string
				want   []int
			}{
				{`{` + tc.field + `: {equalTo: ` + tc.operand + `}}`, []int{1}},
				{`{` + tc.field + `: {notDistinctFrom: ` + tc.operand + `}}`, []int{1}},
				{`{` + tc.field + `: {distinctFrom: ` + tc.operand + `}}`, []int{2, 3}},
				{`{not: {` + tc.field + `: {equalTo: ` + tc.operand + `}}}`, []int{2}},
				{`{not: {` + tc.field + `: {notDistinctFrom: ` + tc.operand + `}}}`, []int{2, 3}},
				{`{not: {` + tc.field + `: {distinctFrom: ` + tc.operand + `}}}`, []int{1}},
				{`{` + tc.field + `: {distinctFrom: null}}`, []int{1, 2, 3}},
			} {
				res := post(t, hs.URL, `{ allItems(filter: `+c.filter+`, orderBy: [PRIMARY_KEY_ASC]) { nodes { id } } }`, nil)
				if len(res.Errors) > 0 {
					t.Errorf("%s: %v", c.filter, res.Errors)
					continue
				}
				if got := docIDs(t, res.Data["allItems"]); !slices.Equal(got, c.want) {
					t.Errorf("%s = %v, want %v", c.filter, got, c.want)
				}
			}
		})
	}
}
