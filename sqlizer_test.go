package dbx

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"testing"
)

type stubSqlizer struct {
	sql  string
	args []any
	err  error
}

func (s stubSqlizer) ToSql() (string, []any, error) {
	return s.sql, s.args, s.err
}

func TestSqlizerHelpers(t *testing.T) {
	ctx := context.Background()
	db := openStubDB(t, "stub_tx", txStub)

	t.Run("Exec Query QueryRow on DB and Tx", func(t *testing.T) {
		res, err := Exec(ctx, db, stubSqlizer{
			sql:  "INSERT INTO items(name) VALUES (?)",
			args: []any{"alpha"},
		})
		if err != nil {
			t.Fatalf("Exec failed: %v", err)
		}
		affected, err := res.RowsAffected()
		if err != nil || affected != 1 {
			t.Fatalf("expected 1 row affected, got %d (err=%v)", affected, err)
		}

		txStub.mu.Lock()
		txStub.queryCols = []string{"name"}
		txStub.queryRows = [][]driver.Value{{"alpha"}, {"beta"}}
		txStub.mu.Unlock()

		err = db.InTx(ctx, func(txCtx context.Context, _ *sql.Tx) error {
			rows, err := Query(txCtx, db.Conn(txCtx), stubSqlizer{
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

			row, err := QueryRow(txCtx, db.Conn(txCtx), stubSqlizer{
				sql:  "SELECT name FROM items WHERE name = ?",
				args: []any{"alpha"},
			})
			if err != nil {
				return err
			}
			var got string
			if err := row.Scan(&got); err != nil {
				return err
			}
			if got != "alpha" {
				t.Fatalf("QueryRow got %q, want alpha", got)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("InTx Sqlizer test failed: %v", err)
		}
	})

	t.Run("ToSql error propagation and nil guards", func(t *testing.T) {
		buildErr := errors.New("bad sqlizer")
		bad := stubSqlizer{err: buildErr}

		if _, err := Exec(ctx, db, bad); !errors.Is(err, buildErr) {
			t.Fatalf("Exec expected %v, got %v", buildErr, err)
		}
		if _, err := Query(ctx, db, bad); !errors.Is(err, buildErr) {
			t.Fatalf("Query expected %v, got %v", buildErr, err)
		}
		if _, err := QueryRow(ctx, db, bad); !errors.Is(err, buildErr) {
			t.Fatalf("QueryRow expected %v, got %v", buildErr, err)
		}

		if _, err := Exec(ctx, nil, stubSqlizer{}); err == nil {
			t.Fatal("expected error for nil DBTX in Exec")
		}
		if _, err := Exec(ctx, db, nil); err == nil {
			t.Fatal("expected error for nil Sqlizer in Exec")
		}
		if _, err := Query(ctx, nil, stubSqlizer{}); err == nil {
			t.Fatal("expected error for nil DBTX in Query")
		}
		if _, err := Query(ctx, db, nil); err == nil {
			t.Fatal("expected error for nil Sqlizer in Query")
		}
		if _, err := QueryRow(ctx, nil, stubSqlizer{}); err == nil {
			t.Fatal("expected error for nil DBTX in QueryRow")
		}
		if _, err := QueryRow(ctx, db, nil); err == nil {
			t.Fatal("expected error for nil Sqlizer in QueryRow")
		}
	})
}
