package e2e

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/suprbdev/pdbq/internal/config"
)

const optInFieldsSQL = `
DROP SCHEMA IF EXISTS optin_e2e CASCADE;
CREATE SCHEMA optin_e2e;
CREATE TABLE optin_e2e.owners (id integer PRIMARY KEY, name text NOT NULL UNIQUE);
CREATE TABLE optin_e2e.items (
	id integer PRIMARY KEY, owner_id integer REFERENCES optin_e2e.owners, kind text NOT NULL, spot geometry(Point, 4326));
CREATE TABLE optin_e2e.stock (site text, item bigint, qty integer NOT NULL, PRIMARY KEY (site, item));
CREATE VIEW optin_e2e.kinds AS SELECT DISTINCT kind FROM optin_e2e.items;
CREATE TABLE optin_e2e.quiet (id integer PRIMARY KEY);
COMMENT ON TABLE optin_e2e.quiet IS '@list off';
INSERT INTO optin_e2e.owners VALUES (1, 'ann'), (2, 'bob'), (3, 'cat');
INSERT INTO optin_e2e.items SELECT i, CASE WHEN i <= 5 THEN 1 ELSE 2 END, CASE WHEN i % 2 = 0 THEN 'even' ELSE 'odd' END,
	ST_SetSRID(ST_MakePoint(i, 0), 4326) FROM generate_series(1, 8) AS i;
INSERT INTO optin_e2e.stock VALUES ('oslo', 9007199254740993, 5);
GRANT USAGE ON SCHEMA optin_e2e TO anonymous, app_user;
GRANT ALL ON ALL TABLES IN SCHEMA optin_e2e TO anonymous, app_user;
`

// checkResponse posts query and compares the whole response with want.
func checkResponse(t *testing.T, url, query, want string) {
	t.Helper()
	var got, exp any
	body := postRaw(t, url, query, nil)
	mustUnmarshal(t, json.RawMessage(body), &got)
	mustUnmarshal(t, json.RawMessage(want), &exp)
	if !reflect.DeepEqual(got, exp) {
		t.Errorf("%s:\n got %s\nwant %s", query, body, want)
	}
}

// TestSimpleLists reads plain lists with limits.max_page_size 3: the
// connection's arguments apply, a list without first is cut and reported in
// the truncated extension, and one sized with first is not.
func TestSimpleLists(t *testing.T) {
	execAll(t, testConn(t), optInFieldsSQL)
	t.Cleanup(func() { execAll(t, testConn(t), `DROP SCHEMA IF EXISTS optin_e2e CASCADE`) })
	url := testServer(t, func(c *config.Config) {
		c.Schema.Schemas = []string{"optin_e2e"}
		c.Schema.SimpleLists = true
		c.Filters.IndexedOnly = false
		c.Limits.MaxPageSize = 3
	}).URL
	for _, tc := range []struct{ name, query, want string }{
		{"whole table", `{ allOwnersList { name } }`, `{"data":{"allOwnersList":[{"name":"ann"},{"name":"bob"},{"name":"cat"}]}}`},
		{"cut", `{ l: allItemsList(orderBy: [ID_DESC], offset: 1) { id } }`,
			`{"data":{"l":[{"id":7},{"id":6},{"id":5}]},"extensions":{"truncated":[{"path":["l"],"limit":3}]}}`},
		{"offset to the end", `{ allItemsList(offset: 5) { id } }`, `{"data":{"allItemsList":[{"id":6},{"id":7},{"id":8}]}}`},
		{"sized", `{ allItemsList(first: 3) { id } }`, `{"data":{"allItemsList":[{"id":1},{"id":2},{"id":3}]}}`},
		{"none", `{ allItemsList(first: 0) { id } }`, `{"data":{"allItemsList":[]}}`},
		{"filter and condition", `{ allItemsList(filter: {kind: {equalTo: "even"}}, condition: {ownerId: 1}) { id } }`,
			`{"data":{"allItemsList":[{"id":2},{"id":4}]}}`},
		{"distinct", `{ allItemsList(distinctOn: [KIND], orderBy: [KIND_DESC, ID_DESC]) { id kind } }`,
			`{"data":{"allItemsList":[{"id":7,"kind":"odd"},{"id":8,"kind":"even"}]}}`},
		{"distinct cut", `{ allItemsList(distinctOn: [ID], offset: 2) { id } }`,
			`{"data":{"allItemsList":[{"id":3},{"id":4},{"id":5}]},"extensions":{"truncated":[{"path":["allItemsList"],"limit":3}]}}`},
		{"near", `{ allItemsList(first: 2, near: {spot: {type: "Point", coordinates: [6.2, 0]}}, orderBy: [SPOT_DISTANCE_ASC]) { id } }`,
			`{"data":{"allItemsList":[{"id":6},{"id":7}]}}`},
		{"no primary key", `{ allKindsList(orderBy: [KIND_ASC]) { kind } }`, `{"data":{"allKindsList":[{"kind":"even"},{"kind":"odd"}]}}`},
		{"relations", `{ allOwnersList { itemsByOwnerIdList { id ownerByOwnerId { name } } } }`,
			`{"data":{"allOwnersList":[
				{"itemsByOwnerIdList":[{"id":1,"ownerByOwnerId":{"name":"ann"}},{"id":2,"ownerByOwnerId":{"name":"ann"}},{"id":3,"ownerByOwnerId":{"name":"ann"}}]},
				{"itemsByOwnerIdList":[{"id":6,"ownerByOwnerId":{"name":"bob"}},{"id":7,"ownerByOwnerId":{"name":"bob"}},{"id":8,"ownerByOwnerId":{"name":"bob"}}]},
				{"itemsByOwnerIdList":[]}]},
			"extensions":{"truncated":[{"path":["allOwnersList",0,"itemsByOwnerIdList"],"limit":3}]}}`},
		{"below a connection", `{ allOwners(first: 1) { nodes { itemsByOwnerIdList(first: 1, offset: 4) { id } } } }`,
			`{"data":{"allOwners":{"nodes":[{"itemsByOwnerIdList":[{"id":5}]}]}}}`},
		{"in a payload", `mutation { createOwner(input: {owner: {id: 4, name: "dan"}}) { query { allOwnersList(offset: 1) { id } } } }`,
			`{"data":{"createOwner":{"query":{"allOwnersList":[{"id":2},{"id":3},{"id":4}]}}}}`},
	} {
		t.Run(tc.name, func(t *testing.T) { checkResponse(t, url, tc.query, tc.want) })
	}
	for query, want := range map[string]string{
		`{ allItemsList(first: 4) { id } }`: "exceeds the maximum page size of 3",
		`{ allQuietsList { id } }`:          `Cannot query field \"allQuietsList\"`,
	} {
		if body := postRaw(t, url, query, nil); !strings.Contains(body, want) {
			t.Errorf("%s: %s, want an error with %s", query, body, want)
		}
	}
}

// TestSimpleListStream streams a plain list: its items arrive in batches,
// and the list cut at the page size is reported once.
func TestSimpleListStream(t *testing.T) {
	execAll(t, testConn(t), optInFieldsSQL)
	t.Cleanup(func() { execAll(t, testConn(t), `DROP SCHEMA IF EXISTS optin_e2e CASCADE`) })
	for _, tc := range []struct {
		name, args     string
		max, batch     int
		ids, truncated string
	}{
		{"cut inside a batch", "", 5, 3, "1 2 3 4 5", `["allItemsList"]`},
		{"cut at a batch's end", "", 5, 2, "1 2 3 4 5", `["allItemsList"]`},
		{"not cut", "", 8, 3, "1 2 3 4 5 6 7 8", ""},
		{"sized", "(first: 4, offset: 2)", 5, 2, "3 4 5 6", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := incServer(t, func(c *config.Config) {
				c.Schema.Schemas = []string{"optin_e2e"}
				c.Schema.SimpleLists = true
				c.Limits.MaxPageSize = tc.max
				c.Incremental.StreamBatchSize = tc.batch
				c.Roles.Anonymous = "anonymous"
			})
			parts := readParts(t, incPost(t, f.http, `{ allItemsList`+tc.args+` @stream(initialCount: 1) { id } }`, "multipart/mixed", ""), "incrementalSpec=v0.2")
			if len(parts) < 3 {
				t.Errorf("%d payloads, want the items after the first streamed", len(parts))
			}
			var ids, truncated []string
			for _, p := range parts {
				var m struct {
					Data        struct{ AllItemsList []struct{ ID int } }
					Incremental []struct{ Items []struct{ ID int } }
					Extensions  struct {
						Truncated []struct{ Path json.RawMessage }
					}
				}
				mustUnmarshal(t, p, &m)
				items := m.Data.AllItemsList
				for _, inc := range m.Incremental {
					items = append(items, inc.Items...)
				}
				for _, it := range items {
					ids = append(ids, fmt.Sprint(it.ID))
				}
				for _, tr := range m.Extensions.Truncated {
					truncated = append(truncated, string(tr.Path))
				}
			}
			if got := strings.Join(ids, " "); got != tc.ids {
				t.Errorf("items %s, want %s", got, tc.ids)
			}
			if got := strings.Join(truncated, " "); got != tc.truncated {
				t.Errorf("truncated %s, want %s", got, tc.truncated)
			}
		})
	}
}

// TestNodeIDFields reads, updates and deletes rows by nodeId, and checks
// that a nodeId of another type never reaches the table's rows.
func TestNodeIDFields(t *testing.T) {
	execAll(t, testConn(t), optInFieldsSQL)
	t.Cleanup(func() { execAll(t, testConn(t), `DROP SCHEMA IF EXISTS optin_e2e CASCADE`) })
	url := testServer(t, func(c *config.Config) {
		c.Schema.Schemas = []string{"optin_e2e"}
		c.Schema.NodeIDFields = true
	}).URL
	id := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	owner1, item1, stock := id(`["Owner", 1]`), id(`["Item", 1]`), id(`["Stock", "oslo", 9007199254740993]`)

	for _, tc := range []struct{ name, query, want string }{
		{"lookup", `{ ownerByNodeId(nodeId: "` + owner1 + `") { nodeId name } }`, `{"data":{"ownerByNodeId":{"nodeId":"` + owner1 + `","name":"ann"}}}`},
		{"composite key", `{ stockByNodeId(nodeId: "` + stock + `") { nodeId item qty } }`,
			`{"data":{"stockByNodeId":{"nodeId":"` + stock + `","item":"9007199254740993","qty":5}}}`},
		{"missing row", `{ ownerByNodeId(nodeId: "` + id(`["Owner", 99]`) + `") { name } }`, `{"data":{"ownerByNodeId":null}}`},
		{"update", `mutation { updateStockByNodeId(input: {clientMutationId: "m", nodeId: "` + stock + `", stockPatch: {qty: 6}}) { clientMutationId stock { qty } } }`,
			`{"data":{"updateStockByNodeId":{"clientMutationId":"m","stock":{"qty":6}}}}`},
		{"nested update", `mutation { updateOwnerByNodeId(input: {nodeId: "` + owner1 + `", ownerPatch: {name: "eve", itemsByOwnerId: {create: [{id: 50, kind: "new"}]}}}) { owner { name itemsByOwnerId(offset: 5) { nodes { id } } } } }`,
			`{"data":{"updateOwnerByNodeId":{"owner":{"name":"eve","itemsByOwnerId":{"nodes":[{"id":50}]}}}}}`},
		{"delete", `mutation { deleteStockByNodeId(input: {nodeId: "` + stock + `"}) { deletedStockNodeId stock { site } } }`,
			`{"data":{"deleteStockByNodeId":{"deletedStockNodeId":"` + stock + `","stock":{"site":"oslo"}}}}`},
	} {
		t.Run(tc.name, func(t *testing.T) { checkResponse(t, url, tc.query, tc.want) })
	}

	for _, tc := range []struct{ name, query, message, code string }{
		{"lookup of another type", `{ ownerByNodeId(nodeId: "` + item1 + `") { name } }`, "nodeId does not identify a row of type Owner", "invalid_argument"},
		{"update of another type", `mutation { updateOwnerByNodeId(input: {nodeId: "` + item1 + `", ownerPatch: {name: "x"}}) { owner { id } } }`, "nodeId does not identify a row of type Owner", "invalid_argument"},
		{"delete of another type", `mutation { deleteOwnerByNodeId(input: {nodeId: "` + item1 + `"}) { owner { id } } }`, "nodeId does not identify a row of type Owner", "invalid_argument"},
		{"malformed", `{ ownerByNodeId(nodeId: "1") { name } }`, "malformed nodeId", "invalid_argument"},
		{"update of a missing row", `mutation { updateOwnerByNodeId(input: {nodeId: "` + id(`["Owner", 99]`) + `", ownerPatch: {name: "x"}}) { owner { id } } }`, "no row matched", "not_found"},
		{"delete of a missing row", `mutation { deleteOwnerByNodeId(input: {nodeId: "` + id(`["Owner", 99]`) + `"}) { owner { id } } }`, "no row matched", "not_found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := postRaw(t, url, tc.query, nil)
			if !strings.Contains(body, tc.message) || !strings.Contains(body, `"`+tc.code+`"`) {
				t.Errorf("%s, want %q with code %s", body, tc.message, tc.code)
			}
		})
	}
	checkResponse(t, url, `{ ownerById(id: 1) { name } itemById(id: 1) { kind } }`, `{"data":{"ownerById":{"name":"eve"},"itemById":{"kind":"odd"}}}`)
}

// TestOptInFieldsPerContract checks that a contract has the lists and nodeId
// fields of the tables it shows and no others.
func TestOptInFieldsPerContract(t *testing.T) {
	_, base := contractsServerWith(t, false, func(c *config.Config) {
		c.Schema.SimpleLists = true
		c.Schema.NodeIDFields = true
	}, `COMMENT ON COLUMN `+contractsSchema+`.customers.id IS '@behavior -contract:partner'`)
	invoices := []string{"allInvoicesList(", "invoicesByCustomerIdList(", "invoiceByNodeId(", "updateInvoiceByNodeId(", "deleteInvoiceByNodeId("}
	customers := []string{"allCustomersList(", "customerByNodeId(", "updateCustomerByNodeId(", "deleteCustomerByNodeId("}
	for _, tc := range []struct {
		path         string
		want, reject []string
	}{
		{"", append(append([]string{}, invoices...), customers...), nil},
		{"/public", customers, invoices},
		{"/partners", []string{"allCustomersList(", "invoiceByNodeId("}, customers[1:]},
	} {
		sdl := getSDL(t, base+tc.path)
		for _, f := range tc.want {
			if !strings.Contains(sdl, "  "+f) {
				t.Errorf("%s/schema.graphql lacks %s", tc.path, f)
			}
		}
		for _, f := range tc.reject {
			if strings.Contains(sdl, "  "+f) {
				t.Errorf("%s/schema.graphql has %s", tc.path, f)
			}
		}
	}
}
