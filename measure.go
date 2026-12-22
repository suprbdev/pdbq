package pdbq

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/parser"

	"github.com/suprbdev/pdbcore/cache"
	"github.com/suprbdev/pdbcore/tune"

	"github.com/suprbdev/pdbq/internal/config"
	"github.com/suprbdev/pdbq/internal/exec"
)

// WorkloadOp is one query operation of a measured workload.
type WorkloadOp struct {
	// Name identifies the operation in errors: its file, or its hash in a
	// persisted query file.
	Name      string
	Query     string
	Variables map[string]any
	// RootFields counts the selections at the root of the operation.
	RootFields int
}

// LoadWorkload reads the operations to measure from path:
//
//   - a directory: every *.graphql file holds one query operation, with its
//     variables, if any, as a JSON object in the .json file of the same name;
//   - a *.graphql file: one query operation, variables as above;
//   - a JSON persisted query file (persisted_queries.path format, hash to
//     document), with the variables, if any, in a JSON object mapping the
//     same hashes to variables, in the file of the same name ending in
//     .variables.json.
//
// A mutation or subscription is an error: only queries are measured.
func LoadWorkload(path string) ([]WorkloadOp, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	var ops []WorkloadOp
	switch {
	case info.IsDir():
		files, err := filepath.Glob(filepath.Join(path, "*.graphql"))
		if err != nil {
			return nil, err
		}
		sort.Strings(files)
		for _, f := range files {
			op, err := loadGraphQLFile(f)
			if err != nil {
				return nil, err
			}
			ops = append(ops, op)
		}
	case strings.HasSuffix(path, ".json"):
		if ops, err = loadPersistedFile(path); err != nil {
			return nil, err
		}
	default:
		op, err := loadGraphQLFile(path)
		if err != nil {
			return nil, err
		}
		ops = append(ops, op)
	}
	if len(ops) == 0 {
		return nil, fmt.Errorf("%s: no operations (want *.graphql files or a persisted query file)", path)
	}
	return ops, nil
}

func loadGraphQLFile(path string) (WorkloadOp, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return WorkloadOp{}, err
	}
	op := WorkloadOp{Name: path, Query: string(b)}
	vpath := strings.TrimSuffix(path, ".graphql") + ".json"
	if vb, err := os.ReadFile(vpath); err == nil {
		if err := json.Unmarshal(vb, &op.Variables); err != nil {
			return op, fmt.Errorf("%s: %w", vpath, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return op, err
	}
	return op, checkQuery(&op)
}

func loadPersistedFile(path string) ([]WorkloadOp, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var docs map[string]string
	if err := json.Unmarshal(b, &docs); err != nil {
		return nil, fmt.Errorf("%s: want a JSON object mapping hashes to documents: %w", path, err)
	}
	vars := map[string]map[string]any{}
	vpath := strings.TrimSuffix(path, ".json") + ".variables.json"
	if vb, err := os.ReadFile(vpath); err == nil {
		if err := json.Unmarshal(vb, &vars); err != nil {
			return nil, fmt.Errorf("%s: want a JSON object mapping hashes to variables: %w", vpath, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for h := range vars {
		if _, ok := docs[h]; !ok {
			return nil, fmt.Errorf("%s: %s is not in %s", vpath, h, path)
		}
	}
	hashes := make([]string, 0, len(docs))
	for h := range docs {
		hashes = append(hashes, h)
	}
	sort.Strings(hashes)
	ops := make([]WorkloadOp, 0, len(hashes))
	for _, h := range hashes {
		op := WorkloadOp{Name: path + ": " + h, Query: docs[h], Variables: vars[h]}
		if err := checkQuery(&op); err != nil {
			return nil, err
		}
		ops = append(ops, op)
	}
	return ops, nil
}

// checkQuery parses op and requires one query operation, recording its root
// field count.
func checkQuery(op *WorkloadOp) error {
	doc, err := parser.ParseQuery(&ast.Source{Name: op.Name, Input: op.Query})
	if err != nil {
		return fmt.Errorf("%s: %w", op.Name, err)
	}
	if len(doc.Operations) != 1 {
		return fmt.Errorf("%s: want one operation, found %d", op.Name, len(doc.Operations))
	}
	def := doc.Operations[0]
	if def.Operation != ast.Query {
		return fmt.Errorf("%s: a %s; --measure runs queries only", op.Name, def.Operation)
	}
	op.RootFields = len(def.SelectionSet)
	return nil
}

// MeasureOptions bound a measurement. Zero values take the defaults given.
type MeasureOptions struct {
	Ops []WorkloadOp
	// Role and Claims are the identity the operations run under, as with
	// ExecRequest; "" is the connection role.
	Role   string
	Claims map[string]any
	// Concurrency is the number of clients sending operations. 0 is twice
	// the largest pool tried, at least 32 and at most 256; for tune.Latency
	// it is at most 4.
	Concurrency int
	// MaxConns is the largest pool tried. 0 is 1.5 times the estimated pool
	// size. It is lowered to what the database has room for, and to
	// Concurrency, as a pool larger than the clients cannot be busy.
	MaxConns int
	// RunTime is the measured time of each run (default 3s), after Warmup
	// (default 1s).
	RunTime time.Duration
	Warmup  time.Duration
	// Rounds is the number of times each setting runs (default 3).
	Rounds int
	// MaxTime bounds the whole measurement (default 5m); what was measured
	// by then is reported.
	MaxTime time.Duration
	// Progress, when set, receives a line per run.
	Progress io.Writer
}

const (
	// minClients and maxClients bound the default number of clients.
	minClients, maxClients = 32, 256
	// latencyClients is the most clients measuring for tune.Latency.
	latencyClients = 4
)

// limits fills in the defaults of MaxConns and Concurrency from the
// estimated pool size and the connections the database has room for, and
// returns the largest pool to try and what limits it.
func (m *MeasureOptions) limits(goal tune.Goal, estimate, room int) (int, string) {
	if m.MaxConns <= 0 {
		m.MaxConns = int(math.Ceil(float64(estimate) * 1.5))
	}
	limit, by := m.MaxConns, "--max-conns"
	if room < limit {
		limit, by = room, "the database's room"
	}
	if m.Concurrency <= 0 {
		m.Concurrency = min(maxClients, max(minClients, 2*limit))
	}
	if goal == tune.Latency {
		m.Concurrency = min(m.Concurrency, latencyClients)
	}
	if m.Concurrency < limit {
		limit, by = m.Concurrency, "the number of clients"
	}
	return limit, by
}

func (m *MeasureOptions) defaults() {
	if m.RunTime <= 0 {
		m.RunTime = 3 * time.Second
	}
	if m.Warmup <= 0 {
		m.Warmup = time.Second
	}
	if m.Rounds <= 0 {
		m.Rounds = 3
	}
	if m.MaxTime <= 0 {
		m.MaxTime = 5 * time.Minute
	}
}

// Measurement is the result of the runs of one setting.
type Measurement struct {
	MaxConns       int `json:"max_conns"`
	ParallelFields int `json:"parallel_fields"`
	// RPS, P50 and P99 hold one value per round: completed operations per
	// second and latency percentiles in milliseconds.
	RPS      []float64 `json:"rps"`
	P50      []float64 `json:"p50_ms"`
	P99      []float64 `json:"p99_ms"`
	Requests int       `json:"requests"`
	Errors   int       `json:"errors"`
	Chosen   bool      `json:"chosen,omitempty"`
}

func (m *Measurement) medianRPS() float64 { return median(m.RPS) }
func (m *Measurement) spreadRPS() float64 { return slices.Max(m.RPS) - slices.Min(m.RPS) }
func (m *Measurement) medianP99() float64 { return median(m.P99) }
func (m *Measurement) failing() bool      { return m.Errors*100 > m.Requests }

// gainThreshold is the throughput gain below which a larger setting is not
// tried.
const gainThreshold = 1.05

// TuneMeasure is [App.Tune] followed by a measurement: it runs m.Ops in this
// process at rising pool sizes and, for operations with several root fields,
// at a few transactions.parallel_fields values, in read-only transactions on
// pools of their own, and suggests the settings that serve the goal best. It
// stops raising a setting once throughput gains less than 5% or p99 gets
// 50% worse, then repeats every setting tried for m.Rounds rounds in
// alternating order. A first run at the smallest pool size warms up the
// process and the database and is not counted.
//
// It puts load on the database: never run it against production. It
// returns an error when the database cannot be read or has no room for a
// pool of two, and when an operation fails before the measurement starts.
func (a *App) TuneMeasure(ctx context.Context, o TuneOptions, m MeasureOptions) (*tune.Report, error) {
	r := a.Tune(ctx, o)
	if r.Server == nil {
		return r, errors.New("measure: the database could not be read")
	}
	m.defaults()
	estimate := r.Pool
	budget, why := tune.ConnectionBudget(r.Server.Limits)
	if budget-1 < 2 {
		return r, fmt.Errorf("measure: the database has room for %d connection(s) (%s)", budget, why)
	}
	limit, limitBy := m.limits(r.Goal, estimate, budget-1)
	if limit < 2 {
		return r, fmt.Errorf("measure: pools of at most %d connection(s) can be tried (%s); raise it", limit, limitBy)
	}
	if w := m.Progress; w != nil {
		_, _ = fmt.Fprintf(w, "pdbq tune --measure puts load on the database: pools of up to %d connections, %s,\n"+
			"for up to %s. Do not run it against production. Ctrl-C stops it.\n", limit, plural(m.Concurrency, "client"), m.MaxTime)
	}
	cat, err := a.LoadCatalog(ctx)
	if err != nil {
		return r, err
	}
	dir, err := os.MkdirTemp("", "pdbq-tune-")
	if err != nil {
		return r, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	cachePath := filepath.Join(dir, "schema.cache")
	if err := cache.Save(cachePath, cat, cache.Writer{Product: "pdbq"}); err != nil {
		return r, err
	}
	ms := &measurer{app: a, opts: m, cachePath: cachePath, deadline: time.Now().Add(m.MaxTime)}
	if err := ms.check(ctx); err != nil {
		return r, err
	}

	maxFields := 0
	for _, op := range m.Ops {
		maxFields = max(maxFields, op.RootFields)
	}
	var runs []*Measurement
	stopped := ""
	try := func(conns, fields int) (*Measurement, bool) {
		if reason := ms.stop(ctx); reason != "" {
			stopped = reason
			return nil, false
		}
		run, err := ms.run(ctx, conns, fields)
		if err != nil {
			stopped = err.Error()
			return nil, false
		}
		runs = append(runs, run)
		return run, true
	}

	start := max(2, min(limit, estimate/2))
	progress := ms.opts.Progress
	if progress != nil {
		_, _ = fmt.Fprintf(progress, "warming up at max_conns %d\n", start)
	}
	ms.opts.Progress = nil
	_, err = ms.run(ctx, start, 1)
	ms.opts.Progress = progress
	if err != nil {
		return r, err
	}
	var best *Measurement
	reachedLimit := false
	for conns := start; ; conns = min(limit, max(conns+1, int(math.Ceil(float64(conns)*1.5)))) {
		run, ok := try(conns, 1)
		if !ok {
			break
		}
		if best != nil && (run.RPS[0] < best.RPS[0]*gainThreshold || run.P99[0] > best.P99[0]*1.5) {
			break
		}
		if best == nil || run.RPS[0] > best.RPS[0] {
			best = run
		}
		if conns >= limit {
			reachedLimit = true
			break
		}
	}
	if pick := choose(runs, r.Goal); pick != nil && maxFields >= 2 && stopped == "" {
		prev := pick
		for _, fields := range []int{2, 4} {
			if fields > maxFields || fields > pick.MaxConns {
				break
			}
			run, ok := try(pick.MaxConns, fields)
			if !ok || run.RPS[0] < prev.RPS[0]*gainThreshold && run.P99[0] >= prev.P99[0] {
				break
			}
			prev = run
		}
	}
	for round := 1; round < m.Rounds && stopped == ""; round++ {
		order := slices.Clone(runs)
		if round%2 == 1 {
			slices.Reverse(order)
		}
		for _, run := range order {
			if reason := ms.stop(ctx); reason != "" {
				stopped = reason
				break
			}
			if err := ms.again(ctx, run); err != nil {
				stopped = err.Error()
				break
			}
		}
	}
	pick := choose(runs, r.Goal)
	if pick == nil {
		return r, fmt.Errorf("measure: no setting ran without errors%s", stoppedSuffix(stopped))
	}
	pick.Chosen = true
	largest, sizes := 0, map[int]bool{}
	for _, run := range runs {
		largest = max(largest, run.MaxConns)
		sizes[run.MaxConns] = true
	}
	keep := ""
	switch {
	case len(sizes) == 1:
		keep = fmt.Sprintf("only max_conns %d was measured (limited by %s)", largest, limitBy)
	case pick.MaxConns == largest && reachedLimit && limitBy != "the database's room" && largest < estimate:
		keep = fmt.Sprintf("the largest pool measured, %d, was the best, and %s kept the search below the estimate of %d", largest, limitBy, estimate)
	}
	switch {
	case keep != "":
		r.Warn("%s: the suggested pool size stays the estimate; raise %s to measure larger pools", keep, raiseFlag(limitBy))
	case pick.MaxConns == largest && reachedLimit && limitBy != "the database's room":
		r.Warn("the largest pool measured, %d, was the best: larger pools may do better; raise %s to measure them", largest, raiseFlag(limitBy))
	}
	a.applyMeasurement(r, pick, maxFields >= 2, keep == "")
	r.Measurements = runs
	r.Sections = append(r.Sections, measuredSection(runs, m, r.Goal, start, limit, limitBy))
	if sizes, err := a.tableSizes(ctx); err == nil {
		r.Sections = append(r.Sections, tune.Section{Title: "Largest tables", Lines: sizes.lines()})
		switch n, known := sizes.largest(); {
		case !known:
			r.Warn("the tables were never analyzed, so their sizes are unknown: run ANALYZE, and measure on a database the size of production")
		case n < smallDatabaseRows:
			r.Warn("the largest table has about %d rows: measurements on a small database overstate what a pool does in production", n)
		}
	}
	if stopped != "" {
		r.Warn("the measurement stopped early (%s); the suggestion rests on what ran", stopped)
	}
	for _, run := range runs {
		if run.Errors > 0 {
			r.Warn("max_conns %d, parallel_fields %d: %d of %d operations failed", run.MaxConns, run.ParallelFields, run.Errors, run.Requests)
		}
	}
	return r, nil
}

// raiseFlag names the flag that lifts a limit described by limitBy.
func raiseFlag(limitBy string) string {
	if limitBy == "the number of clients" {
		return "--concurrency"
	}
	return "--max-conns"
}

func stoppedSuffix(s string) string {
	if s == "" {
		return ""
	}
	return " (" + s + ")"
}

// choose returns the measurement that serves goal best among those without
// failures. The best is the one with the best worst round: the highest
// lowest throughput, or for latency the lowest highest p99. choose returns
// the smallest setting that the rounds cannot tell from it, whose range of
// rounds overlaps the best's, or for balanced and small whose median
// throughput is within 5% or 10% of the best's.
func choose(runs []*Measurement, goal tune.Goal) *Measurement {
	var ok []*Measurement
	for _, run := range runs {
		if !run.failing() {
			ok = append(ok, run)
		}
	}
	if len(ok) == 0 {
		return nil
	}
	slices.SortStableFunc(ok, func(a, b *Measurement) int {
		if a.MaxConns != b.MaxConns {
			return a.MaxConns - b.MaxConns
		}
		return a.ParallelFields - b.ParallelFields
	})
	if goal == tune.Latency {
		best := slices.MinFunc(ok, func(a, b *Measurement) int { return cmpFloat(slices.Max(a.P99), slices.Max(b.P99)) })
		for _, run := range ok {
			if slices.Min(run.P99) <= slices.Max(best.P99) {
				return run
			}
		}
		return best
	}
	best := slices.MaxFunc(ok, func(a, b *Measurement) int { return cmpFloat(slices.Min(a.RPS), slices.Min(b.RPS)) })
	near := map[tune.Goal]float64{tune.Balanced: 0.95, tune.Small: 0.90}[goal]
	for _, run := range ok {
		if slices.Max(run.RPS) >= slices.Min(best.RPS) || near > 0 && run.medianRPS() >= best.medianRPS()*near {
			return run
		}
	}
	return best
}

func cmpFloat(a, b float64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// applyMeasurement replaces the estimated pool size, when poolMeasured, and
// parallel_fields suggestions of r with the measured ones, and derives the
// other settings of pdbq from the pool size again.
func (a *App) applyMeasurement(r *tune.Report, pick *Measurement, fieldsMeasured, poolMeasured bool) {
	if poolMeasured {
		a.applyPool(r, pick)
	}
	r.Suggestions = slices.DeleteFunc(r.Suggestions, func(s tune.Suggestion) bool {
		return s.Name == "transactions.parallel_fields" || s.Name == "incremental.max_responses"
	})
	suggestPDBQ(r, a.Config)
	if fieldsMeasured {
		r.Replace(tune.Suggestion{Name: "transactions.parallel_fields", Kind: tune.Config, Basis: tune.Measured,
			Current: strconv.Itoa(a.Config.TX.ParallelFields), Suggested: strconv.Itoa(pick.ParallelFields),
			Reason: "Best for " + string(r.Goal) + " among the measured values (see Measured)."})
	}
}

// applyPool replaces the estimated pool size of r with pick's.
func (a *App) applyPool(r *tune.Report, pick *Measurement) {
	r.Pool, r.PoolBasis = pick.MaxConns, tune.Measured
	pool := tune.Suggestion{Name: "database.max_conns", Kind: tune.Config, Basis: tune.Measured,
		Suggested: strconv.Itoa(pick.MaxConns),
		Reason:    fmt.Sprintf("Best for %s among the measured pool sizes (see Measured): %.0f operations/s, p99 %.1f ms.", r.Goal, pick.medianRPS(), pick.medianP99())}
	for _, s := range r.Suggestions {
		if s.Name == pool.Name {
			pool.Current, pool.From = s.Current, s.From
		}
	}
	r.Replace(pool)
}

func measuredSection(runs []*Measurement, m MeasureOptions, goal tune.Goal, start, limit int, limitBy string) tune.Section {
	lines := []string{
		fmt.Sprintf("pool sizes from %d up to %d (limited by %s), stopping once a larger one gains", start, limit, limitBy),
		"less than 5% or p99 gets 50% worse;",
		fmt.Sprintf("%s in this process, sharing its CPU with pdbq; %s per run after %s of warm-up;",
			plural(m.Concurrency, "client"), m.RunTime, m.Warmup),
		fmt.Sprintf("medians of up to %d rounds in alternating order; read-only transactions. A difference", m.Rounds),
		"smaller than the spread (max - min over the rounds) is noise.",
		"",
		"  max_conns  parallel_fields   ops/s  spread    p50 ms    p99 ms  errors",
	}
	for _, run := range runs {
		mark := " "
		if run.Chosen {
			mark = "*"
		}
		spread := "-"
		if len(run.RPS) > 1 {
			spread = fmt.Sprintf("±%.0f%%", run.spreadRPS()/2/run.medianRPS()*100)
		}
		lines = append(lines, fmt.Sprintf("%s %9d  %15d  %6.0f  %6s  %8.1f  %8.1f  %6d",
			mark, run.MaxConns, run.ParallelFields, run.medianRPS(), spread, median(run.P50), run.medianP99(), run.Errors))
	}
	lines = append(lines, "", "* chosen for "+string(goal))
	return tune.Section{Title: "Measured", Lines: lines}
}

// smallDatabaseRows is the row count of the largest table below which the
// measurement warns that the database is too small to tell.
const smallDatabaseRows = 10000

type tableSizes []struct {
	name string
	rows int64
}

// largest returns the row estimate of the largest table, and false when no
// table was analyzed.
func (t tableSizes) largest() (int64, bool) {
	n := int64(-1)
	for _, s := range t {
		n = max(n, s.rows)
	}
	return n, n >= 0
}

func (t tableSizes) lines() []string {
	if len(t) == 0 {
		return []string{"none in the exposed schemas"}
	}
	out := make([]string, len(t))
	for i, s := range t {
		rows := strconv.FormatInt(s.rows, 10) + " rows (estimate)"
		if s.rows < 0 {
			rows = "never analyzed"
		}
		out[i] = fmt.Sprintf("%-40s %s", s.name, rows)
	}
	return out
}

// tableSizes returns the five largest tables of the exposed schemas by the
// planner's row estimate.
func (a *App) tableSizes(ctx context.Context) (tableSizes, error) {
	rows, err := a.pool.Query(ctx, `SELECT n.nspname || '.' || c.relname, c.reltuples::bigint
		FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = ANY($1) AND c.relkind IN ('r', 'p', 'm') AND NOT c.relispartition
			AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_depend d
				WHERE d.classid = 'pg_catalog.pg_class'::regclass AND d.objid = c.oid AND d.deptype = 'e')
		ORDER BY c.reltuples DESC LIMIT 5`, a.Config.Schema.Schemas)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out tableSizes
	for rows.Next() {
		var s struct {
			name string
			rows int64
		}
		if err := rows.Scan(&s.name, &s.rows); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func plural(n int, noun string) string {
	if n != 1 {
		noun += "s"
	}
	return strconv.Itoa(n) + " " + noun
}

func median(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	s := slices.Clone(v)
	slices.Sort(s)
	if len(s)%2 == 1 {
		return s[len(s)/2]
	}
	return (s[len(s)/2-1] + s[len(s)/2]) / 2
}

// measurer runs the workload on pools of its own.
type measurer struct {
	app       *App
	opts      MeasureOptions
	cachePath string
	deadline  time.Time
}

// stop returns why no further run may start, or "".
func (ms *measurer) stop(ctx context.Context) string {
	if ctx.Err() != nil {
		return "interrupted"
	}
	if time.Now().Add(ms.opts.Warmup + ms.opts.RunTime + 2*time.Second).After(ms.deadline) {
		return "time limit of " + ms.opts.MaxTime.String() + " reached"
	}
	return ""
}

// config returns the configuration of a measuring app: a pool of conns
// connections in read-only mode, booting from the saved catalog.
func (ms *measurer) config(conns, fields int) config.Config {
	cfg := ms.app.Config
	cfg.Database.URL = withRuntimeParam(cfg.Database.URL, "default_transaction_read_only", "on")
	cfg.Database.MaxConns = int32(conns)
	cfg.TX.ParallelFields = fields
	cfg.Schema.CachePath = ms.cachePath
	cfg.Watch.Enabled = false
	cfg.Metrics.Enabled = false
	return cfg
}

// executor opens an app for conns and fields and returns its executor.
func (ms *measurer) executor(ctx context.Context, conns, fields int) (*App, *exec.Executor, error) {
	app := New(ms.config(conns, fields), WithLogger(slog.New(slog.DiscardHandler)), func(a *App) { a.Registry = ms.app.Registry })
	cat, err := app.LoadCatalog(ctx)
	if err == nil {
		err = app.Connect(ctx)
	}
	if err != nil {
		app.Close()
		return nil, nil, err
	}
	built, err := app.BuildSchema(ctx, cat)
	if err != nil {
		app.Close()
		return nil, nil, err
	}
	return app, app.Executor(built), nil
}

// check runs every operation once and fails on the first error.
func (ms *measurer) check(ctx context.Context) error {
	app, ex, err := ms.executor(ctx, 2, 1)
	if err != nil {
		return err
	}
	defer app.Close()
	for _, op := range ms.opts.Ops {
		res := ex.Execute(ctx, ms.request(op))
		if len(res.Errors) > 0 {
			return fmt.Errorf("%s: %s", op.Name, res.Errors[0].Message)
		}
	}
	return nil
}

func (ms *measurer) request(op WorkloadOp) exec.Request {
	return exec.Request{Query: op.Query, Variables: op.Variables, Role: ms.opts.Role, Claims: ms.opts.Claims}
}

func (ms *measurer) run(ctx context.Context, conns, fields int) (*Measurement, error) {
	run := &Measurement{MaxConns: conns, ParallelFields: fields}
	return run, ms.again(ctx, run)
}

// again measures run's setting once more and appends the round to it.
func (ms *measurer) again(ctx context.Context, run *Measurement) error {
	app, ex, err := ms.executor(ctx, run.MaxConns, run.ParallelFields)
	if err != nil {
		return err
	}
	defer app.Close()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	begin := time.Now().Add(ms.opts.Warmup)
	end := begin.Add(ms.opts.RunTime)
	var mu sync.Mutex
	var lat []float64
	errs := 0
	var wg sync.WaitGroup
	for w := range ms.opts.Concurrency {
		wg.Go(func() {
			var mine []float64
			bad := 0
			for i := w; ctx.Err() == nil; i++ {
				t0 := time.Now()
				if !t0.Before(end) {
					break
				}
				res := ex.Execute(ctx, ms.request(ms.opts.Ops[i%len(ms.opts.Ops)]))
				t1 := time.Now()
				if t0.Before(begin) || t1.After(end) {
					continue
				}
				mine = append(mine, float64(t1.Sub(t0).Microseconds())/1000)
				if len(res.Errors) > 0 {
					bad++
				}
			}
			mu.Lock()
			lat = append(lat, mine...)
			errs += bad
			mu.Unlock()
		})
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return errors.New("interrupted")
	}
	slices.Sort(lat)
	run.RPS = append(run.RPS, float64(len(lat))/ms.opts.RunTime.Seconds())
	run.P50 = append(run.P50, percentile(lat, 0.50))
	run.P99 = append(run.P99, percentile(lat, 0.99))
	run.Requests += len(lat)
	run.Errors += errs
	if w := ms.opts.Progress; w != nil {
		_, _ = fmt.Fprintf(w, "max_conns %d, parallel_fields %d: %.0f operations/s, p50 %.1f ms, p99 %.1f ms, %d errors\n",
			run.MaxConns, run.ParallelFields, run.RPS[len(run.RPS)-1], run.P50[len(run.P50)-1], run.P99[len(run.P99)-1], errs)
	}
	return nil
}

// percentile returns the q quantile of the sorted values s.
func percentile(s []float64, q float64) float64 {
	if len(s) == 0 {
		return 0
	}
	return s[min(len(s)-1, int(math.Ceil(q*float64(len(s))))-1)]
}

// withRuntimeParam adds a runtime parameter to a PostgreSQL URL or keyword
// connection string.
func withRuntimeParam(dsn, key, value string) string {
	if u, err := url.Parse(dsn); err == nil && (u.Scheme == "postgres" || u.Scheme == "postgresql") {
		q := u.Query()
		q.Set(key, value)
		u.RawQuery = q.Encode()
		return u.String()
	}
	return dsn + " " + key + "=" + value
}
