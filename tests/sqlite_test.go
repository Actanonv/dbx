package dbx_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/actanonv/dbx/v3"
	_ "github.com/mattn/go-sqlite3"
	_ "modernc.org/sqlite"
)

func openTestSQLiteDB(t *testing.T, driver dbx.DriverName) *dbx.DB {
	t.Helper()
	ctx := context.Background()
	d, err := dbx.Open(ctx, "testdb",
		dbx.WithDbFolder(t.TempDir()),
		dbx.WithDriverName(driver),
		dbx.WithOnInit(func(c context.Context, db *dbx.DB) error {
			_, err := db.ExecContext(c, "CREATE TABLE items (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL)")
			return err
		}),
	)
	if err != nil {
		t.Fatalf("Open(%s) failed: %v", driver, err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return d
}

func countItems(t *testing.T, ctx context.Context, q dbx.DBTX) int {
	t.Helper()
	var n int
	if err := q.QueryRowContext(ctx, "SELECT COUNT(*) FROM items").Scan(&n); err != nil {
		t.Fatalf("countItems failed: %v", err)
	}
	return n
}

func itemExists(t *testing.T, ctx context.Context, q dbx.DBTX, name string) bool {
	t.Helper()
	var n int
	if err := q.QueryRowContext(ctx, "SELECT COUNT(*) FROM items WHERE name = ?", name).Scan(&n); err != nil {
		t.Fatalf("itemExists failed: %v", err)
	}
	return n > 0
}

func TestOpen_SQLiteAutoCreateAndPragmas(t *testing.T) {
	tmp := t.TempDir()
	nestedFolder := filepath.Join(tmp, "nested", "data")
	ctx := context.Background()

	db, err := dbx.Open(ctx, "autocreatedb",
		dbx.WithDbFolder(nestedFolder),
		dbx.WithDriverName(dbx.DriverSQLite),
	)
	if err != nil {
		t.Fatalf("Open auto-create failed: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	if db.Driver() != dbx.DriverSQLite {
		t.Fatalf("Driver() = %s; want %s", db.Driver(), dbx.DriverSQLite)
	}
	if db.SQL().Stats().MaxOpenConnections != 1 {
		t.Fatalf("expected SQLite MaxOpenConnections=1, got %d", db.SQL().Stats().MaxOpenConnections)
	}

	dbFile := filepath.Join(nestedFolder, "autocreatedb.db")
	if _, err := os.Stat(dbFile); err != nil {
		t.Fatalf("expected db file to exist at %s: %v", dbFile, err)
	}

	var mode string
	if err := db.QueryRowContext(ctx, "PRAGMA journal_mode;").Scan(&mode); err != nil {
		t.Fatalf("query PRAGMA journal_mode failed: %v", err)
	}
	if mode != "wal" {
		t.Fatalf("expected journal_mode=wal, got %q", mode)
	}

	var fk int
	if err := db.QueryRowContext(ctx, "PRAGMA foreign_keys;").Scan(&fk); err != nil {
		t.Fatalf("query PRAGMA foreign_keys failed: %v", err)
	}
	if fk != 1 {
		t.Fatalf("expected foreign_keys=1, got %d", fk)
	}
}

func TestOpen_ModernCAndPathSharding(t *testing.T) {
	tmp := t.TempDir()
	ctx := context.Background()

	db, err := dbx.Open(ctx, "sharded_modernc",
		dbx.WithDbFolder(tmp),
		dbx.WithDriverName(dbx.DriverSQLiteMc),
		dbx.WithPathSharding(true),
	)
	if err != nil {
		t.Fatalf("Open with modernc + sharding failed: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	if err := db.SQL().PingContext(ctx); err != nil {
		t.Fatalf("PingContext failed: %v", err)
	}

	expectedPath, err := dbx.DbFilePathSharded("sharded_modernc", tmp)
	if err != nil {
		t.Fatalf("DbFilePathSharded failed: %v", err)
	}
	if _, err := os.Stat(expectedPath); os.IsNotExist(err) {
		t.Fatalf("expected sharded db file at %s", expectedPath)
	}
}

func TestOpen_WithOnInit(t *testing.T) {
	tmp := t.TempDir()
	ctx := context.Background()

	for _, drv := range []dbx.DriverName{dbx.DriverSQLite, dbx.DriverSQLiteMc} {
		t.Run(string(drv)+"/success", func(t *testing.T) {
			initExecuted := false
			db, err := dbx.Open(ctx, "init_ok_"+string(drv),
				dbx.WithDbFolder(tmp),
				dbx.WithDriverName(drv),
				dbx.WithOnInit(func(c context.Context, d *dbx.DB) error {
					initExecuted = true
					_, err := d.ExecContext(c, "CREATE TABLE users (id INTEGER PRIMARY KEY, email TEXT)")
					return err
				}),
			)
			if err != nil {
				t.Fatalf("Open with OnInit failed: %v", err)
			}
			defer db.Close()

			if !initExecuted {
				t.Fatal("expected onInit to execute")
			}

			exists, err := db.TableExists(ctx, "users")
			if err != nil {
				t.Fatalf("TableExists failed: %v", err)
			}
			if !exists {
				t.Fatal("expected users table to exist")
			}
		})

		t.Run(string(drv)+"/error closes db", func(t *testing.T) {
			expectedErr := errors.New("schema bootstrap failed")
			db, err := dbx.Open(ctx, "init_fail_"+string(drv),
				dbx.WithDbFolder(tmp),
				dbx.WithDriverName(drv),
				dbx.WithOnInit(func(c context.Context, d *dbx.DB) error {
					return expectedErr
				}),
			)
			if err == nil {
				_ = db.Close()
				t.Fatal("expected error from failed onInit")
			}
			if !errors.Is(err, expectedErr) {
				t.Fatalf("expected wrapped %v, got %v", expectedErr, err)
			}
		})
	}
}

func TestTableExists_SQLite(t *testing.T) {
	ctx := context.Background()
	db := openTestSQLiteDB(t, dbx.DriverSQLite)

	tests := []struct {
		name  string
		table string
		want  bool
	}{
		{"existing", "items", true},
		{"nonexistent", "missing_tbl", false},
		{"double quoted", `"items"`, true},
		{"single quoted", `'items'`, true},
		{"backtick quoted", "`items`", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := db.TableExists(ctx, tt.table)
			if err != nil {
				t.Fatalf("TableExists(%q) error: %v", tt.table, err)
			}
			if got != tt.want {
				t.Fatalf("TableExists(%q) = %v, want %v", tt.table, got, tt.want)
			}
		})
	}

	if err := db.InTx(ctx, func(txCtx context.Context, tx *sql.Tx) error {
		got, err := db.TableExists(txCtx, "items")
		if err != nil {
			return err
		}
		if !got {
			t.Fatal("expected TableExists inside InTx to return true")
		}
		return nil
	}); err != nil {
		t.Fatalf("InTx TableExists failed: %v", err)
	}
}

func TestInTx_SQLiteSavepointsAndConcurrency(t *testing.T) {
	for _, drv := range []dbx.DriverName{dbx.DriverSQLite, dbx.DriverSQLiteMc} {
		t.Run(string(drv), func(t *testing.T) {
			ctx := context.Background()

			t.Run("commit and rollback", func(t *testing.T) {
				db := openTestSQLiteDB(t, drv)

				err := db.InTx(ctx, func(txCtx context.Context, tx *sql.Tx) error {
					_, err := db.Conn(txCtx).ExecContext(txCtx, "INSERT INTO items(name) VALUES (?)", "committed")
					return err
				})
				if err != nil {
					t.Fatalf("InTx commit failed: %v", err)
				}
				if got := countItems(t, ctx, db); got != 1 {
					t.Fatalf("expected 1 row after commit, got %d", got)
				}

				sentinel := errors.New("abort")
				err = db.InTx(ctx, func(txCtx context.Context, tx *sql.Tx) error {
					if _, err := tx.ExecContext(txCtx, "INSERT INTO items(name) VALUES (?)", "rolled_back"); err != nil {
						return err
					}
					return sentinel
				})
				if !errors.Is(err, sentinel) {
					t.Fatalf("expected %v, got %v", sentinel, err)
				}
				if got := countItems(t, ctx, db); got != 1 {
					t.Fatalf("expected 1 row after rollback, got %d", got)
				}
			})

			t.Run("nested 3-level savepoints and inner rollback with outer commit", func(t *testing.T) {
				db := openTestSQLiteDB(t, drv)

				err := db.InTx(ctx, func(txCtx context.Context, tx *sql.Tx) error {
					if _, err := db.Conn(txCtx).ExecContext(txCtx, "INSERT INTO items(name) VALUES (?)", "outer_1"); err != nil {
						return err
					}

					if err := db.InTx(txCtx, func(sp1Ctx context.Context, _ *sql.Tx) error {
						if _, err := db.Conn(sp1Ctx).ExecContext(sp1Ctx, "INSERT INTO items(name) VALUES (?)", "sp1_ok"); err != nil {
							return err
						}
						_ = db.InTx(sp1Ctx, func(sp2Ctx context.Context, _ *sql.Tx) error {
							_, _ = db.Conn(sp2Ctx).ExecContext(sp2Ctx, "INSERT INTO items(name) VALUES (?)", "sp2_rolled_back")
							return errors.New("sp2 error")
						})
						return nil
					}); err != nil {
						return err
					}

					_ = db.InTx(txCtx, func(sibCtx context.Context, _ *sql.Tx) error {
						_, _ = db.Conn(sibCtx).ExecContext(sibCtx, "INSERT INTO items(name) VALUES (?)", "sibling_rolled_back")
						return errors.New("sibling error")
					})

					_, err := db.Conn(txCtx).ExecContext(txCtx, "INSERT INTO items(name) VALUES (?)", "outer_2")
					return err
				})
				if err != nil {
					t.Fatalf("outer InTx failed: %v", err)
				}

				if !itemExists(t, ctx, db, "outer_1") || !itemExists(t, ctx, db, "sp1_ok") || !itemExists(t, ctx, db, "outer_2") {
					t.Fatal("expected outer_1, sp1_ok, and outer_2 to be committed")
				}
				if itemExists(t, ctx, db, "sp2_rolled_back") || itemExists(t, ctx, db, "sibling_rolled_back") {
					t.Fatal("expected rolled-back savepoint rows to be absent")
				}
			})

			t.Run("outer rollback discards committed inner savepoints", func(t *testing.T) {
				db := openTestSQLiteDB(t, drv)

				err := db.InTx(ctx, func(txCtx context.Context, tx *sql.Tx) error {
					if err := db.InTx(txCtx, func(spCtx context.Context, spTx *sql.Tx) error {
						_, err := spTx.ExecContext(spCtx, "INSERT INTO items(name) VALUES (?)", "inner_committed")
						return err
					}); err != nil {
						return err
					}
					return errors.New("outer abort")
				})
				if err == nil {
					t.Fatal("expected outer error")
				}
				if got := countItems(t, ctx, db); got != 0 {
					t.Fatalf("expected 0 items after outer rollback, got %d", got)
				}
			})

			t.Run("panic rollback and re-panic", func(t *testing.T) {
				db := openTestSQLiteDB(t, drv)

				var recovered any
				func() {
					defer func() { recovered = recover() }()
					_ = db.InTx(ctx, func(txCtx context.Context, tx *sql.Tx) error {
						_, _ = tx.ExecContext(txCtx, "INSERT INTO items(name) VALUES (?)", "panic_row")
						panic("boom")
					})
				}()
				if recovered != "boom" {
					t.Fatalf("expected re-panic 'boom', got %v", recovered)
				}
				if got := countItems(t, ctx, db); got != 0 {
					t.Fatalf("expected 0 rows after panic rollback, got %d", got)
				}

				err := db.InTx(ctx, func(txCtx context.Context, tx *sql.Tx) error {
					if _, err := tx.ExecContext(txCtx, "INSERT INTO items(name) VALUES (?)", "outer_survives"); err != nil {
						return err
					}
					var innerRecovered any
					func() {
						defer func() { innerRecovered = recover() }()
						_ = db.InTx(txCtx, func(spCtx context.Context, spTx *sql.Tx) error {
							_, _ = spTx.ExecContext(spCtx, "INSERT INTO items(name) VALUES (?)", "inner_panicked")
							panic("inner boom")
						})
					}()
					if innerRecovered != "inner boom" {
						return fmt.Errorf("unexpected inner panic: %v", innerRecovered)
					}
					return nil
				})
				if err != nil {
					t.Fatalf("outer InTx failed: %v", err)
				}
				if !itemExists(t, ctx, db, "outer_survives") || itemExists(t, ctx, db, "inner_panicked") {
					t.Fatal("unexpected state after caught inner panic")
				}
			})

			t.Run("cancelled context rollback and ReadOnly", func(t *testing.T) {
				db := openTestSQLiteDB(t, drv)
				reqCtx, cancel := context.WithCancel(context.Background())

				err := db.InTx(reqCtx, func(txCtx context.Context, tx *sql.Tx) error {
					nestedErr := db.InTx(txCtx, func(spCtx context.Context, spTx *sql.Tx) error {
						_, _ = spTx.ExecContext(spCtx, "INSERT INTO items(name) VALUES (?)", "sp_cancelled")
						cancel()
						return errors.New("cancelled inside savepoint")
					})
					if nestedErr == nil {
						t.Fatal("expected nested error")
					}
					return errors.New("abort outer")
				})
				if err == nil {
					t.Fatal("expected outer error")
				}
				if got := countItems(t, ctx, db); got != 0 {
					t.Fatalf("expected 0 items after cancelled rollback, got %d", got)
				}

				if _, err := db.ExecContext(ctx, "INSERT INTO items(name) VALUES (?)", "seed"); err != nil {
					t.Fatalf("seed failed: %v", err)
				}
				if err := db.InTxOpts(ctx, &sql.TxOptions{ReadOnly: true}, func(txCtx context.Context, _ *sql.Tx) error {
					if got := countItems(t, txCtx, db.Conn(txCtx)); got != 1 {
						t.Fatalf("expected 1 item in ReadOnly tx, got %d", got)
					}
					return nil
				}); err != nil {
					t.Fatalf("ReadOnly InTxOpts failed: %v", err)
				}
			})

			t.Run("concurrent InTx", func(t *testing.T) {
				db := openTestSQLiteDB(t, drv)
				const workers = 20
				var wg sync.WaitGroup
				errs := make(chan error, workers)

				for i := range workers {
					wg.Add(1)
					go func(id int) {
						defer wg.Done()
						err := db.InTx(ctx, func(txCtx context.Context, _ *sql.Tx) error {
							_, err := db.Conn(txCtx).ExecContext(txCtx, "INSERT INTO items(name) VALUES (?)", fmt.Sprintf("w_%d", id))
							return err
						})
						if err != nil {
							errs <- err
						}
					}(i)
				}
				wg.Wait()
				close(errs)

				for err := range errs {
					t.Fatalf("concurrent InTx failed: %v", err)
				}
				if got := countItems(t, ctx, db); got != workers {
					t.Fatalf("expected %d rows, got %d", workers, got)
				}
			})
		})
	}
}

func TestMultiDBIsolation_SQLite(t *testing.T) {
	db1 := openTestSQLiteDB(t, dbx.DriverSQLite)
	db2 := openTestSQLiteDB(t, dbx.DriverSQLite)
	ctx := context.Background()

	err := db1.InTx(ctx, func(ctx1 context.Context, tx1 *sql.Tx) error {
		return db2.InTx(ctx1, func(ctx2 context.Context, tx2 *sql.Tx) error {
			if tx2 == tx1 {
				t.Fatal("expected distinct transactions for db1 and db2")
			}
			if _, err := db1.Conn(ctx2).ExecContext(ctx2, "INSERT INTO items(name) VALUES (?)", "in_db1"); err != nil {
				return err
			}
			if _, err := db2.Conn(ctx2).ExecContext(ctx2, "INSERT INTO items(name) VALUES (?)", "in_db2"); err != nil {
				return err
			}
			return nil
		})
	})
	if err != nil {
		t.Fatalf("multi-db InTx failed: %v", err)
	}

	if !itemExists(t, ctx, db1, "in_db1") || itemExists(t, ctx, db1, "in_db2") {
		t.Fatal("unexpected rows in db1")
	}
	if !itemExists(t, ctx, db2, "in_db2") || itemExists(t, ctx, db2, "in_db1") {
		t.Fatal("unexpected rows in db2")
	}
}

type stubSqlizer struct {
	sql  string
	args []any
}

func (s stubSqlizer) ToSql() (string, []any, error) {
	return s.sql, s.args, nil
}

func TestSqlizer_SQLite(t *testing.T) {
	ctx := context.Background()
	db := openTestSQLiteDB(t, dbx.DriverSQLite)

	res, err := dbx.Exec(ctx, db, stubSqlizer{
		sql:  "INSERT INTO items(name) VALUES (?)",
		args: []any{"alpha"},
	})
	if err != nil {
		t.Fatalf("Exec failed: %v", err)
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		t.Fatalf("expected 1 row affected, got %d (err=%v)", n, err)
	}

	err = db.InTx(ctx, func(txCtx context.Context, _ *sql.Tx) error {
		if _, err := dbx.Exec(txCtx, db.Conn(txCtx), stubSqlizer{
			sql:  "INSERT INTO items(name) VALUES (?)",
			args: []any{"beta"},
		}); err != nil {
			return err
		}

		rows, err := dbx.Query(txCtx, db.Conn(txCtx), stubSqlizer{
			sql: "SELECT name FROM items ORDER BY id",
		})
		if err != nil {
			return err
		}
		defer rows.Close()

		var names []string
		for rows.Next() {
			var n string
			if err := rows.Scan(&n); err != nil {
				return err
			}
			names = append(names, n)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if len(names) != 2 || names[0] != "alpha" || names[1] != "beta" {
			t.Fatalf("unexpected names: %v", names)
		}

		row, err := dbx.QueryRow(txCtx, db.Conn(txCtx), stubSqlizer{
			sql:  "SELECT name FROM items WHERE name = ?",
			args: []any{"beta"},
		})
		if err != nil {
			return err
		}
		var got string
		if err := row.Scan(&got); err != nil {
			return err
		}
		if got != "beta" {
			t.Fatalf("QueryRow got %q, want beta", got)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("InTx Sqlizer test failed: %v", err)
	}
}
