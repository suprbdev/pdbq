package exec

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/vektah/gqlparser/v2/ast"

	"github.com/suprbdev/pdbcore/introspect"
	"github.com/suprbdev/pdbcore/pgexec"
	"github.com/suprbdev/pdbq/internal/schema"
)

// helperAcquireTimeout bounds how long a helper of parallelTx waits for its
// connection. Nothing waits for the helper meanwhile.
const helperAcquireTimeout = 5 * time.Second

// mayRunParallel reports whether the root fields of op may run on several
// connections: op is a query of at least two fields that nothing asks to
// keep in one transaction, and calls no volatile function.
func (e *Executor) mayRunParallel(op *Operation, rootFields []*ast.Field) bool {
	if e.Opts.ParallelFields < 2 || e.Pool == nil || op.Type != ast.Query || op.sequential || op.ForceTx || e.Opts.TxPerRequest {
		return false
	}
	n := 0
	for _, f := range rootFields {
		if isIntrospectionField(f.Name) {
			continue
		}
		n++
		if m := e.Built.Meta["Query"][f.Name]; m != nil && m.Kind == schema.KindFunction && m.Function != nil &&
			m.Function.Volatility == introspect.VolatilityVolatile {
			return false
		}
	}
	return n > 1
}

// parallelTx runs the n statements of a query's fields on up to
// Options.ParallelFields connections, each field in a transaction of its own
// under op's identity. It reports false, having written nothing to res, when
// the fields must run as one batch instead (see batchTx): the pool has no
// connection to spare, the isolation level is serializable, or an attempt
// failed outside a field's own statement or asks for a retry.
//
// One connection, the lead, is acquired as for a batch and runs fields until
// none is left. Helpers take fields from the same queue once they get a
// connection; the lead never waits for a helper that has none, so operations
// holding a connection cannot block each other on the pool.
//
// At repeatable read the lead's transaction stays open while the helpers
// run, and they read the snapshot it exported. A serialization failure of a
// field that the lead runs ends that transaction, so the batch then runs
// even with transactions.max_retries at 0.
func (e *Executor) parallelTx(ctx context.Context, op *Operation, fields []txField, n int, res *Result) bool {
	st := e.Pool.Stat()
	workers := min(e.Opts.ParallelFields, n, int(st.MaxConns()-st.AcquiredConns()-st.ConstructingConns()))
	if workers < 2 {
		return false
	}
	iso, err := e.queryIsolation(ctx)
	if err != nil || iso == pgx.Serializable {
		return false
	}

	lead, err := e.Pool.Acquire(ctx)
	if err != nil {
		res.Errors = append(res.Errors, e.gqlError(err, nil))
		return true
	}
	queue := &fieldQueue{}
	for i := range fields {
		if fields[i].stmt != nil {
			queue.fields = append(queue.fields, &fields[i])
		}
	}
	opts, id := e.txOptions(op)
	opts.Isolation, opts.MaxRetries = batchIsolation(iso), 0
	if iso == pgx.RepeatableRead {
		err = e.leadSnapshot(ctx, op, lead, opts, id, queue, workers-1)
		lead.Release()
	} else {
		e.startHelpers(ctx, op, opts, id, queue, workers-1)
		e.runQueue(ctx, op, lead, opts, id, queue)
		lead.Release()
		queue.running.Wait()
	}

	if ctx.Err() == nil && (err != nil || slices.ContainsFunc(fields, e.needsBatch)) {
		for i := range fields {
			if fields[i].stmt != nil {
				fields[i].raw, fields[i].err, fields[i].scanned = nil, nil, false
			}
		}
		return false
	}
	for i := range fields {
		tf := &fields[i]
		if tf.stmt != nil {
			if tf.err == nil && !tf.scanned {
				tf.err = ctx.Err()
			}
			tf.val, tf.err = e.fieldResult(op, tf.field, tf.stmt, tf.raw, tf.err)
			tf.raw = nil
		}
		if tf.err != nil {
			res.Errors = append(res.Errors, e.gqlError(tf.err, tf.field))
			res.Set(tf.field.Alias, json.RawMessage("null"))
			continue
		}
		res.setField(tf.field.Alias, tf.val)
	}
	return true
}

// needsBatch reports whether parallelTx left tf to batchTx: its statement
// never answered (a refused role, a lost connection), or it ended in a
// serialization failure that may be retried.
func (e *Executor) needsBatch(tf txField) bool {
	return tf.stmt != nil &&
		(!tf.scanned || e.Opts.TxRetries > 0 && pgexec.IsSerializationFailure(tf.err))
}

// queryIsolation is the isolation level queries run at: that of
// transactions.isolation, where read committed stands for the server's
// default_transaction_isolation, which is read once.
func (e *Executor) queryIsolation(ctx context.Context) (pgx.TxIsoLevel, error) {
	if batchIsolation(e.Opts.Isolation) != "" {
		return e.Opts.Isolation, nil
	}
	if iso := e.serverIsolation.Load(); iso != nil {
		return *iso, nil
	}
	var iso pgx.TxIsoLevel
	if err := e.Pool.QueryRow(ctx, `SELECT current_setting('default_transaction_isolation')`).Scan(&iso); err != nil {
		return "", err
	}
	if iso == pgx.ReadUncommitted {
		iso = pgx.ReadCommitted
	}
	e.serverIsolation.Store(&iso)
	return iso, nil
}

// leadSnapshot runs the queue at repeatable read: conn's transaction exports
// its snapshot to the helpers and stays open until they are done.
func (e *Executor) leadSnapshot(ctx context.Context, op *Operation, conn pgexec.TxBeginner, opts pgexec.TxOptions, id pgexec.Identity, queue *fieldQueue, helpers int) error {
	return pgexec.RunTx(ctx, conn, opts, id, func(q pgexec.Querier) error {
		if err := lowerStatementTimeout(ctx, q, op); err != nil {
			return err
		}
		hopts := opts
		if err := q.QueryRow(ctx, `SELECT pg_export_snapshot()`).Scan(&hopts.Snapshot); err != nil {
			return err
		}
		defer queue.finish()
		e.startHelpers(ctx, op, hopts, id, queue, helpers)
		for tf := queue.take(); tf != nil; tf = queue.take() {
			err := pgexec.Savepoint(ctx, q, func() error { return tf.scan(q.QueryRow(ctx, tf.stmt.SQL, tf.stmt.Args...)) })
			var rolledBack *pgexec.RolledBackError
			if errors.As(err, &rolledBack) {
				tf.err, err = rolledBack.Err, nil
			} else {
				tf.err = err
			}
			queue.running.Done()
			if err != nil {
				return err
			}
		}
		return nil
	})
}

// startHelpers starts n goroutines that run fields of the queue as soon as
// they get a connection. One that gets it too late finds the queue empty and
// gives it back.
func (e *Executor) startHelpers(ctx context.Context, op *Operation, opts pgexec.TxOptions, id pgexec.Identity, queue *fieldQueue, n int) {
	for range n {
		go func() {
			// Cancelling Acquire can close a healthy idle connection that the
			// pool is pinging, so the wait does not end with the operation.
			actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), helperAcquireTimeout)
			defer cancel()
			pc, err := e.Pool.Acquire(actx)
			if err != nil {
				return
			}
			defer pc.Release()
			e.runQueue(ctx, op, pc, opts, id, queue)
		}()
	}
}

// pooledConn is the part of *pgxpool.Conn that runQueue needs.
type pooledConn interface{ Conn() *pgx.Conn }

// runQueue runs fields of the queue on pc, each as one pipelined
// transaction, until none is left or the connection is lost.
func (e *Executor) runQueue(ctx context.Context, op *Operation, pc pooledConn, opts pgexec.TxOptions, id pgexec.Identity, queue *fieldQueue) {
	for tf := queue.take(); tf != nil; tf = queue.take() {
		stmts := make([]pgexec.Stmt, 0, 2)
		if op.StatementTimeout > 0 {
			stmts = append(stmts, pgexec.Stmt{SQL: statementTimeoutSQL, Args: []any{statementTimeoutArg(op.StatementTimeout)}})
		}
		stmts = append(stmts, pgexec.Stmt{SQL: tf.stmt.SQL, Args: tf.stmt.Args, Scan: tf.scan})
		tf.err = pgexec.QueryConn(ctx, pc.Conn(), opts, id, stmts...)
		queue.running.Done()
		if pc.Conn().IsClosed() {
			queue.close()
			return
		}
	}
}

// scan reads the field's data column from row; no row leaves it NULL.
func (tf *txField) scan(row pgx.Row) error {
	tf.scanned = true
	err := row.Scan(&tf.raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	return err
}

// fieldQueue holds the fields of a parallelTx call that no connection has
// taken yet.
type fieldQueue struct {
	mu     sync.Mutex
	fields []*txField
	// running counts the fields taken and not yet done.
	running sync.WaitGroup
}

// take returns the next field, whose caller calls running.Done after
// running it, or nil when none is left.
func (q *fieldQueue) take() *txField {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.fields) == 0 {
		return nil
	}
	tf := q.fields[0]
	q.fields = q.fields[1:]
	q.running.Add(1)
	return tf
}

// close drops the fields not taken yet.
func (q *fieldQueue) close() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.fields = nil
}

// finish closes the queue and waits for the fields taken from it.
func (q *fieldQueue) finish() {
	q.close()
	q.running.Wait()
}
