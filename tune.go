package pdbq

import (
	"context"
	"strconv"
	"time"

	"github.com/suprbdev/pdbcore/tune"

	"github.com/suprbdev/pdbq/internal/config"
)

// TuneOptions are the inputs of [App.Tune] that cannot be detected.
type TuneOptions struct {
	// Goal is what the suggestions aim for; "" is tune.Balanced.
	Goal tune.Goal
	// DBCPUs is the database server's CPU count, 0 when unknown.
	DBCPUs int
	// Replicas is the number of pdbq instances sharing the database, 0 when
	// unknown.
	Replicas int
}

// Tune suggests values for the settings that depend on where pdbq runs and
// what it is for: database.max_conns, transactions.parallel_fields,
// incremental.max_responses, GOMAXPROCS, GOGC, GOMEMLIMIT and jit. It reads
// the cgroup limits and environment of the current process, so call it in
// the process or container that serves, and the database's connection limits
// and settings over one connection of the pool. When the database cannot be
// read, the report says so and the suggestions rest on the rest.
//
// Tune changes nothing, neither in the process nor in the database.
func (a *App) Tune(ctx context.Context, o TuneOptions) *tune.Report {
	in := tune.Input{
		Goal:             o.Goal,
		Host:             tune.DetectHost(),
		DBCPUs:           o.DBCPUs,
		Replicas:         o.Replicas,
		MaxConns:         int(a.Config.Database.MaxConns),
		MetricsNamespace: "pdbq",
	}
	var readErr error
	if readErr = a.Connect(ctx); readErr == nil {
		timeout := a.Config.Database.ConnectTimeout
		if timeout <= 0 {
			timeout = 10 * time.Second
		}
		dctx, cancel := context.WithTimeout(ctx, timeout)
		s, err := tune.DetectServer(dctx, a.pool)
		cancel()
		if readErr = err; err == nil {
			in.Server = &s
		}
	}
	r := tune.Suggest(in)
	if readErr != nil {
		r.Warn("the database could not be read (%v): its connection limits and jit are not taken into account", readErr)
	}
	suggestPDBQ(r, a.Config)
	return r
}

// suggestPDBQ adds the settings of pdbq that follow from the suggested pool
// size and the goal.
func suggestPDBQ(r *tune.Report, cfg config.Config) {
	pool := r.Pool
	pf := tune.Suggestion{Name: "transactions.parallel_fields", Kind: tune.Config,
		Current: strconv.Itoa(cfg.TX.ParallelFields), Basis: r.PoolBasis}
	want := 1
	switch {
	case r.Goal == tune.Throughput:
		pf.Reason = "Parallel fields shorten single requests but do the same work on more connections, which a busy server does not have."
	case r.Goal == tune.Small:
		pf.Reason = "One connection per request keeps the pool small."
	case r.Goal == tune.Latency:
		want = min(4, max(1, pool/4))
		pf.Reason = "Root fields run at the same time on free connections, up to a quarter of the pool and at most 4."
		if cfg.TX.Isolation == "repeatable_read" {
			pf.Reason += " At repeatable_read they share a snapshot, which costs round trips: operations with only fast fields get slower."
		}
	case cfg.TX.Isolation == "repeatable_read":
		pf.Reason = "At repeatable_read parallel fields share a snapshot, which costs round trips; leave them for the latency goal."
	case pool >= 8:
		want = 2
		pf.Reason = "Two root fields at a time, only while the pool has free connections."
	default:
		pf.Reason = "The pool is too small to lend connections to single requests."
	}
	pf.Suggested = strconv.Itoa(want)
	r.Add(pf)

	if !cfg.Incremental.Enabled {
		return
	}
	in := tune.Suggestion{Name: "incremental.max_responses", Kind: tune.Config,
		Current: strconv.Itoa(cfg.Incremental.MaxResponses), Basis: r.PoolBasis}
	if r.Goal == tune.Small {
		in.Suggested = "1"
		in.Reason = "One incremental response at a time holds one connection."
	} else {
		in.Suggested = strconv.Itoa(max(1, pool/4))
		in.Reason = "Each incremental response holds a connection until its last payload; a quarter of the pool leaves the rest to other requests."
	}
	if pool < 2 {
		r.Warn("incremental delivery needs database.max_conns of 2 or more, as incremental.max_responses must stay below it")
	}
	r.Add(in)
}
