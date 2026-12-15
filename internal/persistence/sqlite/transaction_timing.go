//go:build cgo

package sqlite

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"log/slog"
	"runtime"
	"strings"
	"time"

	sqlite3 "github.com/mattn/go-sqlite3"
	"openagentx/internal/diagnostics"
)

const slowTransaction = 100 * time.Millisecond

type timingKey struct{}

// The timer follows the driver transaction, including database/sql's automatic
// rollback on cancellation. It never stores SQL, arguments or the request body.
type transactionTiming struct {
	db                         *sql.DB
	requestID                  string
	trace                      *diagnostics.Trace
	pool                       string
	callers                    [2]uintptr
	requested, acquired, began time.Time
}

func beginMeasured(ctx context.Context, db *sql.DB, readOnly bool) (*sql.Tx, error) {
	t := &transactionTiming{db: db, requestID: diagnostics.RequestID(ctx), trace: diagnostics.From(ctx), pool: "writer"}
	if readOnly {
		t.pool = "reader"
	}
	runtime.Callers(3, t.callers[:]) // skip Callers, beginMeasured and begin[Read]
	t.requested = time.Now()
	tx, err := db.BeginTx(context.WithValue(ctx, timingKey{}, t), &sql.TxOptions{ReadOnly: readOnly})
	if err != nil {
		end := time.Now()
		phase := "begin"
		if t.acquired.IsZero() {
			phase = "acquire"
			t.acquired = end
		}
		t.began = end
		t.report(phase, end, end, err)
	}
	return tx, err
}

type timedConn struct{ *sqlite3.SQLiteConn }

func (d repositoryDriver) Open(dsn string) (driver.Conn, error) {
	conn, err := d.SQLiteDriver.Open(dsn)
	if err != nil {
		return nil, err
	}
	return timedConn{conn.(*sqlite3.SQLiteConn)}, nil
}

func (c timedConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	t, _ := ctx.Value(timingKey{}).(*transactionTiming)
	if t == nil {
		return c.SQLiteConn.BeginTx(ctx, opts)
	}
	t.acquired = time.Now()
	tx, err := c.SQLiteConn.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	t.began = time.Now()
	return timedTx{tx, t}, nil
}

type timedTx struct {
	driver.Tx
	timing *transactionTiming
}

func (tx timedTx) Commit() error {
	start := time.Now()
	err := tx.Tx.Commit()
	tx.timing.report("commit", start, time.Now(), err)
	return err
}

func (tx timedTx) Rollback() error {
	start := time.Now()
	err := tx.Tx.Rollback()
	tx.timing.report("rollback", start, time.Now(), err)
	return err
}

func (t *transactionTiming) report(phase string, finishStart, end time.Time, err error) {
	total := end.Sub(t.requested)
	var failure string
	var commit, rollback time.Duration
	if err != nil {
		failure = phase
	}
	switch phase {
	case "commit":
		commit = end.Sub(finishStart)
	case "rollback":
		rollback = end.Sub(finishStart)
	}
	t.trace.Transaction(t.acquired.Sub(t.requested), t.began.Sub(t.acquired), finishStart.Sub(t.began), commit, t.pool == "writer" && phase == "commit" && err == nil, failure)
	if total < slowTransaction && err == nil {
		return
	}
	frames := runtime.CallersFrames(t.callers[:])
	frame, more := frames.Next()
	if more && strings.HasSuffix(frame.Function, ".beginTaskCommand") {
		frame, _ = frames.Next()
	}
	operation := frame.Function[strings.LastIndexByte(frame.Function, '.')+1:]
	outcome := "ok"
	var sqliteErr sqlite3.Error
	switch {
	case errors.Is(err, context.Canceled):
		outcome = "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		outcome = "deadline"
	case errors.As(err, &sqliteErr):
		outcome = "sqlite_error"
	case err != nil:
		outcome = "error"
	}
	// Acquisition includes reconnects. DBStats.WaitDuration is the cumulative
	// time actually queued across all requests to this pool.
	stats := t.db.Stats()
	slog.Warn("sqlite_transaction", "request_id", t.requestID, "operation", operation,
		"pool", t.pool, "phase", phase, "outcome", outcome, "sqlite_code", int(sqliteErr.ExtendedCode),
		"pool_acquire_us", t.acquired.Sub(t.requested).Microseconds(), "begin_us", t.began.Sub(t.acquired).Microseconds(),
		"hold_us", finishStart.Sub(t.began).Microseconds(), "commit_us", commit.Microseconds(), "rollback_us", rollback.Microseconds(),
		"total_us", total.Microseconds(), "pool_in_use", stats.InUse, "pool_max", stats.MaxOpenConnections,
		"pool_wait_count", stats.WaitCount, "pool_wait_us", stats.WaitDuration.Microseconds())
}
