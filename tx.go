package dbx

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync/atomic"
	"time"
)

// DBTX is the standard database/sql execution interface shared by *sql.DB, *sql.Tx, and *DB.
// It matches sqlc's DBTX interface (sql_package: "database/sql") and squirrel's StdSqlCtx.
type DBTX interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	PrepareContext(ctx context.Context, query string) (*sql.Stmt, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

var (
	_ DBTX = (*sql.DB)(nil)
	_ DBTX = (*sql.Tx)(nil)
	_ DBTX = (*DB)(nil)
)

// DB wraps a *sql.DB connection pool alongside its DriverName and provides
// context-aware nested savepoint transactions.
type DB struct {
	sqlDB  *sql.DB
	driver DriverName
}

// SQL returns the underlying *sql.DB pool.
func (d *DB) SQL() *sql.DB {
	if d == nil {
		return nil
	}
	return d.sqlDB
}

// Driver returns the DriverName configured for this DB.
func (d *DB) Driver() DriverName {
	if d == nil {
		return ""
	}
	return d.driver
}

// Close closes the underlying *sql.DB connection pool.
func (d *DB) Close() error {
	if d == nil || d.sqlDB == nil {
		return nil
	}
	return d.sqlDB.Close()
}

// ExecContext executes a query on the underlying pool without returning any rows.
func (d *DB) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return d.sqlDB.ExecContext(ctx, query, args...)
}

// PrepareContext creates a prepared statement on the underlying pool.
func (d *DB) PrepareContext(ctx context.Context, query string) (*sql.Stmt, error) {
	return d.sqlDB.PrepareContext(ctx, query)
}

// QueryContext executes a query on the underlying pool that returns rows.
func (d *DB) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	return d.sqlDB.QueryContext(ctx, query, args...)
}

// QueryRowContext executes a query on the underlying pool that is expected to return at most one row.
func (d *DB) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	return d.sqlDB.QueryRowContext(ctx, query, args...)
}

type txState struct {
	tx     *sql.Tx
	nextSP atomic.Uint64
}

type dbTxCtxKey struct {
	db *DB
}

type activeTxCtxKey struct{}

// TxFromContext returns the active *sql.Tx associated with this *DB in ctx, if any.
func (d *DB) TxFromContext(ctx context.Context) (*sql.Tx, bool) {
	if d == nil || ctx == nil {
		return nil, false
	}
	state, ok := ctx.Value(dbTxCtxKey{db: d}).(*txState)
	if !ok || state == nil || state.tx == nil {
		return nil, false
	}
	return state.tx, true
}

// TxFromContext returns the most recent active *sql.Tx in ctx, if any.
func TxFromContext(ctx context.Context) (*sql.Tx, bool) {
	if ctx == nil {
		return nil, false
	}
	tx, ok := ctx.Value(activeTxCtxKey{}).(*sql.Tx)
	if !ok || tx == nil {
		return nil, false
	}
	return tx, true
}

// Conn returns the active *sql.Tx for this *DB if ctx is inside InTx/InTxOpts,
// or the underlying *sql.DB otherwise.
func (d *DB) Conn(ctx context.Context) DBTX {
	if d == nil {
		return nil
	}
	if tx, ok := d.TxFromContext(ctx); ok {
		return tx
	}
	return d.sqlDB
}

// InTx executes fn inside a database transaction (or a savepoint if ctx already
// carries an active transaction for this *DB). On error or panic, the transaction
// or savepoint is rolled back; panics are re-panicked after rollback.
func (d *DB) InTx(ctx context.Context, fn func(ctx context.Context, tx *sql.Tx) error) error {
	return d.InTxOpts(ctx, nil, fn)
}

// InTxOpts executes fn inside a database transaction with opts (or a savepoint if
// ctx already carries an active transaction for this *DB; nested savepoints inherit
// the outer transaction's options). On error or panic, the transaction or savepoint
// is rolled back; panics are re-panicked after rollback.
func (d *DB) InTxOpts(ctx context.Context, opts *sql.TxOptions, fn func(ctx context.Context, tx *sql.Tx) error) (err error) {
	if d == nil || d.sqlDB == nil {
		return errors.New("dbx: InTxOpts on nil DB")
	}
	if fn == nil {
		return errors.New("dbx: InTxOpts with nil callback")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	if state, ok := ctx.Value(dbTxCtxKey{db: d}).(*txState); ok && state != nil && state.tx != nil {
		return d.inSavepoint(ctx, state, fn)
	}

	tx, beginErr := d.sqlDB.BeginTx(ctx, opts)
	if beginErr != nil {
		return fmt.Errorf("dbx: begin transaction: %w", beginErr)
	}

	state := &txState{tx: tx}
	txCtx := context.WithValue(ctx, dbTxCtxKey{db: d}, state)
	txCtx = context.WithValue(txCtx, activeTxCtxKey{}, tx)

	committed := false
	defer func() {
		if r := recover(); r != nil {
			_ = tx.Rollback()
			panic(r)
		}
		if !committed {
			if rbErr := tx.Rollback(); rbErr != nil && !errors.Is(rbErr, sql.ErrTxDone) {
				if err != nil {
					err = errors.Join(err, fmt.Errorf("dbx: rollback transaction: %w", rbErr))
				} else {
					err = fmt.Errorf("dbx: rollback transaction: %w", rbErr)
				}
			}
		}
	}()

	err = fn(txCtx, tx)
	if err != nil {
		return err
	}

	if cErr := tx.Commit(); cErr != nil {
		return fmt.Errorf("dbx: commit transaction: %w", cErr)
	}
	committed = true
	return nil
}

func (d *DB) inSavepoint(ctx context.Context, state *txState, fn func(ctx context.Context, tx *sql.Tx) error) (err error) {
	spName := fmt.Sprintf("sp_%d", state.nextSP.Add(1))
	if _, spErr := state.tx.ExecContext(ctx, "SAVEPOINT "+spName); spErr != nil {
		return fmt.Errorf("dbx: create savepoint %s: %w", spName, spErr)
	}

	rollbackSavepoint := func() error {
		rbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()

		if _, rbErr := state.tx.ExecContext(rbCtx, "ROLLBACK TO SAVEPOINT "+spName); rbErr != nil {
			return fmt.Errorf("dbx: rollback savepoint %s: %w", spName, rbErr)
		}
		if _, relErr := state.tx.ExecContext(rbCtx, "RELEASE SAVEPOINT "+spName); relErr != nil {
			return fmt.Errorf("dbx: release savepoint %s after rollback: %w", spName, relErr)
		}
		return nil
	}

	committed := false
	defer func() {
		if r := recover(); r != nil {
			_ = rollbackSavepoint()
			panic(r)
		}
		if !committed {
			if rbErr := rollbackSavepoint(); rbErr != nil {
				if err != nil {
					err = errors.Join(err, rbErr)
				} else {
					err = rbErr
				}
			}
		}
	}()

	err = fn(ctx, state.tx)
	if err != nil {
		return err
	}

	if _, relErr := state.tx.ExecContext(ctx, "RELEASE SAVEPOINT "+spName); relErr != nil {
		return fmt.Errorf("dbx: release savepoint %s: %w", spName, relErr)
	}
	committed = true
	return nil
}
