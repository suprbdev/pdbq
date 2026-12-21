package e2e

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/suprbdev/pdbq/internal/config"
)

// TestReadableEnumTable covers "@behavior +*" on an @enum table: the table is
// an ordinary object type next to its enum, and referencing columns are typed
// as the enum while keeping their relation.
func TestReadableEnumTable(t *testing.T) {
	conn := testConn(t)
	execAll(t, conn,
		`CREATE TABLE kt_unit (code text PRIMARY KEY, label text NOT NULL, factor integer NOT NULL, base text REFERENCES kt_unit)`,
		`COMMENT ON TABLE kt_unit IS E'@enum\n@behavior +* -delete\nA unit of length.'`,
		`INSERT INTO kt_unit VALUES ('m', 'Metre', 1, NULL), ('km', 'Kilometre', 1000, 'm')`,
		`CREATE TABLE kt_item (id integer PRIMARY KEY, name text NOT NULL, unit text REFERENCES kt_unit)`,
		`CREATE INDEX ON kt_item (unit)`,
		`INSERT INTO kt_item VALUES (1, 'marathon', 'km'), (2, 'table', 'm'), (3, 'sprint', 'm')`,
		`CREATE FUNCTION kt_unit_title(u kt_unit) RETURNS text STABLE LANGUAGE sql AS $$ SELECT u.label || ' (' || u.code || ')' $$`,
		`CREATE FUNCTION kt_largest() RETURNS kt_unit STABLE LANGUAGE sql AS $$ SELECT * FROM kt_unit ORDER BY factor DESC LIMIT 1 $$`,
	)
	t.Cleanup(func() {
		_, _ = conn.Exec(context.Background(), `DROP FUNCTION kt_largest(), kt_unit_title(kt_unit); DROP TABLE kt_item, kt_unit`)
	})
	hs := testServer(t, func(c *config.Config) {
		c.Filters.IndexedOnly = false
		c.Aggregates.Enabled = true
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

	t.Run("types", func(t *testing.T) {
		query(t, `{ enum: __type(name: "KtUnitEnum") { kind enumValues { name } } table: __type(name: "KtUnit") { kind description } }`,
			`{"enum": {"kind": "ENUM", "enumValues": [{"name": "KM"}, {"name": "M"}]}, "table": {"kind": "OBJECT", "description": "A unit of length."}}`)
	})
	t.Run("relations", func(t *testing.T) {
		query(t, `{
			allKtItems(orderBy: [ID_ASC], first: 2) { nodes { unit ktUnitByUnit { code title base ktUnitByBase { label } } } }
			allKtUnits(orderBy: [FACTOR_ASC]) { nodes { code ktItemsByUnit(filter: {unit: {in: [M, KM]}}) { totalCount } } }
		}`, `{
			"allKtItems": {"nodes": [
				{"unit": "KM", "ktUnitByUnit": {"code": "km", "title": "Kilometre (km)", "base": "M", "ktUnitByBase": {"label": "Metre"}}},
				{"unit": "M", "ktUnitByUnit": {"code": "m", "title": "Metre (m)", "base": null, "ktUnitByBase": null}}]},
			"allKtUnits": {"nodes": [{"code": "m", "ktItemsByUnit": {"totalCount": 2}}, {"code": "km", "ktItemsByUnit": {"totalCount": 1}}]}
		}`)
	})
	t.Run("filters and ordering", func(t *testing.T) {
		query(t, `{
			column: allKtItems(filter: {unit: {equalTo: KM}}) { nodes { id } }
			relation: allKtItems(filter: {ktUnitByUnit: {factor: {greaterThan: 1}}}) { nodes { id } }
			ordered: allKtItems(orderBy: [KT_UNIT_BY_UNIT__FACTOR_DESC, ID_ASC]) { nodes { id } }
			units: allKtUnits(filter: {code: {startsWith: "k"}}) { nodes { code } }
		}`, `{"column": {"nodes": [{"id": 1}]}, "relation": {"nodes": [{"id": 1}]},
			"ordered": {"nodes": [{"id": 1}, {"id": 2}, {"id": 3}]}, "units": {"nodes": [{"code": "km"}]}}`)
	})
	t.Run("lookup, function and aggregates", func(t *testing.T) {
		query(t, `{
			ktUnitByCode(code: "km") { label }
			ktLargest { code label }
			allKtItems { groupedAggregates(groupBy: [UNIT]) { keys distinctCount { id } } }
		}`, `{"ktUnitByCode": {"label": "Kilometre"}, "ktLargest": {"code": "km", "label": "Kilometre"},
			"allKtItems": {"groupedAggregates": [{"keys": ["KM"], "distinctCount": {"id": "1"}}, {"keys": ["M"], "distinctCount": {"id": "2"}}]}}`)
	})
	t.Run("mutations", func(t *testing.T) {
		query(t, `mutation { createKtItem(input: {ktItem: {id: 4, name: "walk", unit: KM}}) { ktItem { unit ktUnitByUnit { label } } } }`,
			`{"createKtItem": {"ktItem": {"unit": "KM", "ktUnitByUnit": {"label": "Kilometre"}}}}`)
		query(t, `mutation { createKtItem(input: {ktItem: {id: 5, name: "hop", ktUnitByUnit: {connectByCode: {code: "m"}}}}) { ktItem { unit } } }`,
			`{"createKtItem": {"ktItem": {"unit": "M"}}}`)
		query(t, `mutation { updateKtUnitByCode(input: {code: "m", ktUnitPatch: {label: "Meter"}}) { ktUnit { code label } } }`,
			`{"updateKtUnitByCode": {"ktUnit": {"code": "m", "label": "Meter"}}}`)
		res := post(t, hs.URL, `mutation { deleteKtUnitByCode(input: {code: "m"}) { clientMutationId } }`, nil)
		if len(res.Errors) == 0 || !strings.Contains(res.Errors[0].Message, "deleteKtUnitByCode") {
			t.Errorf("-delete ignored: %+v", res.Errors)
		}
	})
}
