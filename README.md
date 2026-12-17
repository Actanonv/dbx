# dbx

[![Go Reference](https://pkg.go.dev/badge/github.com/actanonv/dbx/v3.svg)](https://pkg.go.dev/github.com/actanonv/dbx/v3)
[![Go Report Card](https://goreportcard.com/badge/github.com/actanonv/dbx/v3)](https://goreportcard.com/report/github.com/actanonv/dbx/v3)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)
[![Go Version](https://img.shields.io/github/go-mod/go-version/actanonv/dbx)](https://golang.org)

`dbx/v3` is a slim, zero-dependency Go `database/sql` toolkit for **PostgreSQL (`pgx`/`postgres`)**, **MySQL**, and **SQLite**. It provides driver-aware connection pool setup, SQLite WAL/sharding configuration, context-based nested `SAVEPOINT` transactions, and seamless [`sqlc`](https://sqlc.dev/) + [`squirrel`](https://github.com/Masterminds/squirrel) execution helpers.

> **Looking for `v2` (Bun ORM + multi-tenant `Cache`)?**
> `v2` remains available on the [`v2`](https://github.com/actanonv/dbx/tree/v2) branch and the `v2.2.0` tag (`go get github.com/actanonv/dbx/v2@v2.2.0`).

## Features

- **Zero Third-Party Runtime Dependencies**: Uses only Go's standard library `database/sql`. Register your preferred SQL driver via blank import in your application.
- **Multi-Driver Support**: Built-in support for PostgreSQL (`pgx`, `pgx/v5`, `postgres`), MySQL (`mysql`), and SQLite (`sqlite3`, `sqlite`).
- **SQLite Optimization**: Auto-creates parent directories and database files, supports 2-level SHA-256 directory sharding (`WithPathSharding`), and configures WAL mode, `synchronous=NORMAL`, `busy_timeout=5000`, `foreign_keys=ON`, and `temp_store=MEMORY`.
- **Nested Savepoint Transactions**: `DB.InTx` and `DB.InTxOpts` manage transaction lifecycles in `context.Context` with automatic `SAVEPOINT` / `RELEASE SAVEPOINT` / `ROLLBACK TO SAVEPOINT` nesting, cancelled-context rollback safety, and panic rollback + re-panic.
- **`sqlc` & `squirrel` Ready**: `DBTX` matches `sqlc`'s `database/sql` interface, `db.Conn(ctx)` automatically returns the active `*sql.Tx` or `*sql.DB`, and `dbx.Exec` / `dbx.Query` / `dbx.QueryRow` execute any `squirrel.Sqlizer` without importing `squirrel`.

## Installation

```bash
go get github.com/actanonv/dbx/v3
```

## Quick Start

### PostgreSQL (`pgx/v5/stdlib`), MySQL, or SQLite

Register your chosen driver in your application:

```go
import (
    "context"
    "log"

    "github.com/actanonv/dbx/v3"
    _ "github.com/jackc/pgx/v5/stdlib" // or _ "github.com/go-sql-driver/mysql", _ "github.com/mattn/go-sqlite3", _ "modernc.org/sqlite"
)

func main() {
    ctx := context.Background()

    // PostgreSQL (pgx)
    pgDB, err := dbx.Open(ctx, "postgres://user:pass@localhost:5432/app?sslmode=disable",
        dbx.WithDriverName(dbx.DriverPgx),
        dbx.WithMaxOpenConns(25),
    )
    if err != nil {
        log.Fatal(err)
    }
    defer pgDB.Close()

    // MySQL
    myDB, err := dbx.Open(ctx, "user:pass@tcp(localhost:3306)/app?parseTime=true",
        dbx.WithDriverName(dbx.DriverMySQL),
    )
    if err != nil {
        log.Fatal(err)
    }
    defer myDB.Close()

    // SQLite (auto-creates ./data/app.db and enables WAL)
    sqDB, err := dbx.Open(ctx, "app",
        dbx.WithDriverName(dbx.DriverSQLite),
        dbx.WithDbFolder("./data"),
    )
    if err != nil {
        log.Fatal(err)
    }
    defer sqDB.Close()
}
```

### Wrapping an Existing `*sql.DB` (e.g., `pgxpool`)

```go
sqlDB := stdlib.OpenDBFromPool(pool)
db, err := dbx.Wrap(sqlDB, dbx.DriverPgx)
```

### Nested Transactions with `InTx` and `Conn(ctx)`

```go
err := db.InTx(ctx, func(txCtx context.Context, tx *sql.Tx) error {
    // Outer write using db.Conn(txCtx) or tx directly
    if _, err := db.Conn(txCtx).ExecContext(txCtx, "INSERT INTO accounts(name) VALUES (?)", "main"); err != nil {
        return err
    }

    // Nested savepoint: if this returns an error, only the savepoint rolls back
    _ = db.InTx(txCtx, func(spCtx context.Context, spTx *sql.Tx) error {
        _, err := spTx.ExecContext(spCtx, "INSERT INTO audit_log(msg) VALUES (?)", "optional")
        return err // rolling back here leaves the outer transaction intact
    })

    return nil
})
```

### Using `sqlc` and `squirrel` Together

Configure `sqlc` with `sql_package: "database/sql"` so `Queries` accepts `dbx.DBTX` and `*sql.Tx`:

```go
// sqlc.yaml:
// sql:
//   - engine: postgresql
//     gen:
//       go:
//         sql_package: "database/sql"

err := db.InTx(ctx, func(txCtx context.Context, tx *sql.Tx) error {
    // 1. sqlc queries bound to the active transaction
    q := dbgen.New(db.Conn(txCtx)) // or queries.WithTx(tx)
    user, err := q.GetUser(txCtx, userID)
    if err != nil {
        return err
    }

    // 2. Dynamic squirrel query sharing the exact same transaction
    psql := sq.StatementBuilder.PlaceholderFormat(sq.Dollar) // use sq.Question for MySQL / SQLite
    stmt := psql.Update("users").Set("last_seen_at", time.Now()).Where(sq.Eq{"id": user.ID})

    _, err = dbx.Exec(txCtx, db.Conn(txCtx), stmt)
    return err
})
```

## Important Pitfalls

- **SQLite connection limit (`MaxOpenConns=1`)**: Inside `InTx` / `InTxOpts`, always execute queries via `tx` or `db.Conn(txCtx)`. Calling `db.ExecContext` directly on the `*DB` pool while a transaction is open on SQLite will deadlock waiting for the single pool connection.
- **Nested `InTxOpts`**: When `InTxOpts` is called inside an already-active transaction, it creates a `SAVEPOINT` and **ignores `opts`**; savepoints inherit the outer transaction's isolation level and read-only mode.
- **Panics**: If a callback panics inside `InTx` / `InTxOpts`, `dbx` rolls back the savepoint or transaction and **re-panics** the original value.
- **`sqlc` package mode**: Use `sql_package: "database/sql"` in `sqlc.yaml` (works across PostgreSQL via `pgx/v5/stdlib`, MySQL, and SQLite). `sql_package: "pgx/v5"` generates `pgx.Tx` signatures that are not `*sql.Tx`.

## Breaking Changes from v2 to v3

- **Module path**: `github.com/actanonv/dbx/v3`.
- **Bun ORM removed**: `*bun.DB` / `bun.IDB` / `bundebug` replaced by `*dbx.DB`, `dbx.DBTX`, and `*sql.Tx`.
- **Multi-tenant `Cache` removed**: `Cache`, `NewCache`, and `Transact` (`NewTransact`) are removed. Use `v2` (`v2.2.0`) if you need per-tenant SQLite connection caching.
- **API renames**:
  - `OpenDB(dsn, opts...)` → `Open(ctx, dsn, opts...)` returning `*dbx.DB`.
  - `OpenOptFn` → `Option`.
  - `WithOnInit(func(*bun.DB) error)` → `WithOnInit(func(context.Context, *DB) error)`.
  - `WithLog` removed.
  - `TableExists(ctx, db, tableName)` → `db.TableExists(ctx, tableName)` or `dbx.TableExists(ctx, db, driver, tableName)`.
  - `Transact.Transaction` → `db.InTx` / `db.InTxOpts` (panics now roll back and re-panic instead of returning an error).

## Running Tests

Root unit tests use only the Go standard library (`database/sql/driver` stubs) so the core module stays dependency-free:

```bash
go test -race ./...
```

Real SQLite integration tests (`mattn/go-sqlite3` and `modernc.org/sqlite`) live in the nested [`tests/`](tests/) module:

```bash
(cd tests && go test -race ./...)
```

## License

[MIT](LICENSE)
