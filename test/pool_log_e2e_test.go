package e2e

import (
	"context"
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/suprbdev/pdbq"
	"github.com/suprbdev/pdbq/internal/config"
)

// TestPoolLimitsLogged: starting the server logs the pool size next to the
// server's max_connections and warns when the pool exceeds it.
func TestPoolLimitsLogged(t *testing.T) {
	url := os.Getenv("PDBQ_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("PDBQ_TEST_DATABASE_URL not set; run `make test-e2e`")
	}
	for _, tc := range []struct {
		maxConns int32
		warn     bool
	}{{4, false}, {100000, true}} {
		cfg := config.DefaultConfig()
		cfg.Database.URL = url
		cfg.Database.MaxConns = tc.maxConns
		cfg.ConnectionIdentity()
		if err := cfg.Validate(); err != nil {
			t.Fatal(err)
		}
		logs := &lockedBuffer{}
		app := pdbq.New(cfg, pdbq.WithLogger(slog.New(slog.NewTextHandler(logs, nil))))
		if _, err := app.Handler(context.Background()); err != nil {
			t.Fatal(err)
		}
		app.Close()
		out := logs.String()
		if !strings.Contains(out, `msg="database pool" max_conns=`) || !strings.Contains(out, "server_max_connections=") {
			t.Errorf("max_conns %d: no pool line in\n%s", tc.maxConns, out)
		}
		if got := strings.Contains(out, "level=WARN msg=\"database.max_conns (100000) is above the"); got != tc.warn {
			t.Errorf("max_conns %d: warning logged = %v, want %v\n%s", tc.maxConns, got, tc.warn, out)
		}
	}
}
