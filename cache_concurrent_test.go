package dbx

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/uptrace/bun"
)

func TestCache_ThunderingHerdGetOrOpen(t *testing.T) {
	tmp := t.TempDir()
	dbName := "thundering_herd"

	c := NewCache(10 * time.Minute)
	defer c.Close()

	concurrency := 50
	var wg sync.WaitGroup
	results := make([]*bun.DB, concurrency)
	errors := make([]error, concurrency)

	var initCount int64

	// Launch 50 simultaneous GetOrOpen calls with WithOnInit hook
	for i := 0; i < concurrency; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			db, err := c.GetOrOpen(dbName,
				WithDbFolder(tmp),
				WithDriverName(DriverSQLite),
				WithOnInit(func(d *bun.DB) error {
					atomic.AddInt64(&initCount, 1)
					// Simulate initialization latency
					time.Sleep(10 * time.Millisecond)
					_, err := d.ExecContext(context.Background(), "CREATE TABLE init_tbl (id INT)")
					return err
				}),
			)
			results[idx] = db
			errors[idx] = err
		}(i)
	}

	wg.Wait()

	// Verify OnInit was called EXACTLY once
	if count := atomic.LoadInt64(&initCount); count != 1 {
		t.Fatalf("expected WithOnInit to be called exactly 1 time, called %d times", count)
	}

	// Verify all goroutines got no error and the EXACT same *bun.DB instance
	var firstDB *bun.DB
	for i := 0; i < concurrency; i++ {
		if errors[i] != nil {
			t.Fatalf("goroutine %d failed GetOrOpen: %v", i, errors[i])
		}
		if results[i] == nil {
			t.Fatalf("goroutine %d got nil DB", i)
		}
		if firstDB == nil {
			firstDB = results[i]
		} else if results[i] != firstDB {
			t.Fatalf("goroutine %d got different DB pointer instance %p, want %p", i, results[i], firstDB)
		}
	}
}

func TestCache_ConcurrentMultiTenantAccess(t *testing.T) {
	tmp := t.TempDir()
	tenantCount := 5
	workersPerTenant := 6

	c := NewCache(5 * time.Minute)
	defer c.Close()

	var wg sync.WaitGroup
	errCh := make(chan error, tenantCount*workersPerTenant)

	for tIdx := 0; tIdx < tenantCount; tIdx++ {
		for wIdx := 0; wIdx < workersPerTenant; wIdx++ {
			wg.Add(1)
			go func(tenantID, workerID int) {
				defer wg.Done()
				tName := fmt.Sprintf("tenant_%d", tenantID)

				db, err := c.GetOrOpen(tName, WithDbFolder(tmp), WithDriverName(DriverSQLite))
				if err != nil {
					errCh <- fmt.Errorf("tenant %d worker %d GetOrOpen failed: %w", tenantID, workerID, err)
					return
				}

				if err := db.Ping(); err != nil {
					errCh <- fmt.Errorf("tenant %d worker %d Ping failed: %w", tenantID, workerID, err)
					return
				}
			}(tIdx, wIdx)
		}
	}

	wg.Wait()
	close(errCh)

	for err := range errCh {
		t.Errorf("multi-tenant cache worker error: %v", err)
	}
}

func TestCache_SetMethod(t *testing.T) {
	tmp := t.TempDir()
	dbName := "set_test"

	db, err := OpenDB(dbName, WithDbFolder(tmp), WithDriverName(DriverSQLite))
	if err != nil {
		t.Fatalf("OpenDB failed: %v", err)
	}
	defer db.Close()

	c := NewCache(5 * time.Minute)
	defer c.Close()

	// Initial Set should return true
	if ok := c.Set(dbName, db); !ok {
		t.Fatal("expected Set to return true for new entry")
	}

	// Secondary Set for existing key should return false
	if ok := c.Set(dbName, db); ok {
		t.Fatal("expected Set to return false for duplicate key")
	}

	// Verify Has returns db
	if got := c.Has(dbName); got != db {
		t.Fatalf("expected Has to return %p, got %p", db, got)
	}
}

func TestCache_ClosedStateOperations(t *testing.T) {
	tmp := t.TempDir()
	dbName := "closed_cache_test"

	c := NewCache(1 * time.Minute)
	_ = c.Close()

	// Has on closed cache
	if got := c.Has(dbName); got != nil {
		t.Fatalf("expected Has on closed cache to return nil, got %v", got)
	}

	// Get on closed cache
	if _, err := c.Get(dbName); err != ErrCacheClosed {
		t.Fatalf("expected ErrCacheClosed on Get, got %v", err)
	}

	// GetOrOpen on closed cache
	if _, err := c.GetOrOpen(dbName, WithDbFolder(tmp)); err != ErrCacheClosed {
		t.Fatalf("expected ErrCacheClosed on GetOrOpen, got %v", err)
	}

	// Set on closed cache
	if ok := c.Set(dbName, nil); ok {
		t.Fatal("expected Set on closed cache to return false")
	}
}

func TestOpenDB_WithLog(t *testing.T) {
	tmp := t.TempDir()
	dbName := "log_test"

	// Open with WithLog(true)
	db, err := OpenDB(dbName, WithDbFolder(tmp), WithDriverName(DriverSQLite), WithLog(true))
	if err != nil {
		t.Fatalf("OpenDB with WithLog failed: %v", err)
	}
	defer db.Close()

	// Execute simple query to ensure query hook does not fail
	var count int
	if err := db.NewSelect().ColumnExpr("1").Scan(context.Background(), &count); err != nil {
		t.Fatalf("query failed with WithLog enabled: %v", err)
	}
}

func TestCache_SingleflightErrorSharing(t *testing.T) {
	tmp := t.TempDir()
	dbName := "err_share_test"

	c := NewCache(10 * time.Minute)
	defer c.Close()

	customErr := fmt.Errorf("custom schema initialization failure")
	concurrency := 20
	var wg sync.WaitGroup
	errs := make([]error, concurrency)

	for i := 0; i < concurrency; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, err := c.GetOrOpen(dbName,
				WithDbFolder(tmp),
				WithDriverName(DriverSQLite),
				WithOnInit(func(d *bun.DB) error {
					// Simulate latency during initialization failure
					time.Sleep(25 * time.Millisecond)
					return customErr
				}),
			)
			errs[idx] = err
		}(i)
	}

	wg.Wait()

	for i := 0; i < concurrency; i++ {
		if errs[i] == nil {
			t.Fatalf("goroutine %d expected error, got nil", i)
		}
		// Every single goroutine (both opener and waiters) must have customErr in its error chain
		if !errors.Is(errs[i], customErr) {
			t.Fatalf("goroutine %d error does not contain customErr: %v", i, errs[i])
		}
	}
}

func TestCache_UseConcurrentTransactions(t *testing.T) {
	tmp := t.TempDir()
	c := NewCache(10 * time.Minute)
	defer c.Close()

	tenantCount := 4
	workersPerTenant := 5
	insertsPerWorker := 10

	// Initialize tables in all tenants
	for i := 0; i < tenantCount; i++ {
		tName := fmt.Sprintf("t_%d", i)
		err := c.Use(tName, func(db *bun.DB) error {
			_, err := db.ExecContext(context.Background(), "CREATE TABLE logs (worker INT, val INT)")
			return err
		}, WithDbFolder(tmp), WithDriverName(DriverSQLite))
		if err != nil {
			t.Fatalf("failed to init table for %s: %v", tName, err)
		}
	}

	var wg sync.WaitGroup
	errCh := make(chan error, tenantCount*workersPerTenant)

	for tIdx := 0; tIdx < tenantCount; tIdx++ {
		for wIdx := 0; wIdx < workersPerTenant; wIdx++ {
			wg.Add(1)
			go func(tenantID, workerID int) {
				defer wg.Done()
				tName := fmt.Sprintf("t_%d", tenantID)

				for ins := 0; ins < insertsPerWorker; ins++ {
					err := c.Use(tName, func(db *bun.DB) error {
						ctx := context.Background()
						tx, err := NewTransact(ctx, db)
						if err != nil {
							return err
						}

						return tx.Transaction(nil, func(txCtx context.Context) error {
							_, err := tx.Db().ExecContext(txCtx, "INSERT INTO logs (worker, val) VALUES (?, ?)", workerID, ins)
							return err
						})
					}, WithDbFolder(tmp), WithDriverName(DriverSQLite))

					if err != nil {
						errCh <- fmt.Errorf("tenant %d worker %d failed: %w", tenantID, workerID, err)
						return
					}
				}
			}(tIdx, wIdx)
		}
	}

	wg.Wait()
	close(errCh)

	for err := range errCh {
		t.Errorf("concurrent transaction error: %v", err)
	}

	// Verify counts in each tenant
	expectedRows := workersPerTenant * insertsPerWorker
	for i := 0; i < tenantCount; i++ {
		tName := fmt.Sprintf("t_%d", i)
		var count int
		err := c.Use(tName, func(db *bun.DB) error {
			return db.NewSelect().Table("logs").ColumnExpr("COUNT(*)").Scan(context.Background(), &count)
		}, WithDbFolder(tmp))
		if err != nil {
			t.Fatalf("failed to query count for %s: %v", tName, err)
		}
		if count != expectedRows {
			t.Fatalf("tenant %s expected %d rows, got %d", tName, expectedRows, count)
		}
	}
}

