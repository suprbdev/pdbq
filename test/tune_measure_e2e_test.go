package e2e

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/suprbdev/pdbcore/tune"

	"github.com/suprbdev/pdbq"
	"github.com/suprbdev/pdbq/internal/config"
)

// TestTuneMeasure replays a small workload at a few settings and suggests
// the measured pool size.
func TestTuneMeasure(t *testing.T) {
	url := os.Getenv("PDBQ_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("PDBQ_TEST_DATABASE_URL not set; run `make test-e2e`")
	}
	dir := t.TempDir()
	for name, q := range map[string]string{
		"users.graphql":  `{ allUsers(first: 5) { nodes { id email } } }`,
		"user.graphql":   `query One($id: Int!) { userById(id: $id) { id email } }`,
		"user.json":      `{"id": 1}`,
		"counts.graphql": `{ allUsers { totalCount } allPosts { totalCount } }`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(q), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ops, err := pdbq.LoadWorkload(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	cfg.Database.URL = url
	cfg.ConnectionIdentity()
	app := pdbq.New(cfg)
	defer app.Close()
	ctx := context.Background()
	opts := pdbq.MeasureOptions{Ops: ops, Concurrency: 8, MaxConns: 6, RunTime: 150 * time.Millisecond,
		Warmup: 50 * time.Millisecond, Rounds: 2, MaxTime: time.Minute}
	r, err := app.TuneMeasure(ctx, pdbq.TuneOptions{Goal: tune.Throughput, DBCPUs: 2}, opts)
	if err != nil {
		t.Fatal(err)
	}
	runs, _ := r.Measurements.([]*pdbq.Measurement)
	if len(runs) < 2 || r.PoolBasis != tune.Measured {
		t.Fatalf("runs = %d, pool basis %s", len(runs), r.PoolBasis)
	}
	chosen := 0
	for _, run := range runs {
		if len(run.RPS) != 2 || run.Errors > 0 || run.MaxConns < 2 || run.MaxConns > 6 {
			t.Errorf("run %+v", run)
		}
		if run.Chosen {
			chosen++
		}
	}
	if chosen != 1 {
		t.Errorf("%d settings chosen", chosen)
	}
	var fields bool
	for _, s := range r.Suggestions {
		if s.Name == "database.max_conns" && (s.Basis != tune.Measured || s.Suggested != strconv.Itoa(r.Pool)) {
			t.Errorf("max_conns suggestion %+v, pool %d", s, r.Pool)
		}
		fields = fields || s.Name == "transactions.parallel_fields" && s.Basis == tune.Measured
	}
	if !fields {
		t.Error("parallel_fields was not measured although an operation has two root fields")
	}

	opts.MaxConns, opts.Concurrency = 2, 0
	r, err = app.TuneMeasure(ctx, pdbq.TuneOptions{Goal: tune.Throughput, DBCPUs: 8}, opts)
	if err != nil {
		t.Fatal(err)
	}
	if r.PoolBasis == tune.Measured || r.Pool != 16 || len(r.Warnings) == 0 || !strings.Contains(strings.Join(r.Warnings, "\n"), "only max_conns 2 was measured (limited by --max-conns)") {
		t.Errorf("one pool size: pool %d [%s], warnings %q", r.Pool, r.PoolBasis, r.Warnings)
	}
	for _, s := range r.Suggestions {
		if s.Name == "database.max_conns" && (s.Suggested != "16" || s.Basis == tune.Measured) {
			t.Errorf("max_conns suggestion %+v, want the estimate of 16", s)
		}
	}

	opts.MaxConns = 0
	opts.Rounds = 1
	r, err = app.TuneMeasure(ctx, pdbq.TuneOptions{Goal: tune.Throughput, DBCPUs: 2}, opts)
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if err := r.WriteText(&b, ""); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"pool sizes from 2 up to 6 (limited by --max-conns)", "32 clients in this process", "pdbq_db_pool_empty_acquire_wait_seconds_total"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("defaults: text lacks %q:\n%s", want, b.String())
		}
	}

	opts.Ops = []pdbq.WorkloadOp{{Name: "broken", Query: `{ allUsers { nodes { nope } } }`}}
	if _, err := app.TuneMeasure(ctx, pdbq.TuneOptions{}, opts); err == nil || !strings.Contains(err.Error(), "broken:") {
		t.Errorf("failing operation: %v", err)
	}
}
