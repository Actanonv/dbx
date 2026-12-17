package dbx_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"

	"github.com/actanonv/dbx/v3"
)

type exampleQuery struct {
	sql  string
	args []any
}

func (q exampleQuery) ToSql() (string, []any, error) {
	return q.sql, q.args, nil
}

func ExampleBuildDSN() {
	tmpDir, err := os.MkdirTemp("", "dbx_example_dsn")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(tmpDir)

	dsn, err := dbx.BuildDSN("myapp",
		dbx.WithDriverName(dbx.DriverSQLite),
		dbx.WithDbFolder(tmpDir),
	)
	if err != nil {
		log.Fatal(err)
	}

	fmt.Printf("DSN prefix: %s\n", dsn[:5])
	// Output:
	// DSN prefix: file:
}

// ExampleOpen demonstrates opening a PostgreSQL database using pgx/v5/stdlib
// (registered via `_ "github.com/jackc/pgx/v5/stdlib"` in your application).
func ExampleOpen() {
	ctx := context.Background()
	db, err := dbx.Open(ctx, "postgres://user:pass@localhost:5432/app?sslmode=disable",
		dbx.WithDriverName(dbx.DriverPgx),
		dbx.WithMaxOpenConns(20),
	)
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()
}

// ExampleDB_InTx demonstrates nested savepoint transactions using InTx and Conn.
func ExampleDB_InTx() {
	ctx := context.Background()
	db, err := dbx.Open(ctx, "app", dbx.WithDriverName(dbx.DriverSQLite))
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()

	_ = db.InTx(ctx, func(txCtx context.Context, tx *sql.Tx) error {
		if _, err := db.Conn(txCtx).ExecContext(txCtx, "INSERT INTO items(name) VALUES (?)", "kept"); err != nil {
			return err
		}

		// Nested savepoint rolls back independently on error
		_ = db.InTx(txCtx, func(spCtx context.Context, spTx *sql.Tx) error {
			_, _ = spTx.ExecContext(spCtx, "INSERT INTO items(name) VALUES (?)", "discarded")
			return errors.New("rollback savepoint")
		})
		return nil
	})
}

// ExampleExec demonstrates executing a squirrel.Sqlizer-compatible query.
func ExampleExec() {
	ctx := context.Background()
	db, err := dbx.Open(ctx, "postgres://user:pass@localhost:5432/app?sslmode=disable",
		dbx.WithDriverName(dbx.DriverPgx),
	)
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()

	_, _ = dbx.Exec(ctx, db.Conn(ctx), exampleQuery{
		sql:  "INSERT INTO items(name) VALUES ($1)",
		args: []any{"widget"},
	})
}
