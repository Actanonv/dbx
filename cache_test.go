package dbx

import (
	"context"
	"testing"
	"time"

	"github.com/uptrace/bun"
)

func TestCache_Cleanup(t *testing.T) {
	tmp := t.TempDir()
	dbName := "cleanup_test"

	inactive := 300 * time.Millisecond
	c := NewCache(inactive)
	defer c.Close()

	db, err := c.GetOrOpen(dbName, WithDbFolder(tmp), WithDriverName(DriverSQLite))
	if err != nil {
		t.Fatalf("GetOrOpen failed: %v", err)
	}

	if c.Has(dbName) == nil {
		t.Fatal("DB should be in cache")
	}

	// Wait for cleanup to happen
	// Cleanup runs every inactive/10, but at least 1s.
	// Since we set inactive to 300ms, the ticker is 1s.
	time.Sleep(1500 * time.Millisecond)

	if c.Has(dbName) != nil {
		t.Fatal("DB should have been cleaned up")
	}

	// Check if DB is closed
	err = db.Ping()
	if err == nil {
		t.Fatal("DB should be closed after cleanup")
	}
}

func TestCache_CloseClosesDBs(t *testing.T) {
	tmp := t.TempDir()
	dbName := "close_test"

	c := NewCache(30 * time.Minute)
	db, err := c.GetOrOpen(dbName, WithDbFolder(tmp), WithDriverName(DriverSQLite))
	if err != nil {
		t.Fatalf("GetOrOpen failed: %v", err)
	}

	err = c.Close()
	if err != nil {
		t.Fatalf("Close failed: %v", err)
	}

	// After cache is closed, the DB should also be closed.
	err = db.Ping()
	if err == nil {
		t.Fatal("DB should be closed after cache Close")
	}
}

func TestCache_GetUpdatesLastAccessed(t *testing.T) {
	tmp := t.TempDir()
	dbName := "access_test"

	inactive := 1500 * time.Millisecond // 1s ticker
	c := NewCache(inactive)
	defer c.Close()

	_, err := c.GetOrOpen(dbName, WithDbFolder(tmp), WithDriverName(DriverSQLite))
	if err != nil {
		t.Fatalf("GetOrOpen failed: %v", err)
	}

	// 0s: Set (lastAccess=0s)
	// 1s: Ticker (since=1s < 1.5s, NO cleanup)
	time.Sleep(1200 * time.Millisecond)

	// 1.2s: Access it
	_, _ = c.Get(dbName)

	// 2s: Ticker (since=0.8s < 1.5s, NO cleanup)
	time.Sleep(1200 * time.Millisecond)

	// 2.4s: Should still be there
	if c.Has(dbName) == nil {
		t.Fatal("DB should still be in cache because of Get access")
	}

	// 3s: Ticker (since=1.8s > 1.5s, CLEANUP)
	time.Sleep(1200 * time.Millisecond)
	if c.Has(dbName) != nil {
		t.Fatal("DB should have been cleaned up after inactivity")
	}
}

func TestCache_Delete(t *testing.T) {
	tmp := t.TempDir()
	dbName := "delete_test"

	c := NewCache(10 * time.Minute)
	defer c.Close()

	db, err := c.GetOrOpen(dbName, WithDbFolder(tmp), WithDriverName(DriverSQLite))
	if err != nil {
		t.Fatalf("GetOrOpen failed: %v", err)
	}

	if c.Has(dbName) == nil {
		t.Fatal("expected DB in cache")
	}

	// Delete existing DB
	if err := c.Delete(dbName); err != nil {
		t.Fatalf("Delete failed: %v", err)
	}

	// Verify evicted from cache
	if c.Has(dbName) != nil {
		t.Fatal("expected DB to be removed from cache after Delete")
	}

	// Verify DB is closed
	if err := db.Ping(); err == nil {
		t.Fatal("expected DB connection to be closed after Delete")
	}

	// Idempotent Delete on non-existing key
	if err := c.Delete("non_existing_key"); err != nil {
		t.Fatalf("expected nil error deleting non-existent key, got: %v", err)
	}

	// Delete on closed cache
	_ = c.Close()
	if err := c.Delete(dbName); err != ErrCacheClosed {
		t.Fatalf("expected ErrCacheClosed on closed cache Delete, got: %v", err)
	}
}

func TestCache_WithOnInit(t *testing.T) {
	tmp := t.TempDir()
	c := NewCache(10 * time.Minute)
	defer c.Close()

	ctx := context.Background()
	dbName := "tenant_with_schema"

	db, err := c.GetOrOpen(dbName,
		WithDbFolder(tmp),
		WithDriverName(DriverSQLite),
		WithOnInit(func(d *bun.DB) error {
			_, err := d.ExecContext(ctx, "CREATE TABLE tenant_configs (key TEXT PRIMARY KEY, val TEXT)")
			return err
		}),
	)
	if err != nil {
		t.Fatalf("GetOrOpen with OnInit failed: %v", err)
	}

	exists, err := TableExists(ctx, db, "tenant_configs")
	if err != nil || !exists {
		t.Fatalf("expected tenant_configs table to exist: %v", err)
	}

	// Subsequent GetOrOpen gets cached connection
	cachedDB, err := c.GetOrOpen(dbName, WithDbFolder(tmp))
	if err != nil {
		t.Fatalf("subsequent GetOrOpen failed: %v", err)
	}
	if cachedDB != db {
		t.Fatalf("expected cached DB instance to match original")
	}
}

func TestCache_Use_Success(t *testing.T) {
	tmp := t.TempDir()
	c := NewCache(10 * time.Minute)
	defer c.Close()

	ctx := context.Background()
	dbName := "use_test"

	err := c.Use(dbName, func(db *bun.DB) error {
		_, err := db.ExecContext(ctx, "CREATE TABLE test_items (id INT, val TEXT)")
		if err != nil {
			return err
		}
		_, err = db.ExecContext(ctx, "INSERT INTO test_items VALUES (1, 'hello')")
		return err
	}, WithDbFolder(tmp), WithDriverName(DriverSQLite))
	if err != nil {
		t.Fatalf("c.Use failed: %v", err)
	}

	// Test WithDB alias
	var count int
	err = c.WithDB(dbName, func(db *bun.DB) error {
		return db.NewSelect().Table("test_items").ColumnExpr("COUNT(*)").Scan(ctx, &count)
	}, WithDbFolder(tmp))
	if err != nil {
		t.Fatalf("c.WithDB failed: %v", err)
	}
	if count != 1 {
		t.Fatalf("expected count 1, got %d", count)
	}
}

func TestCache_Use_InFlightDuringCleanup(t *testing.T) {
	tmp := t.TempDir()
	inactive := 300 * time.Millisecond
	c := NewCache(inactive)
	defer c.Close()

	dbName := "inflight_cleanup"
	ctx := context.Background()

	inFlightStarted := make(chan struct{})
	inFlightDone := make(chan error, 1)

	go func() {
		err := c.Use(dbName, func(db *bun.DB) error {
			// Initialize table
			if _, err := db.ExecContext(ctx, "CREATE TABLE test (v INT)"); err != nil {
				return err
			}
			close(inFlightStarted)

			// Simulate slow in-flight operation exceeding inactive duration
			time.Sleep(1200 * time.Millisecond)

			// Query database while Cleanup is happening / has happened
			_, err := db.ExecContext(ctx, "INSERT INTO test VALUES (42)")
			return err
		}, WithDbFolder(tmp), WithDriverName(DriverSQLite))
		inFlightDone <- err
	}()

	<-inFlightStarted

	// Wait past inactive duration to let background Cleanup sweep evict the entry from map
	time.Sleep(1500 * time.Millisecond)

	// Verify that cache has evicted it from lookup map
	if c.Has(dbName) != nil {
		t.Fatal("expected entry to be evicted from cache lookup map by Cleanup")
	}

	// Verify in-flight query finished without failure
	if err := <-inFlightDone; err != nil {
		t.Fatalf("in-flight operation failed during cleanup: %v", err)
	}
}

func TestCache_Use_InFlightDuringDelete(t *testing.T) {
	tmp := t.TempDir()
	c := NewCache(10 * time.Minute)
	defer c.Close()

	dbName := "inflight_delete"
	ctx := context.Background()

	inFlightStarted := make(chan struct{})
	inFlightDone := make(chan error, 1)

	var capturedDB *bun.DB

	go func() {
		err := c.Use(dbName, func(db *bun.DB) error {
			capturedDB = db
			if _, err := db.ExecContext(ctx, "CREATE TABLE test_del (v INT)"); err != nil {
				return err
			}
			close(inFlightStarted)

			// Simulate work
			time.Sleep(200 * time.Millisecond)

			// Query after Delete has executed
			_, err := db.ExecContext(ctx, "INSERT INTO test_del VALUES (99)")
			return err
		}, WithDbFolder(tmp), WithDriverName(DriverSQLite))
		inFlightDone <- err
	}()

	<-inFlightStarted

	// Delete while Use is in-flight
	if err := c.Delete(dbName); err != nil {
		t.Fatalf("Delete failed: %v", err)
	}

	// Lookup returns nil
	if c.Has(dbName) != nil {
		t.Fatal("expected DB to be removed from cache map immediately after Delete")
	}

	// In-flight query completes safely
	if err := <-inFlightDone; err != nil {
		t.Fatalf("in-flight query failed after Delete: %v", err)
	}

	// Wait for background deferred close
	time.Sleep(50 * time.Millisecond)

	// Now the DB connection should be closed
	if err := capturedDB.Ping(); err == nil {
		t.Fatal("expected DB to be closed after Use finished on deleted entry")
	}
}

func TestCache_AcquireAndRelease(t *testing.T) {
	tmp := t.TempDir()
	c := NewCache(10 * time.Minute)
	defer c.Close()

	dbName := "acquire_test"
	db, release, err := c.Acquire(dbName, WithDbFolder(tmp), WithDriverName(DriverSQLite))
	if err != nil {
		t.Fatalf("Acquire failed: %v", err)
	}
	if db == nil || release == nil {
		t.Fatal("expected non-nil db and release func")
	}

	// Delete while acquired
	_ = c.Delete(dbName)

	// DB is still usable
	if err := db.Ping(); err != nil {
		t.Fatalf("ping failed while acquired: %v", err)
	}

	// Release pin
	release()

	time.Sleep(50 * time.Millisecond)

	// Now DB should be closed
	if err := db.Ping(); err == nil {
		t.Fatal("expected DB to be closed after release on deleted entry")
	}
}

func TestCache_LRUCapacityBound(t *testing.T) {
	tmp := t.TempDir()
	capacity := 2
	c := NewCache(10*time.Minute, WithCapacity(capacity))
	defer c.Close()

	// Open tenant 1
	db1, err := c.GetOrOpen("tenant_1", WithDbFolder(tmp), WithDriverName(DriverSQLite))
	if err != nil {
		t.Fatalf("failed to open tenant_1: %v", err)
	}

	// Open tenant 2
	_, err = c.GetOrOpen("tenant_2", WithDbFolder(tmp), WithDriverName(DriverSQLite))
	if err != nil {
		t.Fatalf("failed to open tenant_2: %v", err)
	}

	// Both should be in cache
	if c.Has("tenant_1") == nil || c.Has("tenant_2") == nil {
		t.Fatal("expected tenant_1 and tenant_2 in cache")
	}

	// Access tenant 1 to make tenant 2 the oldest
	_, _ = c.Get("tenant_1")

	// Open tenant 3 -> should evict tenant_2 (least recently used)
	_, err = c.GetOrOpen("tenant_3", WithDbFolder(tmp), WithDriverName(DriverSQLite))
	if err != nil {
		t.Fatalf("failed to open tenant_3: %v", err)
	}

	if c.Has("tenant_1") == nil {
		t.Fatal("expected tenant_1 to still be in cache")
	}
	if c.Has("tenant_3") == nil {
		t.Fatal("expected tenant_3 to be in cache")
	}
	if c.Has("tenant_2") != nil {
		t.Fatal("expected tenant_2 to have been evicted due to LRU capacity bound")
	}

	// Open tenant 4 -> should evict tenant_1
	_, err = c.GetOrOpen("tenant_4", WithDbFolder(tmp), WithDriverName(DriverSQLite))
	if err != nil {
		t.Fatalf("failed to open tenant_4: %v", err)
	}

	if c.Has("tenant_1") != nil {
		t.Fatal("expected tenant_1 to have been evicted")
	}

	time.Sleep(50 * time.Millisecond)
	if err := db1.Ping(); err == nil {
		t.Fatal("expected evicted db1 to be closed")
	}
}

func TestCache_LRUWithPinnedConnection(t *testing.T) {
	tmp := t.TempDir()
	// Capacity of 1
	c := NewCache(10*time.Minute, WithCapacity(1))
	defer c.Close()

	// Pin tenant 1 via Acquire
	db1, release1, err := c.Acquire("pinned_tenant", WithDbFolder(tmp), WithDriverName(DriverSQLite))
	if err != nil {
		t.Fatalf("Acquire failed: %v", err)
	}
	defer release1()

	// Open tenant 2 -> because tenant 1 is pinned, capacity allows temporary overflow
	_, err = c.GetOrOpen("second_tenant", WithDbFolder(tmp), WithDriverName(DriverSQLite))
	if err != nil {
		t.Fatalf("GetOrOpen second_tenant failed: %v", err)
	}

	if c.Has("pinned_tenant") == nil || c.Has("second_tenant") == nil {
		t.Fatal("expected both tenants in cache during pinned overflow")
	}

	if err := db1.Ping(); err != nil {
		t.Fatalf("pinned db1 should still be open: %v", err)
	}
}


