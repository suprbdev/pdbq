package e2e

import (
	"context"
	"encoding/base64"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/suprbdev/pdbq/internal/config"
)

const typesExtSchema = "types e2e ext"

// typeCase is a column type with two values, low sorting before high, and
// the GraphQL literal of low. list is the literal of low as an array element
// when it differs (types whose arrays take text).
type typeCase struct{ name, typ, low, high, literal, list string }

var typeCases = []typeCase{
	{"bool", "bool", "false", "true", `false`, ""},
	{"int2", "int2", "1", "2", `1`, ""},
	{"int4", "int4", "1", "2", `1`, ""},
	{"int8", "int8", "1", "2", `"1"`, ""},
	{"float4", "float4", "1.5", "2.5", `1.5`, ""},
	{"float8", "float8", "1.5", "2.5", `1.5`, ""},
	{"num", "numeric", "1.5", "2.5", `"1.5"`, ""},
	{"cash", "money", "1.5", "2.5", `"1.5"`, ""},
	{"txt", "text", "a", "b", `"a"`, ""},
	{"vc", "varchar(9)", "a", "b", `"a"`, ""},
	{"bpc", "char(3)", "a", "b", `"a"`, ""},
	{"nam", "name", "a", "b", `"a"`, ""},
	{"uid", "uuid", "00000000-0000-0000-0000-000000000001", "00000000-0000-0000-0000-000000000002", `"00000000-0000-0000-0000-000000000001"`, ""},
	{"bin", "bytea", `\x61ff`, `\x62ff`, `"Yf8="`, ""},
	{"dat", "date", "2026-01-01", "2026-01-02", `"2026-01-01"`, ""},
	{"tim", "time", "10:00", "11:00", `"10:00:00"`, ""},
	{"ttz", "timetz", "10:00Z", "11:00Z", `"10:00:00+00"`, ""},
	{"ts", "timestamp", "2026-01-01", "2026-01-02", `"2026-01-01T00:00:00"`, ""},
	{"tstz", "timestamptz", "2026-01-01Z", "2026-01-02Z", `"2026-01-01T00:00:00Z"`, ""},
	{"gap", "interval", "1 day", "2 days", `{days: 1}`, ""},
	{"ip", "inet", "10.0.0.1", "10.0.0.2", `"10.0.0.1"`, ""},
	{"net", "cidr", "10.0.0.0/8", "11.0.0.0/8", `"10.0.0.0/8"`, ""},
	{"mac", "macaddr", "08:00:2b:01:02:03", "08:00:2b:01:02:04", `"08:00:2b:01:02:03"`, ""},
	{"mac8", "macaddr8", "08:00:2b:01:02:03:04:05", "08:00:2b:01:02:03:04:06", `"08:00:2b:01:02:03:04:05"`, ""},
	{"bits", "bit(3)", "001", "010", `"001"`, ""},
	{"vbits", "varbit", "001", "010", `"001"`, ""},
	{"raw", "json", `{"k":1}`, `{"k":2}`, `{k: 1}`, ""},
	{"doc", "jsonb", `{"k":1}`, `{"k":2}`, `{k: 1}`, ""},
	{"mark", "xml", "<a/>", "<b/>", `"<a/>"`, ""},
	{"pos", "point", "(1,2)", "(3,4)", `" ( 1.0, 2 ) "`, ""},
	{"area", "polygon", "((0,0),(1,1),(1,0))", "((0,0),(2,2),(2,0))", `"(0,0),(1,1),(1,0)"`, ""},
	{"rect", "box", "(1,1),(0,0)", "(3,3),(0,0)", `"(0,0),(1,1)"`, ""},
	{"ring", "circle", "<(0,0),1>", "<(0,0),2>", `"((0, 0), 1)"`, ""},
	{"seg", "lseg", "[(0,0),(1,1)]", "[(0,0),(2,2)]", `"((0,0),(1,1))"`, ""},
	{"route", "path", "((0,0),(1,1))", "((0,0),(2,2),(3,3))", `"((0, 0), (1, 1))"`, ""},
	{"lin", "line", "{1,2,3}", "{1,2,4}", `"{1, 2, 3}"`, ""},
	{"trx", "xid", "10", "20", `"10"`, ""},
	{"jpath", "jsonpath", `$."a"`, `$."b"`, `"$.a"`, ""},
	{"curs", "refcursor", "a", "b", `"a"`, ""},
	{"snap", "pg_snapshot", "10:20:", "20:30:", `"10:20:"`, ""},
	{"span", "int4range", "[1,3)", "[2,5)", `{start: {value: 1, inclusive: true}, end: {value: 3, inclusive: false}}`, `"[1,3)"`},
	{"mood", "types_e2e.mood", "happy", "very sad", `HAPPY`, ""},
	{"dom_text", "types_e2e.dom_text", "a", "b", `"a"`, ""},
	{"dom_int", "types_e2e.dom_int", "1", "2", `1`, ""},
	{"dom_cash", "types_e2e.dom_cash", "1.5", "2.5", `"1.5"`, ""},
	{"dom_bin", "types_e2e.dom_bin", `\x61ff`, `\x62ff`, `"Yf8="`, ""},
	{"dom_mood", "types_e2e.dom_mood", "happy", "very sad", `HAPPY`, ""},
	{"dom_raw", "types_e2e.dom_raw", `{"k":1}`, `{"k":2}`, `{k: 1}`, ""},
	{"dom_pos", "types_e2e.dom_pos", "(1,2)", "(3,4)", `"(1, 2)"`, ""},
	{"dom_doc", "types_e2e.dom_doc", `{"k":1}`, `{"k":2}`, `{k: 1}`, ""},
	{"ci", `"` + typesExtSchema + `".citext`, "a", "B", `"A"`, ""},
	{"attrs", `"` + typesExtSchema + `".hstore`, "k=>1", "k=>2", `{k: "1"}`, `"\"k\"=>\"1\""`},
	{"path", `"` + typesExtSchema + `".ltree`, "a.b", "a.c", `"a.b"`, ""},
}

// setupTypes creates types_e2e: items and its child kids with one column and
// one array column per typeCase. The extensions live in a schema off the
// search_path. Item 1 holds the high values, item 2 the low ones and item 3
// NULLs; kids 1 (low), 2 (high) and 4 (NULL) belong to item 1, kid 3 (high)
// to item 2 and kid 5 (NULL) to item 3.
func setupTypes(t *testing.T) (url string, cases []typeCase) {
	t.Helper()
	conn := testConn(t)
	ctx := context.Background()
	extensions := []string{"citext", "hstore", "ltree"}
	for _, ext := range extensions {
		var exists bool
		if err := conn.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_extension WHERE extname = $1)`, ext).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		if exists {
			t.Skipf("extension %s is already installed", ext)
		}
	}
	t.Cleanup(func() {
		_, _ = conn.Exec(ctx, `DROP SCHEMA IF EXISTS types_e2e CASCADE`)
		_, _ = conn.Exec(ctx, `DROP SCHEMA IF EXISTS "`+typesExtSchema+`" CASCADE`)
	})
	execAll(t, conn, `CREATE SCHEMA "`+typesExtSchema+`"`)
	for _, ext := range extensions {
		execAll(t, conn, `CREATE EXTENSION `+ext+` SCHEMA "`+typesExtSchema+`"`)
	}

	quote := func(v string) string { return "'" + strings.ReplaceAll(v, "'", "''") + "'" }
	var defs, names, low, high []string
	add := func(c typeCase, lowSQL, highSQL string) {
		cases = append(cases, c)
		defs = append(defs, c.name+" "+c.typ)
		names = append(names, c.name)
		low = append(low, lowSQL)
		high = append(high, highSQL)
	}
	for _, c := range typeCases {
		add(c, quote(c.low)+"::"+c.typ, quote(c.high)+"::"+c.typ)
		arr := c
		arr.name, arr.typ, arr.literal = c.name+"_arr", c.typ+"[]", "["+c.literal+"]"
		if c.list != "" {
			arr.literal = "[" + c.list + "]"
		}
		add(arr, "ARRAY["+quote(c.low)+"::"+c.typ+"]", "ARRAY["+quote(c.high)+"::"+c.typ+"]")
	}
	columns, lows, highs := strings.Join(names, ", "), strings.Join(low, ", "), strings.Join(high, ", ")
	execAll(t, conn,
		`DROP SCHEMA IF EXISTS types_e2e CASCADE`,
		`CREATE SCHEMA types_e2e`,
		`CREATE TYPE types_e2e.mood AS ENUM ('happy', 'very sad')`,
		`CREATE DOMAIN types_e2e.dom_text AS text`,
		`CREATE DOMAIN types_e2e.dom_int AS int`,
		`CREATE DOMAIN types_e2e.dom_cash AS money`,
		`CREATE DOMAIN types_e2e.dom_bin AS bytea`,
		`CREATE DOMAIN types_e2e.dom_mood AS types_e2e.mood`,
		`CREATE DOMAIN types_e2e.dom_raw AS json`,
		`CREATE DOMAIN types_e2e.dom_pos AS point`,
		`CREATE DOMAIN types_e2e.dom_doc AS jsonb`,
		`CREATE TABLE types_e2e.items (id int PRIMARY KEY, `+strings.Join(defs, ", ")+`)`,
		`CREATE TABLE types_e2e.kids (id int PRIMARY KEY, item_id int REFERENCES types_e2e.items, `+strings.Join(defs, ", ")+`)`,
		`INSERT INTO types_e2e.items (id, `+columns+`) VALUES (1, `+highs+`), (2, `+lows+`)`,
		`INSERT INTO types_e2e.items (id) VALUES (3)`,
		`INSERT INTO types_e2e.kids (id, item_id, `+columns+`) VALUES (1, 1, `+lows+`), (2, 1, `+highs+`), (3, 2, `+highs+`)`,
		`INSERT INTO types_e2e.kids (id, item_id) VALUES (4, 1), (5, 3)`,
	)
	hs := testServer(t, func(c *config.Config) {
		c.Schema.Schemas = []string{"types_e2e"}
		c.Filters.IndexedOnly = false
	})
	return hs.URL, cases
}

// TestEveryType runs the generic operators, condition, orderings with their
// cursors, distinctOn and the mutations over a column of every supported
// type and an array of it.
func TestEveryType(t *testing.T) {
	url, cases := setupTypes(t)

	operators := map[string][]string{}
	res := post(t, url, `{ __type(name: "ItemFilter") { inputFields { name type { inputFields { name } } } } }`, nil)
	requireNoErrors(t, res)
	var filter struct {
		InputFields []struct {
			Name string
			Type struct{ InputFields []struct{ Name string } }
		}
	}
	mustUnmarshal(t, res.Data["__type"], &filter)
	for _, f := range filter.InputFields {
		for _, op := range f.Type.InputFields {
			operators[f.Name] = append(operators[f.Name], op.Name)
		}
	}

	const item1, item2, kid3 = "WyJJdGVtIiwxXQ==", "WyJJdGVtIiwyXQ==", "WyJLaWQiLDNd"
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			parts := strings.Split(c.name, "_")
			field := parts[0]
			for _, p := range parts[1:] {
				field += strings.ToUpper(p[:1]) + p[1:]
			}
			value := strings.ToUpper(c.name)
			ids := func(root, args string, want ...int) {
				t.Helper()
				res := post(t, url, `{ `+root+`(`+args+`) { nodes { id } } }`, nil)
				if len(res.Errors) > 0 {
					t.Errorf("%s: %v", args, res.Errors)
				} else if got := docIDs(t, res.Data[root]); !slices.Equal(got, want) {
					t.Errorf("%s: got %v, want %v", args, got, want)
				}
			}

			for _, op := range []struct {
				name, operand string
				want          []int
			}{
				{"equalTo", c.literal, []int{2}},
				{"notEqualTo", c.literal, []int{1}},
				{"distinctFrom", c.literal, []int{1, 3}},
				{"notDistinctFrom", c.literal, []int{2}},
				{"in", "[" + c.literal + "]", []int{2}},
				{"notIn", "[" + c.literal + "]", []int{1}},
				{"lessThan", c.literal, []int{}},
				{"lessThanOrEqualTo", c.literal, []int{2}},
				{"greaterThan", c.literal, []int{1}},
				{"greaterThanOrEqualTo", c.literal, []int{1, 2}},
				{"overlaps", c.literal, []int{2}},
			} {
				if slices.Contains(operators[field], op.name) && (op.name != "overlaps" || strings.HasSuffix(c.name, "_arr")) {
					ids("allItems", `filter: {`+field+`: {`+op.name+`: `+op.operand+`}}`, op.want...)
				}
			}
			if slices.Contains(operators[field], "likeInsensitive") {
				ids("allItems", `filter: {`+field+`: {like: "%", startsWith: "", endsWith: "", includes: ""}}`, 1, 2)
				if !strings.HasSuffix(c.typ, "bytea") && !strings.HasSuffix(c.typ, "dom_bin") {
					ids("allItems", `filter: {`+field+`: {likeInsensitive: "%", startsWithInsensitive: "", endsWithInsensitive: "", includesInsensitive: ""}}`, 1, 2)
					ids("allItems", `filter: {`+field+`: {equalToInsensitive: "no such value"}}`)
				}
			}
			ids("allItems", `condition: {`+field+`: `+c.literal+`}`, 2)
			ids("allItems", `orderBy: [`+value+`_ASC]`, 2, 1, 3)
			ids("allItems", `orderBy: [`+value+`_DESC]`, 1, 2, 3)
			ids("allItems", `orderBy: [`+value+`_ASC], after: "`+item2+`"`, 1, 3)
			ids("allItems", `orderBy: [`+value+`_DESC], after: "`+item2+`"`, 3)
			ids("allItems", `distinctOn: [`+value+`]`, 2, 1, 3)
			ids("allItems", `orderBy: [KIDS_BY_ITEM_ID__`+value+`_ASC]`, 1, 2, 3)
			ids("allItems", `orderBy: [KIDS_BY_ITEM_ID__`+value+`_DESC]`, 1, 2, 3)
			ids("allItems", `orderBy: [KIDS_BY_ITEM_ID__`+value+`_ASC], after: "`+item1+`"`, 2, 3)
			ids("allKids", `orderBy: [ITEM_BY_ITEM_ID__`+value+`_ASC]`, 3, 1, 2, 4, 5)
			ids("allKids", `orderBy: [ITEM_BY_ITEM_ID__`+value+`_ASC], after: "`+kid3+`"`, 1, 2, 4, 5)

			for _, m := range []string{
				`createItem(input: {item: {id: 100, ` + field + `: ` + c.literal + `}}) { item { id } }`,
				`updateItemById(input: {id: 100, itemPatch: {` + field + `: ` + c.literal + `}}) { item { id } }`,
				`createKid(input: {kid: {id: 100, itemByItemId: {create: {id: 101, ` + field + `: ` + c.literal + `}}}}) { kid { id } }`,
			} {
				res := post(t, url, `mutation { `+m+` }`, nil)
				if len(res.Errors) > 0 {
					t.Errorf("%s: %v", m, res.Errors)
				}
			}
			ids("allItems", `condition: {`+field+`: `+c.literal+`}`, 2, 100, 101)
			res := post(t, url, `mutation {
				kids: deleteManyKids(input: {filter: {id: {equalTo: 100}}}) { clientMutationId }
				items: deleteManyItems(input: {filter: {id: {greaterThan: 99}}}) { clientMutationId }
			}`, nil)
			requireNoErrors(t, res)
		})
	}

	for _, filter := range []string{
		`{cash: {in: [1.5]}}`, `{cashArr: {equalTo: [1.5]}}`, `{domCashArr: {contains: [1.5]}}`,
		`{mark: {like: "<a%", startsWith: "<", endsWith: "/>", includes: "a", includesInsensitive: "A", equalToInsensitive: "<A/>"}}`,
		`{pos: {startsWith: "(1,", in: ["(9,9)", "(1, 2)"]}}`,
		`{mac: {startsWith: "08:00", endsWithInsensitive: ":03", equalToInsensitive: "08:00:2B:01:02:03"}}`,
		`{bits: {like: "0%1", includes: "00"}}`,
		`{rect: {startsWith: "(1,1)"}}`,
	} {
		res := post(t, url, `{ allItems(filter: `+filter+`) { nodes { id } } }`, nil)
		requireNoErrors(t, res)
		if got := docIDs(t, res.Data["allItems"]); !slices.Equal(got, []int{2}) {
			t.Errorf("%s = %v", filter, got)
		}
	}
}

// TestGeometricComparison checks that equality on box, circle and path
// compares the values, where PostgreSQL's = compares their size, and that the
// ordering operators keep comparing sizes.
func TestGeometricComparison(t *testing.T) {
	conn := testConn(t)
	execAll(t, conn,
		`DROP SCHEMA IF EXISTS geom_e2e CASCADE`,
		`CREATE SCHEMA geom_e2e`,
		`CREATE TABLE geom_e2e.shapes (id int PRIMARY KEY, b box, c circle, p path, bs box[])`,
		`INSERT INTO geom_e2e.shapes VALUES
			(1, '(1,4),(0,0)', '<(0,0),2>', '((0,0),(1,1))', ARRAY['(1,4),(0,0)'::box]),
			(2, '(7,7),(5,5)', '<(9,9),2>', '((5,5),(6,6))', ARRAY['(7,7),(5,5)'::box]),
			(3, '(10,10),(0,0)', '<(0,0),5>', '((0,0),(1,1),(2,2))', ARRAY['(10,10),(0,0)'::box])`,
	)
	t.Cleanup(func() { _, _ = conn.Exec(context.Background(), `DROP SCHEMA IF EXISTS geom_e2e CASCADE`) })
	url := testServer(t, func(c *config.Config) {
		c.Schema.Schemas = []string{"geom_e2e"}
		c.Filters.IndexedOnly = false
	}).URL
	for _, tc := range []struct {
		args string
		want []int
	}{
		{`filter: {b: {equalTo: "(0,0),(1,4)"}}`, []int{1}},
		{`filter: {b: {notEqualTo: "(0,0),(1,4)"}}`, []int{2, 3}},
		{`filter: {b: {in: ["(5,5),(7,7)", "(0,0),(9,9)"]}}`, []int{2}},
		{`filter: {b: {notIn: ["(5,5),(7,7)"]}}`, []int{1, 3}},
		{`filter: {b: {distinctFrom: "(0,0),(1,4)"}}`, []int{2, 3}},
		{`filter: {bs: {contains: ["(0,0),(1,4)"]}}`, []int{1}},
		{`filter: {c: {equalTo: "<(9,9),2>"}}`, []int{2}},
		{`filter: {p: {equalTo: "((5,5),(6,6))"}}`, []int{2}},
		{`condition: {b: "(0,0),(1,4)", c: "<(0,0),2>", p: "((0,0),(1,1))"}`, []int{1}},
		{`filter: {b: {lessThan: "(0,0),(5,5)"}}`, []int{1, 2}},
		{`filter: {b: {greaterThanOrEqualTo: "(0,0),(2,2)"}}`, []int{1, 2, 3}},
		{`filter: {c: {greaterThan: "<(50,50),3>"}}`, []int{3}},
		{`distinctOn: [B]`, []int{1, 2, 3}},
	} {
		res := post(t, url, `{ allShapes(`+tc.args+`) { nodes { id } } }`, nil)
		if len(res.Errors) > 0 {
			t.Errorf("%s: %v", tc.args, res.Errors)
		} else if got := slices.Sorted(slices.Values(docIDs(t, res.Data["allShapes"]))); !slices.Equal(got, tc.want) {
			t.Errorf("%s = %v, want %v", tc.args, got, tc.want)
		}
	}
}

// TestByteaInput writes bytea values and checks that what a client reads can
// be written back unchanged, and that text which is neither base64 nor hex is
// refused instead of stored as it is.
func TestByteaInput(t *testing.T) {
	conn := testConn(t)
	ctx := context.Background()
	execAll(t, conn,
		`DROP SCHEMA IF EXISTS bytea_e2e CASCADE`,
		`CREATE SCHEMA bytea_e2e`,
		`CREATE TYPE bytea_e2e.blob AS (data bytea)`,
		`CREATE TABLE bytea_e2e.files (id int PRIMARY KEY, data bytea, chunks bytea[], blob bytea_e2e.blob)`,
		`CREATE TABLE bytea_e2e.hashes (hash bytea PRIMARY KEY)`,
		`INSERT INTO bytea_e2e.hashes VALUES ('\x61ff'), ('\x62ff')`,
		`CREATE FUNCTION bytea_e2e.size_of(data bytea) RETURNS int STABLE LANGUAGE sql AS $$ SELECT length(data) $$`,
	)
	t.Cleanup(func() { _, _ = conn.Exec(ctx, `DROP SCHEMA IF EXISTS bytea_e2e CASCADE`) })
	url := testServer(t, func(c *config.Config) { c.Schema.Schemas = []string{"bytea_e2e"} }).URL

	long := make([]byte, 200)
	for i := range long {
		long[i] = byte(i)
	}
	stored := func(column string) (hex string) {
		t.Helper()
		if err := conn.QueryRow(ctx, `SELECT `+column+`::text FROM bytea_e2e.files WHERE id = 1`).Scan(&hex); err != nil {
			t.Fatal(err)
		}
		return hex
	}
	for _, tc := range []struct{ input, want string }{
		{base64.StdEncoding.EncodeToString(long), fmt.Sprintf(`\x%x`, long)},
		{`\x61FF`, `\x61ff`},
		{``, `\x`},
	} {
		res := post(t, url, `mutation ($d: String) { upsertFileById(input: {file: {id: 1, data: $d}}) { file { data } } }`, map[string]any{"d": tc.input})
		requireNoErrors(t, res)
		if got := stored("data"); got != tc.want {
			t.Errorf("%q stored as %s, want %s", tc.input, got, tc.want)
		}
		var out struct{ File struct{ Data string } }
		mustUnmarshal(t, res.Data["upsertFileById"], &out)
		res = post(t, url, `mutation ($d: String) { updateFileById(input: {id: 1, filePatch: {data: $d}}) { file { id } } }`, map[string]any{"d": out.File.Data})
		requireNoErrors(t, res)
		if got := stored("data"); got != tc.want {
			t.Errorf("%q changed to %s when written back", tc.input, got)
		}
	}

	res := post(t, url, `mutation { updateFileById(input: {id: 1, filePatch: {chunks: ["Yf8=", "\\x62"], blob: {data: "Yf8="}}}) { file { chunks blob { data } } } }`, nil)
	requireNoErrors(t, res)
	if chunks, blob := stored("chunks"), stored("(blob).data"); chunks != `{"\\x61ff","\\x62"}` || blob != `\x61ff` {
		t.Errorf("chunks %s, blob %s", chunks, blob)
	}

	res = post(t, url, `{ sizeOf(data: "Yf8=") allHashes(first: 1) { nodes { nodeId } } }`, nil)
	requireNoErrors(t, res)
	if got := string(res.Data["sizeOf"]); got != "2" {
		t.Errorf("sizeOf = %s", got)
	}
	var hashes struct{ Nodes []struct{ NodeID string } }
	mustUnmarshal(t, res.Data["allHashes"], &hashes)
	res = post(t, url, `query ($n: ID!) { node(nodeId: $n) { ... on Hash { hash } } hashByHash(hash: "Yf8=") { hash } }`, map[string]any{"n": hashes.Nodes[0].NodeID})
	requireNoErrors(t, res)
	for _, root := range []string{"node", "hashByHash"} {
		if got := normalize(t, res.Data[root]); got != `{"hash":"Yf8="}` {
			t.Errorf("%s = %s", root, got)
		}
	}

	for _, q := range []string{
		`mutation { updateFileById(input: {id: 1, filePatch: {data: "not base64!"}}) { file { id } } }`,
		`mutation { updateFileById(input: {id: 1, filePatch: {data: "\\x6"}}) { file { id } } }`,
		`mutation { updateFileById(input: {id: 1, filePatch: {chunks: ["Yf8=", "?"]}}) { file { id } } }`,
		`mutation { updateFileById(input: {id: 1, filePatch: {blob: {data: "?"}}}) { file { id } } }`,
		`{ sizeOf(data: "?") }`,
		`{ hashByHash(hash: "?") { hash } }`,
	} {
		res := post(t, url, q, nil)
		if len(res.Errors) == 0 || !strings.Contains(res.Errors[0].Message, "binary value must be base64") {
			t.Errorf("%s: data %s, errors %v", q, res.Data, res.Errors)
		}
	}
}
