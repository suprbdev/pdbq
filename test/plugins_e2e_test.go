package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/suprbdev/pdbcore/confx"

	"github.com/suprbdev/pdbq"
	"github.com/suprbdev/pdbq/internal/config"
	"github.com/suprbdev/pdbq/internal/plugintest"
)

// pluginCache keeps the compiled test plugin between the servers of a run.
var pluginCache string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "pdbq-plugins")
	if err != nil {
		panic(err)
	}
	pluginCache = dir
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

const pluginsSQL = `
DROP SCHEMA IF EXISTS plugins_e2e CASCADE;
CREATE SCHEMA plugins_e2e;
CREATE TABLE plugins_e2e.item (id int PRIMARY KEY, name text, secret text);
INSERT INTO plugins_e2e.item VALUES (1, 'a', 's3cret');
CREATE TABLE plugins_e2e.internal_note (id int PRIMARY KEY);
CREATE FUNCTION plugins_e2e.tenant() RETURNS text STABLE LANGUAGE sql AS $$ SELECT current_setting('app.tenant', true) $$;
`

func pluginsDB(t *testing.T) *pgx.Conn {
	t.Helper()
	conn := testConn(t)
	execAll(t, conn, pluginsSQL)
	t.Cleanup(func() {
		if c, err := pgx.Connect(context.Background(), os.Getenv("PDBQ_TEST_DATABASE_URL")); err == nil {
			_, _ = c.Exec(context.Background(), `DROP SCHEMA IF EXISTS plugins_e2e CASCADE`)
			_ = c.Close(context.Background())
		}
	})
	return conn
}

func pluginsApp(t *testing.T, log *slog.Logger, more func(*config.Config)) *pdbq.App {
	t.Helper()
	cfg := config.DefaultConfig()
	cfg.Database.URL = os.Getenv("PDBQ_TEST_DATABASE_URL")
	cfg.Schema.Schemas = []string{"plugins_e2e"}
	noIdentity(&cfg)
	cfg.Plugins.Load = []confx.PluginEntry{plugintest.Guard(t)}
	cfg.Plugins.CacheDir = pluginCache
	cfg.Plugins.Limits.CallTimeout = 5 * time.Second
	if more != nil {
		more(&cfg)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	app := pdbq.New(cfg, pdbq.WithLogger(log))
	t.Cleanup(app.Close)
	return app
}

func pluginsServer(t *testing.T, log *slog.Logger, more func(*config.Config)) (*pdbq.App, string) {
	t.Helper()
	app := pluginsApp(t, log, more)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	h, err := app.Handler(ctx)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return app, srv.URL
}

func headersMode(c *config.Config) {
	c.Auth.Mode = "headers"
	c.Auth.Headers.TrustedProxies = []string{"127.0.0.1/32", "::1/128"}
}

// send posts a query with headers and returns the status and compact body.
func send(t *testing.T, url, query string, headers map[string]string) (int, string) {
	t.Helper()
	body, err := json.Marshal(map[string]string{"query": query})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, url+"/graphql", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := json.Compact(&out, raw); err != nil {
		return res.StatusCode, string(raw)
	}
	return res.StatusCode, out.String()
}

func TestPluginTagsAndNames(t *testing.T) {
	pluginsDB(t)
	_, url := pluginsServer(t, nil, nil)
	if _, got := send(t, url, `{ allItems_v1 { nodes { id name } } }`, nil); got != `{"data":{"allItems_v1":{"nodes":[{"id":1,"name":"a"}]}}}` {
		t.Errorf("renamed field: %s", got)
	}
	for _, q := range []string{`{ allItems { nodes { id } } }`, `{ allItems_v1 { nodes { secret } } }`} {
		if _, got := send(t, url, q, nil); !strings.Contains(got, "graphql_validation_failed") {
			t.Errorf("%s: %s", q, got)
		}
	}
}

func TestPluginRequests(t *testing.T) {
	conn := pluginsDB(t)
	var log lockedBuffer
	app, url := pluginsServer(t, slog.New(slog.NewTextHandler(&log, nil)), headersMode)
	with := func(action string) map[string]string {
		return map[string]string{"X-Plugin": action, "X-Pdbq-Claim-Tenant": "42", "X-Pdbq-Claim-Other": "hidden"}
	}
	for _, tc := range []struct {
		name, query string
		headers     map[string]string
		want        string
	}{
		{"setting of the plugin", `{ tenant }`, with(""), `{"data":{"tenant":"42"}}`},
		{"refusal", `{ tenant }`, with("reject"),
			`{"errors":[{"message":"closed for today","extensions":{"code":"operation_rejected","reason":"closed"}}]}`},
		{"operation as the plugin sees it", `query Q { a: tenant allItems_v1 { nodes { id } } b: tenant }`, with("echo"),
			`query Q [tenant allItems_v1] role= contract= claims=map[tenant:42]`},
		{"failure", `mutation { deleteItemById(input: {id: 1}) { clientMutationId } }`, with("panic"),
			`{"errors":[{"message":"internal error","extensions":{"code":"internal"}}]}`},
	} {
		if _, got := send(t, url, tc.query, tc.headers); !strings.Contains(got, tc.want) {
			t.Errorf("%s: got %s, want %s", tc.name, got, tc.want)
		}
	}
	if _, got := send(t, url, `{ tenant }`, map[string]string{"X-Pdbq-Claim-Sub": "7"}); strings.Contains(got, "42") {
		t.Errorf("setting left over from another request: %s", got)
	}
	var rows int
	if err := conn.QueryRow(context.Background(), `SELECT count(*) FROM plugins_e2e.item`).Scan(&rows); err != nil || rows != 1 {
		t.Errorf("an operation the plugin failed on ran: %d rows, %v", rows, err)
	}
	if !strings.Contains(log.String(), "request hook of a loaded plugin failed") || !strings.Contains(log.String(), "secret of the plugin") {
		t.Errorf("the log does not explain the failure:\n%s", log.String())
	}

	res, err := app.ExecuteAs(context.Background(), pdbq.Identity{Role: "anonymous", Claims: map[string]any{"tenant": 7}},
		pdbq.ExecRequest{Query: `{ __typename }`, Headers: http.Header{"X-Plugin": {"echo"}}})
	if err != nil || len(res.Errors) != 1 || !strings.Contains(res.Errors[0].Message, "query  [__typename] role=anonymous contract= claims=map[tenant:7]") {
		t.Errorf("ExecuteAs: %+v, %v", res, err)
	}
}

func TestPluginWebSocket(t *testing.T) {
	pluginsDB(t)
	_, url := pluginsServer(t, nil, func(c *config.Config) {
		headersMode(c)
		c.Subscriptions.Enabled = true
	})
	for action, want := range map[string]string{"reject": `"reason":"closed"`, "": `"tenant":"42"`} {
		got := oneOverWebSocket(t, url, `{ tenant }`, http.Header{"X-Plugin": {action}, "X-Pdbq-Claim-Tenant": {"42"}})
		if !strings.Contains(got, want) {
			t.Errorf("action %q: got %s, want %s", action, got, want)
		}
	}
}

func TestPluginContractsAndMetrics(t *testing.T) {
	pluginsDB(t)
	_, url := pluginsServer(t, nil, func(c *config.Config) {
		c.Contracts = []confx.Contract{{Name: "public"}, {Name: "staff"}}
		c.Metrics.Enabled = true
	})
	for _, tc := range []struct{ contract, field, want string }{
		{"public", "allItems_v1", `"data":{"allItems_v1"`},
		{"staff", "allItems_v1", `"data":{"allItems_v1"`},
		{"staff", "allInternalNotes_v1", `"data":{"allInternalNotes_v1"`},
		{"public", "allInternalNotes_v1", "graphql_validation_failed"},
	} {
		if _, got := send(t, url+"/"+tc.contract, `{ `+tc.field+` { nodes { id } } }`, nil); !strings.Contains(got, tc.want) {
			t.Errorf("%s in %s: %s", tc.field, tc.contract, got)
		}
	}
	if _, got := send(t, url+"/staff", `{ tenant }`, map[string]string{"X-Plugin": "echo"}); !strings.Contains(got, "contract=staff") {
		t.Errorf("contract as the plugin sees it: %s", got)
	}
	res, err := http.Get(url + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`pdbq_plugin_calls_total{hook="request",plugin="guard",result="ok"} 3`,
		`pdbq_plugin_calls_total{hook="request",plugin="guard",result="rejected"} 1`,
		`pdbq_plugin_calls_total{hook="names",plugin="guard",result="ok"} 3`,
		`pdbq_plugin_call_duration_seconds_count{hook="request",plugin="guard"} 4`,
	} {
		if !strings.Contains(string(body), want+"\n") {
			t.Errorf("metrics lack %s", want)
		}
	}
}

// TestPluginWatch: a rebuild uses the plugins, and one a plugin fails keeps
// the schema as it was.
func TestPluginWatch(t *testing.T) {
	conn := pluginsDB(t)
	var log lockedBuffer
	app, url := pluginsServer(t, slog.New(slog.NewTextHandler(&log, nil)), func(c *config.Config) { c.Watch.Enabled = true })
	select {
	case <-app.WatchReady():
	case <-time.After(15 * time.Second):
		t.Fatal("the watcher never became ready")
	}
	wait := func(what string, done func() bool) {
		t.Helper()
		for deadline := time.Now().Add(15 * time.Second); !done(); time.Sleep(50 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%s never happened\n%s", what, log.String())
			}
		}
	}
	later := func() bool {
		_, got := send(t, url, `{ allLaters_v1 { nodes { id } } }`, nil)
		return strings.Contains(got, `"data":{"allLaters_v1"`)
	}
	execAll(t, conn, `CREATE TABLE plugins_e2e.later (id int PRIMARY KEY)`)
	wait("the rebuild", later)
	execAll(t, conn, `CREATE TABLE plugins_e2e.boom (id int PRIMARY KEY)`)
	wait("the failed rebuild", func() bool { return strings.Contains(log.String(), "returned an empty name") })
	if !later() {
		t.Error("the schema changed after a failed rebuild")
	}
	if _, got := send(t, url, `{ allBooms { nodes { id } } }`, nil); !strings.Contains(got, "graphql_validation_failed") {
		t.Errorf("a table without a name of the plugin is served: %s", got)
	}
}

func TestPluginStopsStartup(t *testing.T) {
	conn := pluginsDB(t)
	start := func(edit func(*config.Config)) error {
		_, err := pluginsApp(t, nil, edit).Handler(context.Background())
		return err
	}
	if err := start(nil); err != nil {
		t.Fatal(err)
	}
	if err := start(func(c *config.Config) { c.Plugins.Load[0].SHA256 = strings.Repeat("0", 64) }); err == nil || !strings.Contains(err.Error(), "plugin.yaml has the hash") {
		t.Errorf("wrong hash: %v", err)
	}
	if err := start(func(c *config.Config) { c.Plugins.Load[0].Allow = []string{"tags"} }); err == nil || !strings.Contains(err.Error(), "the plugin needs names") {
		t.Errorf("missing grant: %v", err)
	}
	execAll(t, conn, `CREATE TABLE plugins_e2e.boom (id int PRIMARY KEY)`)
	if err := start(nil); err == nil || !strings.Contains(err.Error(), `plugin guard: all_rows_field of "allBooms"`) {
		t.Errorf("failed name: %v", err)
	}
	if err := start(func(c *config.Config) { c.Plugins.Disabled = []string{"guard"} }); err != nil {
		t.Errorf("disabled plugin: %v", err)
	}
}

// oneOverWebSocket runs query as one operation over a WebSocket opened with
// headers and returns the message answering it.
func oneOverWebSocket(t *testing.T, url, query string, headers http.Header) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, url+"/graphql", &websocket.DialOptions{Subprotocols: []string{"graphql-transport-ws"}, HTTPHeader: headers})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.CloseNow() }()
	payload, err := json.Marshal(map[string]any{"id": "1", "type": "subscribe", "payload": map[string]string{"query": query}})
	if err != nil {
		t.Fatal(err)
	}
	for _, msg := range []string{`{"type":"connection_init"}`, string(payload)} {
		if err := c.Write(ctx, websocket.MessageText, []byte(msg)); err != nil {
			t.Fatal(err)
		}
		_, got, err := c.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if msg == string(payload) {
			return string(got)
		}
	}
	return ""
}
