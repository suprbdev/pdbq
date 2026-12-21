package e2e

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"

	"github.com/suprbdev/pdbcore/tune"

	"github.com/suprbdev/pdbq"
	"github.com/suprbdev/pdbq/internal/config"
)

// TestTune: App.Tune reads the database's limits and settings, sizes the pool
// from the given CPUs and stays within max_connections.
func TestTune(t *testing.T) {
	url := os.Getenv("PDBQ_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("PDBQ_TEST_DATABASE_URL not set; run `make test-e2e`")
	}
	cfg := config.DefaultConfig()
	cfg.Database.URL = url
	cfg.ConnectionIdentity()
	app := pdbq.New(cfg)
	defer app.Close()
	ctx := context.Background()
	var maxConns int
	if err := app.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	if err := app.Pool().QueryRow(ctx, "SELECT current_setting('max_connections')::int").Scan(&maxConns); err != nil {
		t.Fatal(err)
	}
	r := app.Tune(ctx, pdbq.TuneOptions{Goal: tune.Throughput, DBCPUs: 4, Replicas: 1})
	if r.Server == nil || r.Server.Limits.MaxConnections != maxConns || len(r.Warnings) > 0 {
		t.Fatalf("server = %+v, warnings %q", r.Server, r.Warnings)
	}
	got := map[string]string{}
	for _, s := range r.Suggestions {
		got[s.Name] = s.Suggested
	}
	if got["database.max_conns"] != "8" || got["transactions.parallel_fields"] != "1" || got["jit"] != "off" {
		t.Errorf("suggestions = %v", got)
	}
	r = app.Tune(ctx, pdbq.TuneOptions{DBCPUs: 10000, Replicas: 1})
	if n := r.Pool; n >= maxConns || n < 2 {
		t.Errorf("pool for 10000 CPUs = %d, want it within max_connections %d", n, maxConns)
	}
	var b bytes.Buffer
	if err := r.WriteText(&b, "pdbq"); err != nil || !strings.Contains(b.String(), "Lowered to fit max_connections") {
		t.Errorf("text (%v):\n%s", err, b.String())
	}

	cfg.Database.URL = "postgres://nobody@127.0.0.1:1/none"
	down := pdbq.New(cfg)
	defer down.Close()
	r = down.Tune(ctx, pdbq.TuneOptions{})
	if r.Server != nil || len(r.Warnings) != 1 || !strings.Contains(r.Warnings[0], "the database could not be read") {
		t.Errorf("unreachable database: server %+v, warnings %q", r.Server, r.Warnings)
	}
}
