package dbx

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestInTx_BasicAndSavepoints(t *testing.T) {
	ctx := context.Background()

	t.Run("commit", func(t *testing.T) {
		db := openStubDB(t, "stub_tx", txStub)

		err := db.InTx(ctx, func(txCtx context.Context, tx *sql.Tx) error {
			_, err := db.Conn(txCtx).ExecContext(txCtx, "INSERT INTO items VALUES (?)", "a")
			return err
		})
		if err != nil {
			t.Fatalf("InTx commit failed: %v", err)
		}

		evs := txStub.snapshotEvents()
		if len(evs) != 3 || evs[0].kind != "begin" || evs[1].kind != "exec" || evs[2].kind != "commit" {
			t.Fatalf("unexpected event sequence: %+v", evs)
		}
	})

	t.Run("rollback on error", func(t *testing.T) {
		db := openStubDB(t, "stub_tx", txStub)
		sentinel := errors.New("abort")

		err := db.InTx(ctx, func(txCtx context.Context, tx *sql.Tx) error {
			_, _ = tx.ExecContext(txCtx, "INSERT INTO items VALUES (?)", "a")
			return sentinel
		})
		if !errors.Is(err, sentinel) {
			t.Fatalf("expected %v, got %v", sentinel, err)
		}

		evs := txStub.snapshotEvents()
		if len(evs) != 3 || evs[0].kind != "begin" || evs[1].kind != "exec" || evs[2].kind != "rollback" {
			t.Fatalf("unexpected event sequence: %+v", evs)
		}
	})

	t.Run("nested savepoints release and rollback order", func(t *testing.T) {
		db := openStubDB(t, "stub_tx", txStub)

		err := db.InTx(ctx, func(txCtx context.Context, tx *sql.Tx) error {
			// Savepoint 1: succeeds -> SAVEPOINT sp_1, RELEASE SAVEPOINT sp_1
			if err := db.InTx(txCtx, func(sp1Ctx context.Context, _ *sql.Tx) error {
				_, err := db.Conn(sp1Ctx).ExecContext(sp1Ctx, "WORK 1")
				return err
			}); err != nil {
				return err
			}

			// Savepoint 2: fails -> SAVEPOINT sp_2, ROLLBACK TO SAVEPOINT sp_2, RELEASE SAVEPOINT sp_2
			_ = db.InTx(txCtx, func(sp2Ctx context.Context, _ *sql.Tx) error {
				_, _ = db.Conn(sp2Ctx).ExecContext(sp2Ctx, "WORK 2")
				return errors.New("sp2 error")
			})

			return nil
		})
		if err != nil {
			t.Fatalf("outer InTx failed: %v", err)
		}

		evs := txStub.snapshotEvents()
		want := []struct {
			kind  string
			query string
		}{
			{"begin", ""},
			{"exec", "SAVEPOINT sp_1"},
			{"exec", "WORK 1"},
			{"exec", "RELEASE SAVEPOINT sp_1"},
			{"exec", "SAVEPOINT sp_2"},
			{"exec", "WORK 2"},
			{"exec", "ROLLBACK TO SAVEPOINT sp_2"},
			{"exec", "RELEASE SAVEPOINT sp_2"},
			{"commit", ""},
		}
		if len(evs) != len(want) {
			t.Fatalf("got %d events, want %d: %+v", len(evs), len(want), evs)
		}
		for i, w := range want {
			if evs[i].kind != w.kind || evs[i].query != w.query {
				t.Fatalf("event[%d] = (%s, %q); want (%s, %q)", i, evs[i].kind, evs[i].query, w.kind, w.query)
			}
		}
	})
}

func TestInTx_PanicRollsBackAndRePanics(t *testing.T) {
	ctx := context.Background()

	t.Run("outermost panic", func(t *testing.T) {
		db := openStubDB(t, "stub_tx", txStub)

		var recovered any
		func() {
			defer func() { recovered = recover() }()
			_ = db.InTx(ctx, func(txCtx context.Context, tx *sql.Tx) error {
				panic("boom")
			})
		}()

		if recovered != "boom" {
			t.Fatalf("expected re-panic 'boom', got %v", recovered)
		}
		evs := txStub.snapshotEvents()
		if len(evs) != 2 || evs[0].kind != "begin" || evs[1].kind != "rollback" {
			t.Fatalf("expected begin+rollback on panic, got %+v", evs)
		}
	})

	t.Run("nested panic caught by outer preserves outer tx", func(t *testing.T) {
		db := openStubDB(t, "stub_tx", txStub)

		err := db.InTx(ctx, func(txCtx context.Context, tx *sql.Tx) error {
			var innerRecovered any
			func() {
				defer func() { innerRecovered = recover() }()
				_ = db.InTx(txCtx, func(spCtx context.Context, spTx *sql.Tx) error {
					panic("inner boom")
				})
			}()
			if innerRecovered != "inner boom" {
				return fmt.Errorf("expected inner panic, got %v", innerRecovered)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("outer InTx failed: %v", err)
		}

		evs := txStub.snapshotEvents()
		wantQueries := []string{
			"SAVEPOINT sp_1",
			"ROLLBACK TO SAVEPOINT sp_1",
			"RELEASE SAVEPOINT sp_1",
		}
		var execs []string
		for _, ev := range evs {
			if ev.kind == "exec" {
				execs = append(execs, ev.query)
			}
		}
		if len(execs) != len(wantQueries) {
			t.Fatalf("unexpected savepoint execs: %v", execs)
		}
		for i := range wantQueries {
			if execs[i] != wantQueries[i] {
				t.Fatalf("exec[%d] = %q; want %q", i, execs[i], wantQueries[i])
			}
		}
		if evs[len(evs)-1].kind != "commit" {
			t.Fatalf("expected outer commit, got %+v", evs[len(evs)-1])
		}
	})
}

func TestInTx_CancelledContextRollback(t *testing.T) {
	db := openStubDB(t, "stub_tx", txStub)
	reqCtx, cancel := context.WithCancel(context.Background())

	err := db.InTx(reqCtx, func(txCtx context.Context, tx *sql.Tx) error {
		nestedErr := db.InTx(txCtx, func(spCtx context.Context, spTx *sql.Tx) error {
			cancel()
			return errors.New("cancelled inside savepoint")
		})
		if nestedErr == nil {
			t.Fatal("expected nested error")
		}
		return errors.New("abort outer")
	})
	if err == nil {
		t.Fatal("expected error")
	}

	evs := txStub.snapshotEvents()
	for _, ev := range evs {
		if (ev.query == "ROLLBACK TO SAVEPOINT sp_1" || ev.query == "RELEASE SAVEPOINT sp_1") && ev.ctxDeadErr != nil {
			t.Fatalf("savepoint rollback %q ran with cancelled context: %v", ev.query, ev.ctxDeadErr)
		}
		if ev.kind == "commit" {
			t.Fatalf("unexpected commit on cancelled transaction: %+v", evs)
		}
	}

	// database/sql's awaitDone goroutine rolls back the driver.Tx asynchronously on ctx cancel.
	var sawRollback bool
	for range 50 {
		for _, ev := range txStub.snapshotEvents() {
			if ev.kind == "rollback" {
				sawRollback = true
				break
			}
		}
		if sawRollback {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if !sawRollback {
		t.Fatalf("expected outer rollback, got %+v", txStub.snapshotEvents())
	}
}

func TestInTxOpts_ReadOnly(t *testing.T) {
	db := openStubDB(t, "stub_tx", txStub)
	err := db.InTxOpts(context.Background(), &sql.TxOptions{ReadOnly: true}, func(txCtx context.Context, tx *sql.Tx) error {
		return nil
	})
	if err != nil {
		t.Fatalf("InTxOpts failed: %v", err)
	}

	evs := txStub.snapshotEvents()
	if len(evs) != 2 || evs[0].kind != "begin" || !evs[0].readOnly || evs[1].kind != "commit" {
		t.Fatalf("unexpected ReadOnly tx events: %+v", evs)
	}
}

func TestConnAndTxFromContextAndMultiDBIsolation(t *testing.T) {
	db1 := openStubDB(t, "stub_tx", txStub)
	db2 := openStubDB(t, "stub_pgx", pgStub)
	ctx := context.Background()

	if _, ok := db1.TxFromContext(ctx); ok {
		t.Fatal("expected no active tx in fresh context")
	}
	if _, ok := TxFromContext(ctx); ok {
		t.Fatal("expected no active tx in package-level TxFromContext")
	}
	if db1.Conn(ctx) != db1.SQL() {
		t.Fatal("expected Conn(ctx) outside tx to return underlying *sql.DB")
	}

	err := db1.InTx(ctx, func(ctx1 context.Context, tx1 *sql.Tx) error {
		gotTx1, ok := db1.TxFromContext(ctx1)
		if !ok || gotTx1 != tx1 {
			t.Fatal("expected db1.TxFromContext to return tx1")
		}
		if db1.Conn(ctx1) != tx1 {
			t.Fatal("expected db1.Conn(ctx1) to return tx1")
		}
		if _, ok := db2.TxFromContext(ctx1); ok {
			t.Fatal("expected db2.TxFromContext not to see db1 tx")
		}
		if db2.Conn(ctx1) != db2.SQL() {
			t.Fatal("expected db2.Conn(ctx1) to return db2's *sql.DB")
		}

		return db2.InTx(ctx1, func(ctx2 context.Context, tx2 *sql.Tx) error {
			if tx2 == tx1 {
				t.Fatal("expected distinct *sql.Tx for db2")
			}
			gotGlobal, ok := TxFromContext(ctx2)
			if !ok || gotGlobal != tx2 {
				t.Fatal("expected package-level TxFromContext to return most recent tx2")
			}
			return nil
		})
	})
	if err != nil {
		t.Fatalf("multi-db InTx failed: %v", err)
	}
}

func TestInTx_ValidationAndConcurrency(t *testing.T) {
	ctx := context.Background()

	var nilDB *DB
	if err := nilDB.InTx(ctx, func(context.Context, *sql.Tx) error { return nil }); err == nil {
		t.Fatal("expected error for nil *DB")
	}
	if nilDB.SQL() != nil || nilDB.Driver() != "" || nilDB.Close() != nil || nilDB.Conn(ctx) != nil {
		t.Fatal("unexpected nil *DB helper return value")
	}

	db := openStubDB(t, "stub_tx", txStub)
	if err := db.InTx(ctx, nil); err == nil {
		t.Fatal("expected error for nil callback")
	}

	const workers = 20
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := range workers {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			err := db.InTx(ctx, func(txCtx context.Context, tx *sql.Tx) error {
				_, err := db.Conn(txCtx).ExecContext(txCtx, "INSERT", id)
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
}
