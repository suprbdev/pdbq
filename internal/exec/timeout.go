package exec

import (
	"context"
	"strconv"
	"time"

	"github.com/suprbdev/pdbcore/pgexec"
)

// statementTimeoutSQL lowers statement_timeout to $1 for the rest of the
// transaction, and leaves a lower one as it is; 0 is no timeout at all.
const statementTimeoutSQL = `SELECT set_config('statement_timeout', $1::text, true)
WHERE current_setting('statement_timeout')::interval = interval '0'
   OR current_setting('statement_timeout')::interval > $1::text::interval`

// statementTimeoutArg renders d in whole milliseconds, at least one, as both
// a setting value and an interval.
func statementTimeoutArg(d time.Duration) string {
	return strconv.FormatInt(max(d.Milliseconds(), 1), 10) + "ms"
}

// lowerStatementTimeout applies op.StatementTimeout inside the transaction q.
func lowerStatementTimeout(ctx context.Context, q pgexec.Querier, op *Operation) error {
	if op.StatementTimeout <= 0 {
		return nil
	}
	_, err := q.Exec(ctx, statementTimeoutSQL, statementTimeoutArg(op.StatementTimeout))
	return err
}
