package pdbq

import (
	"testing"

	"github.com/suprbdev/pdbcore/tune"

	"github.com/suprbdev/pdbq/internal/config"
)

func TestSuggestPDBQ(t *testing.T) {
	for _, tc := range []struct {
		name        string
		goal        tune.Goal
		pool        int
		isolation   string
		incremental bool
		parallel    string
		responses   string
		warn        bool
	}{
		{"balanced, large pool", tune.Balanced, 16, "read_committed", true, "2", "4", false},
		{"balanced, small pool", tune.Balanced, 4, "read_committed", false, "1", "", false},
		{"balanced, repeatable read", tune.Balanced, 16, "repeatable_read", false, "1", "", false},
		{"throughput", tune.Throughput, 64, "read_committed", true, "1", "16", false},
		{"latency", tune.Latency, 12, "read_committed", false, "3", "", false},
		{"latency, capped", tune.Latency, 40, "repeatable_read", false, "4", "", false},
		{"small", tune.Small, 2, "read_committed", true, "1", "1", false},
		{"pool of one with incremental", tune.Throughput, 1, "read_committed", true, "1", "1", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.DefaultConfig()
			cfg.TX.Isolation = tc.isolation
			cfg.Incremental.Enabled = tc.incremental
			r := &tune.Report{Goal: tc.goal, Pool: tc.pool, PoolBasis: tune.Given}
			suggestPDBQ(r, cfg)
			got := map[string]string{}
			for _, s := range r.Suggestions {
				got[s.Name] = s.Suggested
				if s.Basis != tune.Given || s.Reason == "" {
					t.Errorf("%s: basis %s, reason %q", s.Name, s.Basis, s.Reason)
				}
			}
			if got["transactions.parallel_fields"] != tc.parallel {
				t.Errorf("parallel_fields = %q, want %q", got["transactions.parallel_fields"], tc.parallel)
			}
			if got["incremental.max_responses"] != tc.responses {
				t.Errorf("incremental.max_responses = %q, want %q", got["incremental.max_responses"], tc.responses)
			}
			if (len(r.Warnings) > 0) != tc.warn {
				t.Errorf("warnings = %q", r.Warnings)
			}
		})
	}
}
