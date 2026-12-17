package dbx_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"

	"github.com/actanonv/dbx/v3"
	_ "github.com/mattn/go-sqlite3"
)

type exampleQuery struct {
	sql  string
	args []any
}

func (q exampleQuery) ToSql() (string, []any, error) {
	return q.sql, q.args, nil
}

func ExampleOpen() {
	tmpDir, err := os.MkdirTemp("", "dbx_example_open")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(tmpDir)

	ctx := context.Background()
	db, err := dbx.Open(ctx, "example_app",
		dbx.WithDriverName(dbx.DriverSQLite),
		dbx.WithDbFolder(tmpDir),
	)
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()

	if err := db.SQL().PingContext(ctx); err != nil {
		log.Fatal(err)
	}

	fmt.Println("Database connection established successfully")
	// Output:
	// Database connection established successfully
}

func ExampleWithOnInit() {
	tmpDir, err := os.MkdirTemp("", "dbx_example_oninit")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(tmpDir)

	ctx := context.Background()
	db, err := dbx.Open(ctx, "store",
		dbx.WithDriverName(dbx.DriverSQLite),
		dbx.WithDbFolder(tmpDir),
		dbx.WithOnInit(func(c context.Context, d *dbx.DB) error {
			_, err := d.ExecContext(c, "CREATE TABLE products (id INTEGER PRIMARY KEY, name TEXT)")
			return err
		}),
	)
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()

	exists, err := db.TableExists(ctx, "products")
	if err != nil {
		log.Fatal(err)
	}

	fmt.Printf("Products table created: %t\n", exists)
	// Output:
	// Products table created: true
}

func ExampleDB_InTx() {
	tmpDir, err := os.MkdirTemp("", "dbx_example_tx")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(tmpDir)

	ctx := context.Background()
	db, err := dbx.Open(ctx, "txdb",
		dbx.WithDbFolder(tmpDir),
		dbx.WithOnInit(func(c context.Context, d *dbx.DB) error {
			_, err := d.ExecContext(c, "CREATE TABLE items (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT)")
			return err
		}),
	)
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()

	err = db.InTx(ctx, func(txCtx context.Context, tx *sql.Tx) error {
		if _, err := db.Conn(txCtx).ExecContext(txCtx, "INSERT INTO items(name) VALUES (?)", "kept"); err != nil {
			return err
		}

		_ = db.InTx(txCtx, func(spCtx context.Context, spTx *sql.Tx) error {
			_, _ = spTx.ExecContext(spCtx, "INSERT INTO items(name) VALUES (?)", "discarded")
			return errors.New("rollback savepoint")
		})
		return nil
	})
	if err != nil {
		log.Fatal(err)
	}

	var count int
	_ = db.QueryRowContext(ctx, "SELECT COUNT(*) FROM items").Scan(&count)
	fmt.Printf("Committed items: %d\n", count)
	// Output:
	// Committed items: 1
}

func ExampleDB_TableExists() {
	tmpDir, err := os.MkdirTemp("", "dbx_example_tbl")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(tmpDir)

	ctx := context.Background()
	db, err := dbx.Open(ctx, "tbldb",
		dbx.WithDbFolder(tmpDir),
		dbx.WithOnInit(func(c context.Context, d *dbx.DB) error {
			_, err := d.ExecContext(c, "CREATE TABLE items (id INTEGER PRIMARY KEY, name TEXT)")
			return err
		}),
	)
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()

	exists, err := db.TableExists(ctx, "items")
	if err != nil {
		log.Fatal(err)
	}

	notExists, err := db.TableExists(ctx, "nonexistent_table")
	if err != nil {
		log.Fatal(err)
	}

	fmt.Printf("items exists: %t, nonexistent exists: %t\n", exists, notExists)
	// Output:
	// items exists: true, nonexistent exists: false
}

func ExampleExec() {
	tmpDir, err := os.MkdirTemp("", "dbx_example_sqlizer")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(tmpDir)

	ctx := context.Background()
	db, err := dbx.Open(ctx, "sqlizerdb",
		dbx.WithDbFolder(tmpDir),
		dbx.WithOnInit(func(c context.Context, d *dbx.DB) error {
			_, err := d.ExecContext(c, "CREATE TABLE items (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT)")
			return err
		}),
	)
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()

	_, err = dbx.Exec(ctx, db, exampleQuery{
		sql:  "INSERT INTO items(name) VALUES (?)",
		args: []any{"widget"},
	})
	if err != nil {
		log.Fatal(err)
	}

	row, err := dbx.QueryRow(ctx, db, exampleQuery{
		sql:  "SELECT name FROM items WHERE id = ?",
		args: []any{1},
	})
	if err != nil {
		log.Fatal(err)
	}

	var name string
	if err := row.Scan(&name); err != nil {
		log.Fatal(err)
	}

	fmt.Printf("Fetched item: %s\n", name)
	// Output:
	// Fetched item: widget
}
