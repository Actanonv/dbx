// Package dbx provides lightweight, zero-dependency database/sql connection pool
// setup, SQLite WAL/sharding configuration, ANSI savepoint nested transactions,
// and sqlc/squirrel execution helpers for PostgreSQL (pgx/postgres), MySQL, and SQLite.
//
// # Core Features
//
//   - Zero Runtime Dependencies: Built strictly on Go's standard library database/sql.
//     Applications register their chosen driver via blank import
//     (e.g. `_ "github.com/jackc/pgx/v5/stdlib"`, `_ "github.com/go-sql-driver/mysql"`,
//     `_ "github.com/mattn/go-sqlite3"`, or `_ "modernc.org/sqlite"`).
//   - Multi-Driver Opening & Wrapping: Open configures driver-appropriate pool limits,
//     applies SQLite WAL pragmas and auto-creates directories/files (with optional
//     2-level SHA-256 sharding via WithPathSharding), and runs WithOnInit hooks.
//     Wrap adapts an existing *sql.DB (such as pgx/v5/stdlib.OpenDBFromPool).
//   - Nested Savepoint Transactions: DB.InTx and DB.InTxOpts transparently nest
//     transactions using ANSI SAVEPOINT / RELEASE SAVEPOINT / ROLLBACK TO SAVEPOINT
//     across PostgreSQL, MySQL, and SQLite. On panic, transactions roll back and re-panic.
//   - sqlc & squirrel Ergonomics: DBTX matches sqlc's database/sql DBTX interface
//     (sql_package: "database/sql"), DB.Conn(ctx) resolves the active *sql.Tx or *sql.DB,
//     and Exec / Query / QueryRow execute any squirrel.Sqlizer without importing squirrel.
//
// # Quick Start
//
//	import (
//	    "context"
//	    "log"
//
//	    "github.com/actanonv/dbx/v3"
//	    _ "github.com/jackc/pgx/v5/stdlib"
//	)
//
//	db, err := dbx.Open(ctx, dsn,
//	    dbx.WithDriverName(dbx.DriverPgx),
//	)
//	if err != nil {
//	    log.Fatal(err)
//	}
//	defer db.Close()
//
// # Nested Transactions & Pitfalls
//
//	err = db.InTx(ctx, func(txCtx context.Context, tx *sql.Tx) error {
//	    // Use tx or db.Conn(txCtx) — never call db.ExecContext directly on the
//	    // pool inside a transaction, as SQLite (MaxOpenConns=1) will deadlock.
//	    if _, err := db.Conn(txCtx).ExecContext(txCtx, "INSERT INTO items(name) VALUES (?)", "a"); err != nil {
//	        return err
//	    }
//
//	    // Nested InTx creates a SAVEPOINT. Note: nested InTxOpts ignores opts;
//	    // savepoints inherit the outer transaction's options.
//	    return db.InTx(txCtx, func(spCtx context.Context, spTx *sql.Tx) error {
//	        _, err := spTx.ExecContext(spCtx, "INSERT INTO items(name) VALUES (?)", "b")
//	        return err
//	    })
//	})
package dbx
