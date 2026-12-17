package dbx

import (
	"context"
	"database/sql"
	"errors"
)

// Sqlizer is a structural interface matching squirrel.Sqlizer without importing squirrel.
type Sqlizer interface {
	ToSql() (sql string, args []any, err error)
}

// Exec builds SQL from q and executes it against db via ExecContext.
func Exec(ctx context.Context, db DBTX, q Sqlizer) (sql.Result, error) {
	if db == nil {
		return nil, errors.New("dbx: Exec with nil DBTX")
	}
	if q == nil {
		return nil, errors.New("dbx: Exec with nil Sqlizer")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	query, args, err := q.ToSql()
	if err != nil {
		return nil, err
	}
	return db.ExecContext(ctx, query, args...)
}

// Query builds SQL from q and executes it against db via QueryContext.
func Query(ctx context.Context, db DBTX, q Sqlizer) (*sql.Rows, error) {
	if db == nil {
		return nil, errors.New("dbx: Query with nil DBTX")
	}
	if q == nil {
		return nil, errors.New("dbx: Query with nil Sqlizer")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	query, args, err := q.ToSql()
	if err != nil {
		return nil, err
	}
	return db.QueryContext(ctx, query, args...)
}

// QueryRow builds SQL from q and executes it against db via QueryRowContext.
func QueryRow(ctx context.Context, db DBTX, q Sqlizer) (*sql.Row, error) {
	if db == nil {
		return nil, errors.New("dbx: QueryRow with nil DBTX")
	}
	if q == nil {
		return nil, errors.New("dbx: QueryRow with nil Sqlizer")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	query, args, err := q.ToSql()
	if err != nil {
		return nil, err
	}
	return db.QueryRowContext(ctx, query, args...), nil
}
