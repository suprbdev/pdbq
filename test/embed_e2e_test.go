package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/suprbdev/pdbq"
	"github.com/suprbdev/pdbq/internal/config"
)

const embedSchemaSQL = `
DROP SCHEMA IF EXISTS embed180 CASCADE;
CREATE SCHEMA embed180;
SET search_path TO embed180;
CREATE TABLE shelf (id int PRIMARY KEY, name text);
INSERT INTO shelf VALUES (1, 'a');
CREATE TABLE note (id int GENERATED ALWAYS AS IDENTITY PRIMARY KEY, owner text NOT NULL DEFAULT current_user,
	size int NOT NULL, shelf_id int REFERENCES shelf);
CREATE INDEX ON note (shelf_id);
INSERT INTO note (owner, size) VALUES ('anonymous', 1), ('app_user', 2), ('app_user', 3);
CREATE FUNCTION whoami() RETURNS text STABLE LANGUAGE sql AS $$
	SELECT concat_ws('|', current_user, current_setting('jwt.claims.user_id', true),
		current_setting('app.locale', true), current_setting('app.media', true), current_setting('statement_timeout')) $$;
CREATE FUNCTION set_whoami() RETURNS text VOLATILE LANGUAGE sql AS 'SELECT embed180.whoami()';
CREATE FUNCTION slow() RETURNS int STABLE LANGUAGE plpgsql AS $$ BEGIN PERFORM pg_sleep(10); RETURN 1; END $$;
ALTER TABLE note ENABLE ROW LEVEL SECURITY;
CREATE POLICY own ON note USING (owner = current_user);
GRANT USAGE ON SCHEMA embed180 TO anonymous, app_user;
GRANT SELECT, INSERT ON note TO anonymous, app_user;
GRANT SELECT, UPDATE ON shelf TO anonymous, app_user;
GRANT EXECUTE ON ALL FUNCTIONS IN SCHEMA embed180 TO anonymous, app_user;
RESET search_path;
`

const embedSecret = "embed180-secret-embed180-secret!"

// countingHook counts the operations its BeforeOperation sees.
type countingHook struct{ before, after atomic.Int32 }

func (*countingHook) Name() string  { return "counting" }
func (*countingHook) Priority() int { return 500 }
func (h *countingHook) BeforeOperation(ctx context.Context, _ *pdbq.Operation) (context.Context, error) {
	h.before.Add(1)
	return ctx, nil
}
func (h *countingHook) AfterOperation(context.Context, *pdbq.Operation, *pdbq.Result) { h.after.Add(1) }

// embedApp creates the embed180 schema and returns an App on it with JWT
// authentication, not serving yet.
func embedApp(t *testing.T, mutate func(*config.Config), plugins ...pdbq.Plugin) *pdbq.App {
	t.Helper()
	url := os.Getenv("PDBQ_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("PDBQ_TEST_DATABASE_URL not set; run `make test-e2e`")
	}
	conn := testConn(t)
	execAll(t, conn, embedSchemaSQL)
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = conn.Exec(bg, `DROP SCHEMA IF EXISTS embed180 CASCADE`)
		_, _ = conn.Exec(bg, `DROP EVENT TRIGGER IF EXISTS pdbq_watch; DROP EVENT TRIGGER IF EXISTS pdbq_watch_drop; DROP FUNCTION IF EXISTS pdbq_watch_notify()`)
	})
	cfg := config.DefaultConfig()
	cfg.Database.URL = url
	cfg.Schema.Schemas = []string{"embed180"}
	jwtIdentity(&cfg, embedSecret)
	cfg.Roles.Allowed = []string{"app_user"}
	cfg.RequestSettings.Headers = map[string]string{"x-locale": "app.locale"}
	cfg.RequestSettings.Static = map[string]string{"app.media": "m"}
	if mutate != nil {
		mutate(&cfg)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	app := pdbq.New(cfg, pdbq.WithPlugins(plugins...))
	t.Cleanup(app.Close)
	return app
}

func serveApp(t *testing.T, app *pdbq.App) string {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	h, err := app.Handler(ctx)
	if err != nil {
		t.Fatal(err)
	}
	hs := httptest.NewServer(h)
	t.Cleanup(hs.Close)
	return hs.URL
}

func embedToken(t *testing.T, role string, expires time.Duration) string {
	t.Helper()
	s, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"role": role, "user_id": 7, "exp": time.Now().Add(expires).Unix(),
	}).SignedString([]byte(embedSecret))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// request builds a request for a custom route with the given bearer token.
func request(bearer string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/custom", nil)
	r.Header.Set("X-Locale", "ja")
	if bearer != "" {
		r.Header.Set("Authorization", "Bearer "+bearer)
	}
	return r
}

func run(t *testing.T, app *pdbq.App, id pdbq.Identity, req pdbq.ExecRequest) string {
	t.Helper()
	res, err := app.ExecuteAs(context.Background(), id, req)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestExecuteAsMatchesHandler: a request sent to /graphql and one run from a
// custom route get the same data, errors and refusals.
func TestExecuteAsMatchesHandler(t *testing.T) {
	hook := &countingHook{}
	app := embedApp(t, nil, hook)
	url := serveApp(t, app)
	queries := []string{
		`{ whoami allNotes { totalCount nodes { size } } }`,
		`mutation { setWhoami(input: {}) { string } }`,
		`{ allNotes { nope } }`,
		`{ allNotes(first: 1000000) { totalCount } }`,
	}
	for name, bearer := range map[string]string{
		"anonymous": "",
		"app_user":  embedToken(t, "app_user", time.Hour),
	} {
		t.Run(name, func(t *testing.T) {
			id, err := app.Authenticate(request(bearer))
			if err != nil {
				t.Fatal(err)
			}
			if id.Role != name || !id.Authenticated() {
				t.Fatalf("identity %+v", id)
			}
			headers := map[string]string{"X-Locale": "ja"}
			if bearer != "" {
				headers["Authorization"] = "Bearer " + bearer
			}
			for _, q := range queries {
				before := hook.before.Load()
				want := postRaw(t, url, q, headers)
				handled := hook.before.Load() - before
				if got := run(t, app, id, pdbq.ExecRequest{Query: q}); got != want {
					t.Errorf("%s\nExecuteAs %s\n/graphql  %s", q, got, want)
				}
				if again := hook.before.Load() - before - handled; again != handled {
					t.Errorf("%s: request hook ran %d times for /graphql, %d for ExecuteAs", q, handled, again)
				}
			}
			if hook.before.Load() == 0 {
				t.Error("request hook never ran")
			}
		})
	}
	for name, tc := range map[string]struct {
		bearer string
		status int
		code   string
	}{
		"expired":          {embedToken(t, "app_user", -time.Hour), http.StatusUnauthorized, "invalid_token"},
		"role not allowed": {embedToken(t, "pdbq", time.Hour), http.StatusForbidden, "role_not_allowed"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := app.Authenticate(request(tc.bearer))
			var ae *pdbq.AuthError
			if !errors.As(err, &ae) || ae.Status != tc.status || string(ae.Code) != tc.code {
				t.Fatalf("err = %#v", err)
			}
			rec := httptest.NewRecorder()
			pdbq.WriteAuthError(rec, err)
			req, err := http.NewRequest(http.MethodPost, url+"/graphql", strings.NewReader(`{"query":"{ whoami }"}`))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+tc.bearer)
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = res.Body.Close() }()
			want, err := io.ReadAll(res.Body)
			if err != nil {
				t.Fatal(err)
			}
			if rec.Code != res.StatusCode || rec.Body.String() != string(want) {
				t.Errorf("got  %d %s\nwant %d %s", rec.Code, rec.Body, res.StatusCode, want)
			}
			for _, h := range []string{"WWW-Authenticate", "Content-Type"} {
				if got := rec.Header().Get(h); got == "" || got != res.Header.Get(h) {
					t.Errorf("%s: got %q, want %q", h, got, res.Header.Get(h))
				}
			}
		})
	}
}

func TestExecuteAsRefusals(t *testing.T) {
	app := embedApp(t, nil)
	ctx := context.Background()
	id := pdbq.Identity{Role: "app_user"}
	req := pdbq.ExecRequest{Query: `{ whoami }`}
	noop := func(pdbq.Querier) error { return nil }
	if _, err := app.ExecuteAs(ctx, id, req); !errors.Is(err, pdbq.ErrNotServing) {
		t.Errorf("before Handler: %v", err)
	}
	if err := app.RunAs(ctx, id, noop); !errors.Is(err, pdbq.ErrNotServing) {
		t.Errorf("RunAs before Handler: %v", err)
	}
	serveApp(t, app)
	if got := run(t, app, id, req); !strings.HasPrefix(got, `{"data":{"whoami":"app_user|`) {
		t.Errorf("own identity: %s", got)
	}
	if _, err := app.ExecuteAs(ctx, pdbq.Identity{}, req); !errors.Is(err, pdbq.ErrNoRole) {
		t.Errorf("identity without a role: %v", err)
	}
	if err := app.RunAs(ctx, pdbq.Identity{}, noop); !errors.Is(err, pdbq.ErrNoRole) {
		t.Errorf("RunAs without a role: %v", err)
	}
	if _, err := app.ExecuteAs(ctx, id, pdbq.ExecRequest{Query: `{ whoami }`, Role: "pdbq"}); err == nil {
		t.Error("a role in the request was accepted")
	}
	if _, err := app.ExecuteAs(ctx, id, pdbq.ExecRequest{Query: `{ whoami }`, Contract: "x"}); err == nil {
		t.Error("an unknown contract was accepted")
	}
	if got := run(t, app, pdbq.Identity{Role: "app_user"}, pdbq.ExecRequest{
		Query: `{ whoami }`, Settings: map[string]string{"role": "pdbq"},
	}); !strings.Contains(got, `"errors"`) {
		t.Errorf("a setting changing the role was accepted: %s", got)
	}
	app.Close()
	if _, err := app.ExecuteAs(ctx, id, req); !errors.Is(err, pdbq.ErrNotServing) {
		t.Errorf("after Close: %v", err)
	}
}

// TestStatementTimeout: a request lowers statement_timeout for itself on
// every execution path, and never raises it.
func TestStatementTimeout(t *testing.T) {
	app := embedApp(t, func(c *config.Config) {
		c.Database.MaxConns = 1
		c.TX.Partial.Enabled = true
	})
	serveApp(t, app)
	id := pdbq.Identity{Role: "app_user"}
	timeout := func(req pdbq.ExecRequest) string {
		t.Helper()
		got := run(t, app, id, req)
		i, j := strings.LastIndex(got, "|"), strings.LastIndex(got, `"`)
		if i < 0 || j < i {
			t.Fatalf("result %s", got)
		}
		return got[i+1 : j]
	}
	const query, mutation = `{ whoami }`, `mutation { setWhoami(input: {}) { string } }`
	configured := timeout(pdbq.ExecRequest{Query: query})
	for name, req := range map[string]pdbq.ExecRequest{
		"query":            {Query: query},
		"mutation":         {Query: mutation},
		"partial mutation": {Query: mutation, PartialMutations: true},
	} {
		t.Run(name, func(t *testing.T) {
			req.StatementTimeout = 1500 * time.Millisecond
			if got := timeout(req); got != "1500ms" {
				t.Errorf("lowered: %s", got)
			}
			req.StatementTimeout = 24 * time.Hour
			if got := timeout(req); got != configured && configured != "0" {
				t.Errorf("raised from %s to %s", configured, got)
			}
			req.Settings = map[string]string{"app.locale": "x"}
			req.StatementTimeout = 0
			if got := timeout(req); got != configured {
				t.Errorf("left behind: %s, want %s", got, configured)
			}
		})
	}
	start := time.Now()
	got := run(t, app, id, pdbq.ExecRequest{Query: `{ slow }`, StatementTimeout: 100 * time.Millisecond})
	if !strings.Contains(got, "pg:57014") && !strings.Contains(got, "timeout") || time.Since(start) > 5*time.Second {
		t.Errorf("slow query after %s: %s", time.Since(start), got)
	}
}

func TestRunAs(t *testing.T) {
	app := embedApp(t, nil)
	serveApp(t, app)
	ctx := context.Background()
	id, err := app.Authenticate(request(embedToken(t, "app_user", time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	var who string
	var n int
	read := func(q pdbq.Querier) error {
		return q.QueryRow(ctx, `SELECT embed180.whoami(), count(*) FROM embed180.note`).Scan(&who, &n)
	}
	if err := app.RunAs(ctx, id, read); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(who, "app_user|7|ja|m|") || n != 2 {
		t.Errorf("ran as %q seeing %d rows", who, n)
	}
	failed := errors.New("no")
	if err := app.RunAs(ctx, id, func(q pdbq.Querier) error {
		if _, err := q.Exec(ctx, `INSERT INTO embed180.note (owner, size) VALUES (current_user, 9)`); err != nil {
			return err
		}
		return failed
	}); !errors.Is(err, failed) {
		t.Fatalf("err = %v", err)
	}
	if err := app.RunAs(ctx, id, read); err != nil || n != 2 {
		t.Errorf("after a failed function: %d rows, err %v", n, err)
	}
}

// TestExecuteAsWatch: ExecuteAs follows watch-mode rebuilds.
func TestExecuteAsWatch(t *testing.T) {
	app := embedApp(t, func(c *config.Config) {
		c.Watch.Enabled = true
		c.Watch.PollInterval = 200 * time.Millisecond
	})
	serveApp(t, app)
	execAll(t, testConn(t), `CREATE TABLE embed180.later (id int PRIMARY KEY)`, `GRANT SELECT ON embed180.later TO app_user`)
	deadline := time.Now().Add(watchDeadline)
	for {
		got := run(t, app, pdbq.Identity{Role: "app_user"}, pdbq.ExecRequest{Query: `{ allLaters { totalCount } }`})
		if got == `{"data":{"allLaters":{"totalCount":0}}}` {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("still on the old schema: %s", got)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestExecuteAsContracts(t *testing.T) {
	app, _ := contractsServer(t, false)
	id, err := app.Authenticate(request(""))
	if err != nil {
		t.Fatal(err)
	}
	const audits = `{ allAudits { totalCount } }`
	if got := run(t, app, id, pdbq.ExecRequest{Query: audits, Contract: "internal"}); !strings.HasPrefix(got, `{"data"`) {
		t.Errorf("internal: %s", got)
	}
	if got := run(t, app, id, pdbq.ExecRequest{Query: audits, Contract: "public"}); !strings.Contains(got, "graphql_validation_failed") {
		t.Errorf("public: %s", got)
	}
	for _, name := range []string{"", "nope"} {
		if _, err := app.ExecuteAs(context.Background(), id, pdbq.ExecRequest{Query: audits, Contract: name}); err == nil {
			t.Errorf("contract %q was accepted", name)
		}
	}
	if res, err := app.Execute(context.Background(), pdbq.ExecRequest{Query: audits, Contract: "public"}); err != nil || len(res.Errors) == 0 {
		t.Errorf("Execute on a contract: %v %v", res, err)
	}
}

// statsField adds stats, an object of its own type, to note connections.
type statsField struct{}

func (statsField) Name() string  { return "stats_field" }
func (statsField) Priority() int { return 500 }
func (statsField) TransformSchema(_ context.Context, b *pdbq.SchemaBuilder) error {
	b.Objects["NoteStats"] = &pdbq.Object{Name: "NoteStats", Fields: []*pdbq.Field{
		{Name: "count", Type: "Int!"}, {Name: "total", Type: "Int"},
	}}
	return b.AddConnectionField("embed180.note", pdbq.ConnectionField{
		Name: "stats", Type: "NoteStats!",
		Args: []pdbq.Arg{{Name: "over", Type: "Int"}},
		Compile: func(c *pdbq.ConnectionFieldContext) (string, error) {
			where := c.Where
			if over, ok := c.Args["over"].(int64); ok {
				where += " AND " + c.Column("size") + " > " + c.Bind(over, "int")
			}
			obj, err := c.Object(map[string]string{"count": "count(*)", "total": "sum(" + c.Column("size") + ")"})
			return "SELECT " + obj + " FROM " + c.From + " WHERE " + where, err
		},
	})
}

// TestConnectionFieldObject: a plugin's field may return an object, and in a
// mutation payload reads the rows the mutation wrote.
func TestConnectionFieldObject(t *testing.T) {
	app := embedApp(t, nil, statsField{})
	serveApp(t, app)
	id := pdbq.Identity{Role: "app_user"}
	for _, tc := range []struct{ query, want string }{
		{`{ allNotes(first: 1) { stats { n: count ...F } big: stats(over: 2) { __typename count @skip(if: true) total } } }
			fragment F on NoteStats { count total }`,
			`{"data":{"allNotes":{"stats":{"n":2,"count":2,"total":5},"big":{"__typename":"NoteStats","total":3}}}}`},
		{`mutation { updateShelfById(input: {id: 1, shelfPatch: {notesByShelfId: {create: [{size: 40}, {size: 2}]}}}) {
			shelf { notesByShelfId { totalCount stats { count total } } } } }`,
			`{"data":{"updateShelfById":{"shelf":{"notesByShelfId":{"totalCount":2,"stats":{"count":2,"total":42}}}}}}`},
	} {
		if got := run(t, app, id, pdbq.ExecRequest{Query: tc.query}); strings.ReplaceAll(strings.ReplaceAll(got, " : ", ":"), ", ", ",") != tc.want {
			t.Errorf("got  %s\nwant %s", got, tc.want)
		}
	}
}
