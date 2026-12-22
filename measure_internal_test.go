package pdbq

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/suprbdev/pdbcore/cache"
	"github.com/suprbdev/pdbcore/tune"

	"github.com/suprbdev/pdbq/internal/config"
)

func write(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadWorkload(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "a.graphql", `{ allUsers { nodes { id } } }`)
	write(t, dir, "b.graphql", `query B($id: Int!) { userById(id: $id) { id } allPosts { totalCount } }`)
	write(t, dir, "b.json", `{"id": 2}`)
	write(t, dir, "notes.txt", `ignored`)
	ops, err := LoadWorkload(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(ops) != 2 || ops[0].RootFields != 1 || ops[1].RootFields != 2 || ops[1].Variables["id"] != float64(2) || ops[0].Variables != nil {
		t.Fatalf("ops = %+v", ops)
	}
	if ops, err := LoadWorkload(filepath.Join(dir, "b.graphql")); err != nil || len(ops) != 1 || ops[0].Variables["id"] != float64(2) {
		t.Fatalf("one file: %+v, %v", ops, err)
	}

	pq := t.TempDir()
	manifest := write(t, pq, "queries.json", `{"h2": "{ allPosts { totalCount } }", "h1": "query($id: Int!) { userById(id: $id) { id } }"}`)
	write(t, pq, "queries.variables.json", `{"h1": {"id": 1}}`)
	ops, err = LoadWorkload(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if len(ops) != 2 || !strings.HasSuffix(ops[0].Name, ": h1") || ops[0].Variables["id"] != float64(1) || ops[1].Variables != nil {
		t.Fatalf("persisted: %+v", ops)
	}

	for name, tc := range map[string]struct {
		files map[string]string
		want  string
	}{
		"mutation":       {map[string]string{"m.graphql": `mutation { deleteUserById(input: {id: 1}) { clientMutationId } }`}, "a mutation; --measure runs queries only"},
		"subscription":   {map[string]string{"s.graphql": `subscription { listen(topic: "x") { query { __typename } } }`}, "a subscription"},
		"two operations": {map[string]string{"t.graphql": `query A { __typename } query B { __typename }`}, "want one operation, found 2"},
		"syntax":         {map[string]string{"x.graphql": `{ allUsers {`}, "x.graphql"},
		"bad variables":  {map[string]string{"v.graphql": `{ __typename }`, "v.json": `[1]`}, "v.json"},
		"empty":          {map[string]string{"readme.md": "x"}, "no operations"},
		"unknown hash":   {map[string]string{"q.json": `{"a": "{ __typename }"}`, "q.variables.json": `{"b": {}}`}, "b is not in"},
	} {
		t.Run(name, func(t *testing.T) {
			d := t.TempDir()
			target := d
			for f, c := range tc.files {
				p := write(t, d, f, c)
				if f == "q.json" {
					target = p
				}
			}
			if _, err := LoadWorkload(target); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func m(conns, fields int, rps, p99 []float64) *Measurement {
	return &Measurement{MaxConns: conns, ParallelFields: fields, RPS: rps, P50: p99, P99: p99, Requests: 1000}
}

func TestChoose(t *testing.T) {
	runs := []*Measurement{
		m(4, 1, []float64{1000, 1010, 990}, []float64{20, 21, 19}),
		m(6, 1, []float64{1300, 1320, 1290}, []float64{15, 16, 15}),
		m(9, 1, []float64{1360, 1380, 1340}, []float64{14, 18, 12}),
		m(14, 1, []float64{1400, 1450, 1350}, []float64{16, 17, 15}),
		m(9, 2, []float64{1500, 2000, 1000}, []float64{30, 30, 30}),
	}
	for goal, want := range map[tune.Goal][2]int{
		tune.Throughput: {9, 1},
		tune.Balanced:   {9, 1},
		tune.Small:      {6, 1},
		tune.Latency:    {6, 1},
	} {
		got := choose(runs, goal)
		if got.MaxConns != want[0] || got.ParallelFields != want[1] {
			t.Errorf("%s: chose %d/%d, want %d/%d", goal, got.MaxConns, got.ParallelFields, want[0], want[1])
		}
	}
	failing := m(20, 1, []float64{9000}, []float64{1})
	failing.Errors = 500
	if got := choose([]*Measurement{failing}, tune.Throughput); got != nil {
		t.Errorf("chose a failing setting: %+v", got)
	}
	if got := choose(append(runs, failing), tune.Throughput); got.MaxConns == 20 {
		t.Error("chose a failing setting")
	}
}

func TestMeasureHelpers(t *testing.T) {
	if got := median([]float64{3, 1, 2}); got != 2 {
		t.Errorf("median = %v", got)
	}
	if got := median([]float64{4, 1, 2, 3}); got != 2.5 {
		t.Errorf("median = %v", got)
	}
	s := make([]float64, 100)
	for i := range s {
		s[i] = float64(i + 1)
	}
	if p50, p99 := percentile(s, 0.5), percentile(s, 0.99); p50 != 50 || p99 != 99 {
		t.Errorf("percentiles = %v, %v", p50, p99)
	}
	for in, want := range map[string]string{
		"postgres://u:p@h:5432/db":          "postgres://u:p@h:5432/db?default_transaction_read_only=on",
		"postgresql://h/db?sslmode=disable": "postgresql://h/db?default_transaction_read_only=on&sslmode=disable",
		"host=h dbname=db":                  "host=h dbname=db default_transaction_read_only=on",
	} {
		if got := withRuntimeParam(in, "default_transaction_read_only", "on"); got != want {
			t.Errorf("withRuntimeParam(%q) = %q, want %q", in, got, want)
		}
	}
	if n, known := (tableSizes{{"a", -1}, {"b", -1}}).largest(); known || n != -1 {
		t.Errorf("unanalyzed: %d, %v", n, known)
	}
	if n, known := (tableSizes{{"a", 50}, {"b", -1}}).largest(); !known || n != 50 {
		t.Errorf("largest = %d, %v", n, known)
	}
}

func TestMeasuringPoolIsReadOnly(t *testing.T) {
	url := os.Getenv("PDBQ_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("PDBQ_TEST_DATABASE_URL not set; run `make test-e2e`")
	}
	cfg := config.DefaultConfig()
	cfg.Database.URL = url
	cfg.ConnectionIdentity()
	a := New(cfg)
	defer a.Close()
	ctx := context.Background()
	cat, err := a.LoadCatalog(ctx)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "schema.cache")
	if err := cache.Save(path, cat, cache.Writer{Product: "pdbq"}); err != nil {
		t.Fatal(err)
	}
	ms := &measurer{app: a, opts: MeasureOptions{}, cachePath: path}
	app, _, err := ms.executor(ctx, 3, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	var ro string
	if err := app.Pool().QueryRow(ctx, "SHOW transaction_read_only").Scan(&ro); err != nil || ro != "on" {
		t.Errorf("transaction_read_only = %q, %v", ro, err)
	}
	if _, err := app.Pool().Exec(ctx, "CREATE TEMP TABLE tune_write (x int)"); err == nil || !strings.Contains(err.Error(), "read-only transaction") {
		t.Errorf("write on the measuring pool: %v", err)
	}
	if n := app.Pool().Config().MaxConns; n != 3 || app.Config.TX.ParallelFields != 2 || app.Config.Watch.Enabled {
		t.Errorf("pool %d, config %+v", n, app.Config.TX)
	}
}

func TestMeasureLimits(t *testing.T) {
	for _, tc := range []struct {
		name               string
		goal               tune.Goal
		maxConns, clients  int
		estimate, room     int
		limit, wantClients int
		by                 string
	}{
		{"defaults above the estimate", tune.Throughput, 0, 0, 32, 90, 48, 96, "--max-conns"},
		{"small estimate keeps 32 clients", tune.Balanced, 0, 0, 4, 90, 6, 32, "--max-conns"},
		{"clients bounded", tune.Throughput, 0, 0, 200, 1000, 256, 256, "the number of clients"},
		{"database room", tune.Throughput, 0, 0, 32, 20, 20, 40, "the database's room"},
		{"flag", tune.Throughput, 16, 0, 32, 90, 16, 32, "--max-conns"},
		{"too few clients", tune.Throughput, 48, 32, 32, 90, 32, 32, "the number of clients"},
		{"latency", tune.Latency, 0, 0, 12, 90, 4, 4, "the number of clients"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := MeasureOptions{MaxConns: tc.maxConns, Concurrency: tc.clients}
			limit, by := m.limits(tc.goal, tc.estimate, tc.room)
			if limit != tc.limit || by != tc.by || m.Concurrency != tc.wantClients {
				t.Errorf("limit %d by %s, %d clients; want %d by %s, %d clients", limit, by, m.Concurrency, tc.limit, tc.by, tc.wantClients)
			}
		})
	}
}
