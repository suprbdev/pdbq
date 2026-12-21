package e2e

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/suprbdev/pdbq/internal/config"
)

const setofSchemaSQL = `
DROP SCHEMA IF EXISTS setof_e2e CASCADE;
CREATE SCHEMA setof_e2e;
CREATE FUNCTION setof_e2e.many_users() RETURNS SETOF public.users STABLE LANGUAGE sql AS $$
    SELECT u.* FROM public.users u, generate_series(1, 2000)
$$;
CREATE FUNCTION setof_e2e.users_many_posts(u public.users) RETURNS SETOF public.posts STABLE LANGUAGE sql AS $$
    SELECT p.* FROM public.posts p, generate_series(1, 500)
$$;
CREATE FUNCTION setof_e2e.many_numbers() RETURNS SETOF integer STABLE LANGUAGE sql AS $$
    SELECT generate_series(1, 5000)
$$;
CREATE FUNCTION setof_e2e.bulk_users() RETURNS SETOF public.users VOLATILE LANGUAGE sql AS $$
    SELECT u.* FROM public.users u, generate_series(1, 2000)
$$;
CREATE FUNCTION setof_e2e.bulk_numbers() RETURNS SETOF integer VOLATILE LANGUAGE sql AS $$
    SELECT generate_series(1, 5000)
$$;
CREATE FUNCTION setof_e2e.bulk_pairs() RETURNS TABLE (a integer, b text) VOLATILE LANGUAGE sql AS $$
    SELECT g, 'x' FROM generate_series(1, 5000) g
$$;
GRANT USAGE ON SCHEMA setof_e2e TO anonymous, app_user;
GRANT EXECUTE ON ALL FUNCTIONS IN SCHEMA setof_e2e TO anonymous, app_user;
`

// TestSetReturningListsBounded: a list returned by a set-returning function
// (a root function, a computed column, SETOF a scalar) holds at most
// limits.max_page_size items, and the cost estimate charges it that many
// rows, so a nested connection below it is priced as through a connection.
func TestSetReturningListsBounded(t *testing.T) {
	execAll(t, testConn(t), setofSchemaSQL)
	t.Cleanup(func() { execAll(t, testConn(t), `DROP SCHEMA IF EXISTS setof_e2e CASCADE`) })
	serve := func(mutate func(*config.Config)) string {
		return testServer(t, func(c *config.Config) {
			c.Schema.Schemas = []string{"public", "setof_e2e"}
			if mutate != nil {
				mutate(c)
			}
		}).URL
	}
	count := func(t *testing.T, url, query, path string) int {
		t.Helper()
		var out struct {
			Data   map[string]json.RawMessage `json:"data"`
			Errors []json.RawMessage          `json:"errors"`
		}
		if err := json.Unmarshal([]byte(postRaw(t, url, query, nil)), &out); err != nil || len(out.Errors) > 0 {
			t.Fatalf("%s: %v %s", query, err, out.Errors)
		}
		raw := out.Data[path]
		if path == "userById" {
			var u struct {
				ManyPosts []json.RawMessage `json:"manyPosts"`
			}
			if err := json.Unmarshal(raw, &u); err != nil {
				t.Fatal(err)
			}
			return len(u.ManyPosts)
		}
		var items []json.RawMessage
		if err := json.Unmarshal(raw, &items); err != nil {
			t.Fatalf("%s: %v: %s", query, err, raw)
		}
		return len(items)
	}

	def := serve(nil)
	small := serve(func(c *config.Config) { c.Limits.MaxPageSize = 7 })
	for _, tc := range []struct{ name, query, path string }{
		{"root function", `{ manyUsers { id postsByAuthorId(first: 1) { nodes { id } } } }`, "manyUsers"},
		{"computed column", `{ userById(id: 1) { manyPosts { id } } }`, "userById"},
		{"scalar set", `{ manyNumbers }`, "manyNumbers"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if n := count(t, def, tc.query, tc.path); n != 100 {
				t.Errorf("default page size: %d items, want 100", n)
			}
			if n := count(t, small, tc.query, tc.path); n != 7 {
				t.Errorf("max_page_size 7: %d items, want 7", n)
			}
		})
	}

	t.Run("cost", func(t *testing.T) {
		url := serve(func(c *config.Config) { c.Limits.MaxCost = 10000 })
		for _, q := range []string{
			`{ manyUsers { id email postsByAuthorId { totalCount nodes { id title body } } } }`,
			`{ userById(id: 1) { manyPosts { id commentsByPostId { nodes { id body } } } } }`,
		} {
			if got := postRaw(t, url, q, nil); !strings.Contains(got, `"code":"cost_exceeded"`) {
				t.Errorf("%s: %s, want cost_exceeded", q, got)
			}
		}
	})
}

// TestSetReturningMutationResultBounded: the result list of a volatile SETOF
// function exposed as a custom mutation holds at most limits.max_page_size
// items, whether the payload reads tables (a second statement) or not, and
// the cost estimate charges it that many rows.
func TestSetReturningMutationResultBounded(t *testing.T) {
	execAll(t, testConn(t), setofSchemaSQL)
	t.Cleanup(func() { execAll(t, testConn(t), `DROP SCHEMA IF EXISTS setof_e2e CASCADE`) })
	serve := func(mutate func(*config.Config)) string {
		return testServer(t, func(c *config.Config) {
			c.Schema.Schemas = []string{"public", "setof_e2e"}
			if mutate != nil {
				mutate(c)
			}
		}).URL
	}
	count := func(t *testing.T, url, query, field, result string) int {
		t.Helper()
		var out struct {
			Data   map[string]map[string]json.RawMessage `json:"data"`
			Errors []json.RawMessage                     `json:"errors"`
		}
		if err := json.Unmarshal([]byte(postRaw(t, url, query, nil)), &out); err != nil || len(out.Errors) > 0 {
			t.Fatalf("%s: %v %s", query, err, out.Errors)
		}
		var items []json.RawMessage
		if err := json.Unmarshal(out.Data[field][result], &items); err != nil {
			t.Fatalf("%s: %v: %s", query, err, out.Data[field][result])
		}
		return len(items)
	}

	def := serve(nil)
	small := serve(func(c *config.Config) { c.Limits.MaxPageSize = 7 })
	for _, tc := range []struct{ name, query, field, result string }{
		{"rows", `mutation { bulkUsers(input: {}) { users { id } } }`, "bulkUsers", "users"},
		{"rows with relations", `mutation { bulkUsers(input: {}) { users { id postsByAuthorId(first: 1) { nodes { id } } } } }`, "bulkUsers", "users"},
		{"scalars", `mutation { bulkNumbers(input: {}) { integers } }`, "bulkNumbers", "integers"},
		{"composites", `mutation { bulkPairs(input: {}) { results { a b } } }`, "bulkPairs", "results"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if n := count(t, def, tc.query, tc.field, tc.result); n != 100 {
				t.Errorf("default page size: %d items, want 100", n)
			}
			if n := count(t, small, tc.query, tc.field, tc.result); n != 7 {
				t.Errorf("max_page_size 7: %d items, want 7", n)
			}
		})
	}

	t.Run("cost", func(t *testing.T) {
		url := serve(func(c *config.Config) { c.Limits.MaxCost = 10000 })
		q := `mutation { bulkUsers(input: {}) { users { id email postsByAuthorId { totalCount nodes { id title body } } } } }`
		if got := postRaw(t, url, q, nil); !strings.Contains(got, `"code":"cost_exceeded"`) {
			t.Errorf("%s: %s, want cost_exceeded", q, got)
		}
	})
}

const functionPagingSQL = `
DROP SCHEMA IF EXISTS fnpage_e2e CASCADE;
CREATE SCHEMA fnpage_e2e;
CREATE TABLE fnpage_e2e.spots (id integer PRIMARY KEY, name text NOT NULL, kind text NOT NULL);
CREATE INDEX ON fnpage_e2e.spots (kind);
INSERT INTO fnpage_e2e.spots SELECT g, 'spot ' || g, CASE WHEN g % 2 = 0 THEN 'even' ELSE 'odd' END FROM generate_series(1, 20) g;
CREATE TYPE fnpage_e2e.pair AS (a integer, b text);
CREATE FUNCTION fnpage_e2e.search_spots(q text DEFAULT '') RETURNS SETOF fnpage_e2e.spots STABLE LANGUAGE sql AS $$
    SELECT * FROM fnpage_e2e.spots WHERE name LIKE '%' || q || '%' ORDER BY id DESC
$$;
CREATE FUNCTION fnpage_e2e.spots_after(s fnpage_e2e.spots) RETURNS SETOF fnpage_e2e.spots STABLE LANGUAGE plpgsql AS $$
    BEGIN RETURN QUERY SELECT * FROM fnpage_e2e.spots x WHERE x.id > s.id ORDER BY x.id; END
$$;
CREATE FUNCTION fnpage_e2e.numbers(n integer) RETURNS SETOF integer STABLE LANGUAGE sql AS $$ SELECT generate_series(1, n) $$;
CREATE FUNCTION fnpage_e2e.pairs(n integer) RETURNS SETOF fnpage_e2e.pair STABLE LANGUAGE sql AS $$
    SELECT g, 'b' || g FROM generate_series(1, n) g
$$;
CREATE FUNCTION fnpage_e2e.single_out(n integer) RETURNS TABLE (value integer) STABLE LANGUAGE sql AS $$ SELECT generate_series(1, n) $$;
CREATE FUNCTION fnpage_e2e.bulk_spots() RETURNS SETOF fnpage_e2e.spots VOLATILE LANGUAGE sql AS $$
    SELECT * FROM fnpage_e2e.spots ORDER BY id
$$;
CREATE FUNCTION fnpage_e2e.bulk_numbers(n integer) RETURNS SETOF integer VOLATILE LANGUAGE sql AS $$ SELECT generate_series(1, n) $$;
GRANT USAGE ON SCHEMA fnpage_e2e TO anonymous, app_user;
GRANT SELECT ON fnpage_e2e.spots TO anonymous, app_user;
GRANT EXECUTE ON ALL FUNCTIONS IN SCHEMA fnpage_e2e TO anonymous, app_user;
`

// TestFunctionPaging runs set-returning functions as lists and as
// connections with limits.max_page_size 3: first, offset, cursors, filter
// and totalCount in the function's own order, and the truncated extension
// naming each list the page size cut (and no other).
func TestFunctionPaging(t *testing.T) {
	execAll(t, testConn(t), functionPagingSQL)
	t.Cleanup(func() { execAll(t, testConn(t), `DROP SCHEMA IF EXISTS fnpage_e2e CASCADE`) })
	serve := func(connections bool) string {
		return testServer(t, func(c *config.Config) {
			c.Schema.Schemas = []string{"fnpage_e2e"}
			c.Schema.FunctionConnections = connections
			c.Limits.MaxPageSize = 3
		}).URL
	}
	check := func(t *testing.T, url, query, want string) {
		t.Helper()
		var got, exp any
		body := postRaw(t, url, query, nil)
		if err := json.Unmarshal([]byte(body), &got); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(want), &exp); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, exp) {
			t.Errorf("%s:\n got %s\nwant %s", query, body, want)
		}
	}

	lists := serve(false)
	for _, tc := range []struct{ name, query, want string }{
		{"cut", `{ searchSpots { id } }`,
			`{"data":{"searchSpots":[{"id":20},{"id":19},{"id":18}]},"extensions":{"truncated":[{"path":["searchSpots"],"limit":3}]}}`},
		{"exactly a page", `{ numbers(n: 3) }`, `{"data":{"numbers":[1,2,3]}}`},
		{"scalars cut", `{ n: numbers(n: 4) }`, `{"data":{"n":[1,2,3]},"extensions":{"truncated":[{"path":["n"],"limit":3}]}}`},
		{"first", `{ numbers(n: 9, first: 2, offset: 4) }`, `{"data":{"numbers":[5,6]}}`},
		{"offset cut", `{ numbers(n: 9, offset: 5) }`, `{"data":{"numbers":[6,7,8]},"extensions":{"truncated":[{"path":["numbers"],"limit":3}]}}`},
		{"offset to the end", `{ numbers(n: 9, offset: 6) }`, `{"data":{"numbers":[7,8,9]}}`},
		{"composites", `{ pairs(n: 9) { a b } }`,
			`{"data":{"pairs":[{"a":1,"b":"b1"},{"a":2,"b":"b2"},{"a":3,"b":"b3"}]},"extensions":{"truncated":[{"path":["pairs"],"limit":3}]}}`},
		{"single output column", `{ singleOut(n: 2) }`, `{"data":{"singleOut":[1,2]}}`},
		{"computed", `{ searchSpots(first: 2, offset: 2) { id after { id } } }`,
			`{"data":{"searchSpots":[{"id":18,"after":[{"id":19},{"id":20}]},{"id":17,"after":[{"id":18},{"id":19},{"id":20}]}]}}`},
		{"computed cut", `{ allSpots(first: 2, offset: 15) { nodes { id after { id } } } }`,
			`{"data":{"allSpots":{"nodes":[{"id":16,"after":[{"id":17},{"id":18},{"id":19}]},{"id":17,"after":[{"id":18},{"id":19},{"id":20}]}]}},"extensions":{"truncated":[{"path":["allSpots","nodes",0,"after"],"limit":3}]}}`},
		{"mutation", `mutation { bulkSpots(input: {}) { spots { id } } }`,
			`{"data":{"bulkSpots":{"spots":[{"id":1},{"id":2},{"id":3}]}},"extensions":{"truncated":[{"path":["bulkSpots","spots"],"limit":3}]}}`},
		{"mutation reading tables", `mutation { bulkSpots(input: {}) { spots { id } query { spotById(id: 9) { id } } } }`,
			`{"data":{"bulkSpots":{"spots":[{"id":1},{"id":2},{"id":3}],"query":{"spotById":{"id":9}}}},"extensions":{"truncated":[{"path":["bulkSpots","spots"],"limit":3}]}}`},
		{"scalar mutation reading tables", `mutation { bulkNumbers(input: {n: 5}) { integers query { spotById(id: 9) { id } } } }`,
			`{"data":{"bulkNumbers":{"integers":[1,2,3],"query":{"spotById":{"id":9}}}},"extensions":{"truncated":[{"path":["bulkNumbers","integers"],"limit":3}]}}`},
	} {
		t.Run("list/"+tc.name, func(t *testing.T) { check(t, lists, tc.query, tc.want) })
	}

	conns := serve(true)
	for _, tc := range []struct{ name, query, want string }{
		{"first page", `{ searchSpots(first: 2) { totalCount edges { cursor node { id } } pageInfo { hasNextPage hasPreviousPage endCursor } } }`,
			`{"data":{"searchSpots":{"totalCount":20,"edges":[{"cursor":"bzox","node":{"id":20}},{"cursor":"bzoy","node":{"id":19}}],"pageInfo":{"hasNextPage":true,"hasPreviousPage":false,"endCursor":"bzoy"}}}}`},
		{"after", `{ searchSpots(first: 2, after: "bzoy") { edges { cursor node { id } } pageInfo { hasNextPage hasPreviousPage } } }`,
			`{"data":{"searchSpots":{"edges":[{"cursor":"bzoz","node":{"id":18}},{"cursor":"bzo0","node":{"id":17}}],"pageInfo":{"hasNextPage":true,"hasPreviousPage":true}}}}`},
		{"last page", `{ searchSpots(q: "spot 1", first: 3, offset: 8) { totalCount nodes { id } pageInfo { hasNextPage hasPreviousPage } } }`,
			`{"data":{"searchSpots":{"totalCount":11,"nodes":[{"id":11},{"id":10},{"id":1}],"pageInfo":{"hasNextPage":false,"hasPreviousPage":true}}}}`},
		{"filter", `{ searchSpots(q: "spot 1", first: 2, filter: {kind: {equalTo: "odd"}}) { totalCount nodes { id } pageInfo { hasNextPage } } }`,
			`{"data":{"searchSpots":{"totalCount":6,"nodes":[{"id":19},{"id":17}],"pageInfo":{"hasNextPage":true}}}}`},
		{"count only", `{ searchSpots(q: "nothing") { totalCount } }`, `{"data":{"searchSpots":{"totalCount":0}}}`},
		{"no first is not truncated", `{ searchSpots { nodes { id } pageInfo { hasNextPage } } }`,
			`{"data":{"searchSpots":{"nodes":[{"id":20},{"id":19},{"id":18}],"pageInfo":{"hasNextPage":true}}}}`},
		{"computed", `{ spotById(id: 15) { after(first: 2, filter: {kind: {equalTo: "even"}}) { totalCount nodes { id } } } }`,
			`{"data":{"spotById":{"after":{"totalCount":3,"nodes":[{"id":16},{"id":18}]}}}}`},
		{"scalars stay lists", `{ numbers(n: 4, first: 1) }`, `{"data":{"numbers":[1]}}`},
	} {
		t.Run("connection/"+tc.name, func(t *testing.T) { check(t, conns, tc.query, tc.want) })
	}
}

// TestTruncatedInPayloads checks the truncated extension where a result is
// split over payloads or wrapped: each cut list is reported once, by the
// deferred or streamed payload delivering it, under its path in the whole
// response, and a listen event names the path under its own field.
func TestTruncatedInPayloads(t *testing.T) {
	execAll(t, testConn(t), functionPagingSQL)
	t.Cleanup(func() { execAll(t, testConn(t), `DROP SCHEMA IF EXISTS fnpage_e2e CASCADE`) })
	f := incServer(t, func(c *config.Config) {
		c.Schema.Schemas = []string{"fnpage_e2e"}
		c.Limits.MaxPageSize = 3
		c.Roles.Anonymous = "anonymous"
	})
	payloads := readParts(t, incPost(t, f.http, `{
		numbers(n: 4)
		allSpots(first: 3, offset: 14, orderBy: ID_ASC) { nodes @stream(initialCount: 1) { id after { id } } }
		... @defer { searchSpots(first: 1) { id } more: numbers(n: 5) }
	}`, "multipart/mixed", ""), "incrementalSpec=v0.2")
	var got []string
	for i, p := range payloads {
		var m struct {
			Extensions struct {
				Truncated []struct{ Path []any }
			}
		}
		if err := json.Unmarshal(p, &m); err != nil {
			t.Fatal(err)
		}
		for _, tr := range m.Extensions.Truncated {
			b, _ := json.Marshal(tr.Path)
			got = append(got, string(b))
			if (i == 0) != (string(b) == `["numbers"]` || string(b) == `["allSpots","nodes",0,"after"]`) {
				t.Errorf("payload %d reports %s", i, b)
			}
		}
		if strings.Contains(string(p), "pdbqCut") {
			t.Errorf("payload %d holds a cut mark: %s", i, p)
		}
	}
	slices.Sort(got)
	want := []string{`["allSpots","nodes",0,"after"]`, `["allSpots","nodes",1,"after"]`, `["more"]`, `["numbers"]`}
	if !slices.Equal(got, want) {
		t.Errorf("truncated paths %v, want %v", got, want)
	}

	subs := subsServer(t, func(c *config.Config) {
		c.Schema.Schemas = []string{"fnpage_e2e"}
		c.Limits.MaxPageSize = 3
		c.Roles.Anonymous = "anonymous"
	})
	c := subsDial(t, subs.url)
	c.send(map[string]any{"type": "connection_init"})
	c.expect("connection_ack")
	c.send(map[string]any{"id": "l", "type": "subscribe", "payload": map[string]any{
		"query": `subscription { listen(topic: "cut", initialEvent: true) { query { n: numbers(n: 4) } } }`,
	}})
	if got, want := string(c.expect("next").Payload), `{"data":{"listen":{"query":{"n":[1, 2, 3]}}},"extensions":{"truncated":[{"path":["listen","query","n"],"limit":3}]}}`; got != want {
		t.Errorf("listen event:\n got %s\nwant %s", got, want)
	}
}
