package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5"

	"github.com/suprbdev/pdbq"
)

const (
	testSchema = "embed_e2e"
	secret     = "embed-example-secret-of-32-bytes!"
)

const testSQL = `
DROP SCHEMA IF EXISTS embed_e2e CASCADE;
CREATE SCHEMA embed_e2e;
SET search_path TO embed_e2e;
CREATE TABLE shelf (id int PRIMARY KEY, name text NOT NULL);
CREATE TABLE item (id int PRIMARY KEY, shelf_id int NOT NULL REFERENCES shelf, size int, weight int,
	owner text NOT NULL, updated_at timestamptz NOT NULL DEFAULT now());
CREATE INDEX ON item (shelf_id);
CREATE INDEX ON item (size);
CREATE TABLE hidden (id int PRIMARY KEY, size int);
COMMENT ON TABLE hidden IS '@omit';
COMMENT ON COLUMN item.weight IS '@omit read';
INSERT INTO shelf VALUES (1, 'a'), (2, 'b'), (3, 'empty');
INSERT INTO item SELECT g, 1 + g % 2, g, g, CASE WHEN g <= 8 THEN 'all' ELSE 'app_user' END FROM generate_series(1, 10) g;
CREATE FUNCTION big_items(min_size int) RETURNS SETOF item STABLE LANGUAGE sql AS
	'SELECT * FROM embed_e2e.item WHERE size >= min_size ORDER BY id';
ALTER TABLE item ENABLE ROW LEVEL SECURITY;
CREATE POLICY visible ON item FOR SELECT USING (owner = 'all' OR owner = current_user);
GRANT USAGE ON SCHEMA embed_e2e TO anonymous, app_user;
GRANT SELECT ON ALL TABLES IN SCHEMA embed_e2e TO anonymous, app_user;
GRANT EXECUTE ON ALL FUNCTIONS IN SCHEMA embed_e2e TO anonymous, app_user;
RESET search_path;
`

// serve runs the program's handler on the test database, with extra
// plugins, and returns its URL.
func serve(t *testing.T, extra ...pdbq.Plugin) string {
	t.Helper()
	url := os.Getenv("PDBQ_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("PDBQ_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = conn.Exec(ctx, `DROP SCHEMA IF EXISTS embed_e2e CASCADE`)
		_ = conn.Close(ctx)
	})
	if _, err := conn.Exec(ctx, testSQL); err != nil {
		t.Fatal(err)
	}

	cfg := pdbq.DefaultConfig()
	cfg.Database.URL = url
	cfg.Schema.Schemas = []string{testSchema}
	cfg.Schema.FunctionConnections = true
	cfg.Auth.Mode = "jwt"
	cfg.Auth.JWT.Secret = secret
	cfg.Roles.Switch = true
	cfg.Roles.Anonymous = "anonymous"
	cfg.Roles.Allowed = []string{"app_user"}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	app := newApp(cfg, testSchema)
	for _, p := range extra {
		app.Registry.Add(p)
	}
	t.Cleanup(app.Close)
	h, err := newHandler(ctx, app, testSchema)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv.URL
}

func token(t *testing.T, role string, expires time.Time) string {
	t.Helper()
	s, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"role": role, "exp": expires.Unix()}).SignedString([]byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func do(t *testing.T, req *http.Request, bearer string) (*http.Response, string) {
	t.Helper()
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res, string(body)
}

func graphql(t *testing.T, url, bearer, query string, vars map[string]any) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{"query": query, "variables": vars})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, url+"/graphql", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	_, got := do(t, req, bearer)
	var compact bytes.Buffer
	if err := json.Compact(&compact, []byte(got)); err != nil {
		t.Fatalf("%v: %s", err, got)
	}
	return compact.String()
}

func TestConnectionFields(t *testing.T) {
	url := serve(t)
	user := token(t, "app_user", time.Now().Add(time.Hour))
	for _, tc := range []struct {
		name, bearer, query string
		vars                map[string]any
		want                string
	}{
		{name: "root under rls", query: `{ allItems(first: 1) { totalCount sizeHistogram(buckets: 4) } }`,
			want: `{"data":{"allItems":{"totalCount":8,"sizeHistogram":[2,2,2,2]}}}`},
		{name: "root as another role", bearer: user, query: `{ allItems { totalCount sizeHistogram(buckets: 2) } }`,
			want: `{"data":{"allItems":{"totalCount":10,"sizeHistogram":[5,5]}}}`},
		{name: "default argument", query: `{ allItems { sizeHistogram } }`,
			want: `{"data":{"allItems":{"sizeHistogram":[1,1,1,0,1,1,0,1,1,1]}}}`},
		{name: "variables and two aliases", vars: map[string]any{"n": 1, "min": 5},
			query: `query ($n: Int!, $min: Int) { allItems(filter: {size: {greaterThanOrEqualTo: $min}}) {
				one: sizeHistogram(buckets: $n) two: sizeHistogram(buckets: 2) } }`,
			want: `{"data":{"allItems":{"one":[4],"two":[2,2]}}}`},
		{name: "omitted variable takes the default", query: `query ($l: Int = 2) { allItems { csv(limit: $l) } }`,
			want: `{"data":{"allItems":{"csv":"1,1\n2,2"}}}`},
		{name: "condition", query: `{ allItems(condition: {shelfId: 1}) { sizeHistogram(buckets: 1) csv(limit: 2) } }`,
			want: `{"data":{"allItems":{"sizeHistogram":[4],"csv":"2,2\n4,4"}}}`},
		{name: "nested", query: `{ allShelfs(orderBy: ID_ASC) { nodes { itemsByShelfId(first: 1, filter: {size: {lessThan: 7}}) {
				nodes { id } csv(orderBy: [SIZE_DESC]) sizeHistogram(buckets: 1) } } } }`,
			want: `{"data":{"allShelfs":{"nodes":[` +
				`{"itemsByShelfId":{"nodes":[{"id":2}],"csv":"6,6\n4,4\n2,2","sizeHistogram":[3]}},` +
				`{"itemsByShelfId":{"nodes":[{"id":1}],"csv":"5,5\n3,3\n1,1","sizeHistogram":[3]}},` +
				`{"itemsByShelfId":{"nodes":[],"csv":"","sizeHistogram":[0]}}]}}}`},
		{name: "function", query: `{ bigItems(minSize: 5, first: 1, filter: {size: {lessThan: 8}}) {
				nodes { id } totalCount csv(orderBy: [SIZE_DESC], limit: 2) sizeHistogram(buckets: 1) } }`,
			want: `{"data":{"bigItems":{"nodes":[{"id":5}],"totalCount":3,"csv":"7,7\n6,6","sizeHistogram":[3]}}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := graphql(t, url, tc.bearer, tc.query, tc.vars); got != tc.want {
				t.Errorf("got  %s\nwant %s", got, tc.want)
			}
		})
	}
	for _, tc := range []struct{ name, query, message string }{
		{"client error", `{ allItems { sizeHistogram(buckets: 101) } }`, "buckets must be between 1 and 100"},
		{"distinctOn", `{ allItems(distinctOn: [SHELF_ID]) { sizeHistogram } }`, "sizeHistogram cannot be combined with distinctOn"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := graphql(t, url, "", tc.query, nil)
			if !strings.Contains(got, tc.message) || !strings.Contains(got, `"code":"invalid_argument"`) {
				t.Errorf("got %s", got)
			}
		})
	}
}

// TestHidden: a plugin asking for an omitted table or column adds nothing.
func TestHidden(t *testing.T) {
	url := serve(t,
		histogram{table: testSchema + ".item", column: "weight", field: "weightHistogram"},
		histogram{table: testSchema + ".hidden", column: "size", field: "hiddenHistogram"},
		histogram{table: testSchema + ".missing", column: "size", field: "missingHistogram"},
	)
	req, err := http.NewRequest(http.MethodGet, url+"/schema.graphql", nil)
	if err != nil {
		t.Fatal(err)
	}
	res, sdl := do(t, req, "")
	if res.StatusCode != http.StatusOK || !strings.Contains(sdl, "sizeHistogram(") || !strings.Contains(sdl, "scalar CSV") {
		t.Fatalf("%d: fields missing from the schema", res.StatusCode)
	}
	for _, name := range []string{"weightHistogram", "hiddenHistogram", "missingHistogram"} {
		if strings.Contains(sdl, name) {
			t.Errorf("schema has %s", name)
		}
	}
}

func TestRoute(t *testing.T) {
	url := serve(t)
	user := token(t, "app_user", time.Now().Add(time.Hour))
	get := func(bearer, query, etag string) (*http.Response, string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, url+"/items.csv"+query, nil)
		if err != nil {
			t.Fatal(err)
		}
		if etag != "" {
			req.Header.Set("If-None-Match", etag)
		}
		return do(t, req, bearer)
	}
	anon, body := get("", "?minSize=7", "")
	if anon.StatusCode != http.StatusOK || body != "8,8\n7,7" {
		t.Fatalf("anonymous: %d %q", anon.StatusCode, body)
	}
	own, body := get(user, "?minSize=7", "")
	if own.StatusCode != http.StatusOK || body != "10,10\n9,9\n8,8\n7,7" {
		t.Fatalf("app_user: %d %q", own.StatusCode, body)
	}
	if own.Header.Get("ETag") == anon.Header.Get("ETag") {
		t.Error("two users seeing different rows share an ETag")
	}
	if res, _ := get(user, "?minSize=7", own.Header.Get("ETag")); res.StatusCode != http.StatusNotModified {
		t.Errorf("If-None-Match: %d", res.StatusCode)
	}
	if res, body := get(token(t, "app_user", time.Now().Add(-time.Hour)), "", ""); res.StatusCode != http.StatusUnauthorized ||
		!strings.Contains(body, `"code":"invalid_token"`) || !strings.Contains(res.Header.Get("WWW-Authenticate"), "invalid_token") {
		t.Errorf("expired token: %d %s", res.StatusCode, body)
	}
	if res, body := get(token(t, "postgres", time.Now().Add(time.Hour)), "", ""); res.StatusCode != http.StatusForbidden ||
		!strings.Contains(body, `"code":"role_not_allowed"`) {
		t.Errorf("role not allowed: %d %s", res.StatusCode, body)
	}
}
