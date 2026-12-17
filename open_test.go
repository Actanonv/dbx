package dbx

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type stubEvent struct {
	kind       string // "begin", "exec", "query", "commit", "rollback"
	query      string
	args       []any
	readOnly   bool
	ctxDeadErr error
}

// stubDriver is an in-memory database/sql/driver used to test dbx with zero
// third-party driver dependencies.
type stubDriver struct {
	mu          sync.Mutex
	events      []stubEvent
	exists      bool
	failExecSub string
	failExecErr error
	queryCols   []string
	queryRows   [][]driver.Value
}

func (d *stubDriver) reset() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.events = nil
	d.exists = false
	d.failExecSub = ""
	d.failExecErr = nil
	d.queryCols = nil
	d.queryRows = nil
}

func (d *stubDriver) snapshotEvents() []stubEvent {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]stubEvent, len(d.events))
	copy(out, d.events)
	return out
}

func (d *stubDriver) record(ev stubEvent) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.events = append(d.events, ev)
}

func (d *stubDriver) Open(name string) (driver.Conn, error) {
	return &stubConn{drv: d}, nil
}

type stubConn struct {
	drv *stubDriver
}

var (
	_ driver.Conn           = (*stubConn)(nil)
	_ driver.Pinger         = (*stubConn)(nil)
	_ driver.ExecerContext  = (*stubConn)(nil)
	_ driver.QueryerContext = (*stubConn)(nil)
	_ driver.ConnBeginTx    = (*stubConn)(nil)
)

func (c *stubConn) Prepare(query string) (driver.Stmt, error) {
	return nil, errors.New("stubConn: Prepare not supported")
}

func (c *stubConn) Close() error              { return nil }
func (c *stubConn) Begin() (driver.Tx, error) { return c.BeginTx(context.Background(), driver.TxOptions{}) }
func (c *stubConn) Ping(ctx context.Context) error {
	return ctx.Err()
}

func (c *stubConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	c.drv.record(stubEvent{
		kind:     "begin",
		readOnly: opts.ReadOnly,
	})
	return &stubTx{drv: c.drv}, nil
}

func (c *stubConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	vals := make([]any, len(args))
	for i, a := range args {
		vals[i] = a.Value
	}
	c.drv.record(stubEvent{
		kind:       "exec",
		query:      query,
		args:       vals,
		ctxDeadErr: ctx.Err(),
	})

	c.drv.mu.Lock()
	sub := c.drv.failExecSub
	ferr := c.drv.failExecErr
	c.drv.mu.Unlock()
	if sub != "" && strings.Contains(query, sub) && ferr != nil {
		return nil, ferr
	}
	return driver.RowsAffected(1), nil
}

func (c *stubConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	vals := make([]any, len(args))
	for i, a := range args {
		vals[i] = a.Value
	}
	c.drv.mu.Lock()
	c.drv.events = append(c.drv.events, stubEvent{
		kind:  "query",
		query: query,
		args:  vals,
	})
	exists := c.drv.exists
	cols := c.drv.queryCols
	rows := c.drv.queryRows
	c.drv.mu.Unlock()

	if len(cols) > 0 {
		return &stubRows{cols: cols, rows: rows}, nil
	}
	return &stubRows{
		cols: []string{"exists"},
		rows: [][]driver.Value{{exists}},
	}, nil
}

type stubTx struct {
	drv *stubDriver
}

func (t *stubTx) Commit() error {
	t.drv.record(stubEvent{kind: "commit"})
	return nil
}

func (t *stubTx) Rollback() error {
	t.drv.record(stubEvent{kind: "rollback"})
	return nil
}

type stubRows struct {
	cols []string
	rows [][]driver.Value
	idx  int
}

func (r *stubRows) Columns() []string { return r.cols }
func (r *stubRows) Close() error      { return nil }
func (r *stubRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.idx])
	r.idx++
	return nil
}

var (
	pgStub     = &stubDriver{}
	mysqlStub  = &stubDriver{}
	sqliteStub = &stubDriver{}
	txStub     = &stubDriver{}
)

func init() {
	sql.Register("stub_pgx", pgStub)
	sql.Register("stub_mysql", mysqlStub)
	sql.Register("stub_sqlite", sqliteStub)
	sql.Register("stub_tx", txStub)
}

func openStubDB(t *testing.T, drvName DriverName, stub *stubDriver) *DB {
	t.Helper()
	stub.reset()
	raw, err := sql.Open(string(drvName), "dsn")
	if err != nil {
		t.Fatalf("sql.Open(%s) failed: %v", drvName, err)
	}
	t.Cleanup(func() { _ = raw.Close() })

	db, err := Wrap(raw, drvName)
	if err != nil {
		t.Fatalf("Wrap(%s) failed: %v", drvName, err)
	}
	return db
}

func TestDriverHelpers(t *testing.T) {
	if !IsSQLite(DriverSQLite) || !IsSQLite(DriverSQLiteMc) {
		t.Fatal("expected IsSQLite to match DriverSQLite and DriverSQLiteMc")
	}
	if IsSQLite(DriverPgx) || IsSQLite(DriverMySQL) {
		t.Fatal("expected IsSQLite to be false for Postgres/MySQL")
	}

	if !IsPostgres(DriverPgx) || !IsPostgres(DriverPgxV5) || !IsPostgres(DriverPostgres) {
		t.Fatal("expected IsPostgres to match pgx, pgx/v5, and postgres")
	}
	if IsPostgres(DriverSQLite) || IsPostgres(DriverMySQL) {
		t.Fatal("expected IsPostgres to be false for SQLite/MySQL")
	}

	if !IsMySQL(DriverMySQL) {
		t.Fatal("expected IsMySQL to match DriverMySQL")
	}
	if IsMySQL(DriverPgx) || IsMySQL(DriverSQLite) {
		t.Fatal("expected IsMySQL to be false for Postgres/SQLite")
	}
}

func TestDbFilePath(t *testing.T) {
	tmp := t.TempDir()
	tests := []struct {
		name     string
		dbName   string
		dbFolder string
		wantName string
	}{
		{"with db folder", "test", tmp, "test.db"},
		{"without db folder", "test", "", "test.db"},
		{"with explicit extension", "custom.db", tmp, "custom.db"},
		{"with subfolder path", "nested/tenant", tmp, "tenant.db"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := DbFilePath(tt.dbName, tt.dbFolder)
			if err != nil {
				t.Fatalf("DbFilePath() unexpected error: %v", err)
			}
			if !strings.HasSuffix(got, tt.wantName) {
				t.Errorf("DbFilePath() = %v, want suffix %v", got, tt.wantName)
			}
		})
	}
}

func TestDbFilePathSharded(t *testing.T) {
	tmp := t.TempDir()

	path1, err := DbFilePathSharded("tenant_123", tmp)
	if err != nil {
		t.Fatalf("DbFilePathSharded failed: %v", err)
	}

	rel, err := filepath.Rel(tmp, path1)
	if err != nil {
		t.Fatalf("filepath.Rel failed: %v", err)
	}

	parts := strings.Split(rel, string(filepath.Separator))
	if len(parts) != 3 {
		t.Fatalf("expected 3 path components (<h1>/<h2>/<file>), got %d: %v", len(parts), parts)
	}
	if parts[2] != "tenant_123.db" {
		t.Fatalf("expected filename tenant_123.db, got %s", parts[2])
	}

	path2, err := DbFilePathSharded("tenant_123", tmp)
	if err != nil {
		t.Fatalf("second call failed: %v", err)
	}
	if path1 != path2 {
		t.Fatalf("expected deterministic paths, got %s and %s", path1, path2)
	}
}

func TestBuildDSN(t *testing.T) {
	tmp := t.TempDir()

	t.Run("sqlite mattn", func(t *testing.T) {
		dsn, err := BuildDSN("app", WithDbFolder(tmp), WithDriverName(DriverSQLite))
		if err != nil {
			t.Fatalf("BuildDSN failed: %v", err)
		}
		if !strings.HasPrefix(dsn, "file:") || !strings.Contains(dsn, "_journal_mode=WAL") {
			t.Errorf("unexpected DSN for SQLite: %s", dsn)
		}
	})

	t.Run("sqlite sharded", func(t *testing.T) {
		dsn, err := BuildDSN("app", WithDbFolder(tmp), WithDriverName(DriverSQLite), WithPathSharding(true))
		if err != nil {
			t.Fatalf("BuildDSN failed: %v", err)
		}
		expected, _ := DbFilePathSharded("app", tmp)
		if !strings.HasPrefix(dsn, "file:"+expected+"?") {
			t.Errorf("unexpected sharded DSN: %s (expected prefix file:%s?)", dsn, expected)
		}
	})

	t.Run("sqlite modernc", func(t *testing.T) {
		dsn, err := BuildDSN("app", WithDbFolder(tmp), WithDriverName(DriverSQLiteMc))
		if err != nil {
			t.Fatalf("BuildDSN failed: %v", err)
		}
		if !strings.HasPrefix(dsn, "file:") || !strings.Contains(dsn, "_pragma=journal_mode(WAL)") {
			t.Errorf("unexpected DSN for modernc SQLite: %s", dsn)
		}
	})

	for _, drv := range []DriverName{DriverPgx, DriverPgxV5, DriverPostgres} {
		t.Run("postgres "+string(drv), func(t *testing.T) {
			orig := "postgres://user:pass@localhost:5432/mydb?sslmode=disable"
			dsn, err := BuildDSN(orig, WithDriverName(drv))
			if err != nil {
				t.Fatalf("BuildDSN failed: %v", err)
			}
			if dsn != orig {
				t.Errorf("BuildDSN() = %s; want %s", dsn, orig)
			}
		})
	}

	t.Run("mysql", func(t *testing.T) {
		orig := "user:pass@tcp(localhost:3306)/mydb?parseTime=true"
		dsn, err := BuildDSN(orig, WithDriverName(DriverMySQL))
		if err != nil {
			t.Fatalf("BuildDSN failed: %v", err)
		}
		if dsn != orig {
			t.Errorf("BuildDSN() = %s; want %s", dsn, orig)
		}
	})
}

func TestOpen_PoolDefaultsExplicitZeroAndOnInit(t *testing.T) {
	sqliteOpt := resolveOpenOptions(WithDriverName(DriverSQLite))
	if sqliteOpt.maxOpenConns != 1 || sqliteOpt.maxIdleConns != 1 || sqliteOpt.connMaxIdleTime != 15*time.Minute || sqliteOpt.connMaxLifetime != 0 || sqliteOpt.dbFolder != "./data" {
		t.Fatalf("unexpected SQLite defaults: %+v", sqliteOpt)
	}

	opt := resolveOpenOptions(WithDriverName(DriverPgx))
	if opt.maxOpenConns != 10 || opt.maxIdleConns != 2 || opt.connMaxIdleTime != 5*time.Minute || opt.connMaxLifetime != 30*time.Minute {
		t.Fatalf("unexpected non-SQLite defaults: %+v", opt)
	}

	optZero := resolveOpenOptions(
		WithDriverName(DriverPgx),
		WithConnMaxLifetime(0),
		WithConnMaxIdleTime(0),
		WithMaxOpenConns(25),
		WithMaxIdleConns(5),
		WithDbFolder(""),
	)
	if optZero.connMaxLifetime != 0 || optZero.connMaxIdleTime != 0 || optZero.maxOpenConns != 25 || optZero.maxIdleConns != 5 {
		t.Fatalf("explicit zero options should not be overwritten: %+v", optZero)
	}

	ctx := context.Background()
	t.Run("Open success with OnInit", func(t *testing.T) {
		pgStub.reset()
		initCalled := false
		db, err := Open(ctx, "postgres://stub",
			WithDriverName("stub_pgx"),
			WithOnInit(func(c context.Context, d *DB) error {
				initCalled = true
				_, err := d.ExecContext(c, "CREATE TABLE IF NOT EXISTS users (id INT)")
				return err
			}),
		)
		if err != nil {
			t.Fatalf("Open stub_pgx failed: %v", err)
		}
		defer db.Close()

		if !initCalled {
			t.Fatal("expected OnInit to be called")
		}
		if db.Driver() != "stub_pgx" {
			t.Fatalf("Driver() = %s; want stub_pgx", db.Driver())
		}
		if db.SQL().Stats().MaxOpenConnections != 10 {
			t.Fatalf("expected MaxOpenConnections=10, got %d", db.SQL().Stats().MaxOpenConnections)
		}
	})

	t.Run("Open OnInit failure", func(t *testing.T) {
		sentinel := errors.New("init failed")
		db, err := Open(ctx, "postgres://stub",
			WithDriverName("stub_pgx"),
			WithOnInit(func(c context.Context, d *DB) error {
				return sentinel
			}),
		)
		if !errors.Is(err, sentinel) {
			if db != nil {
				_ = db.Close()
			}
			t.Fatalf("expected %v, got %v", sentinel, err)
		}
	})
}

func TestOpen_InvalidDriver(t *testing.T) {
	_, err := Open(context.Background(), "ignored", WithDriverName("nonexistent_driver"))
	if err == nil {
		t.Fatal("expected error for invalid driver")
	}
}

func TestWrap(t *testing.T) {
	t.Run("nil sql.DB", func(t *testing.T) {
		if _, err := Wrap(nil, DriverPgx); err == nil {
			t.Fatal("expected error when wrapping nil *sql.DB")
		}
	})

	t.Run("preserves caller pool settings unless overridden", func(t *testing.T) {
		raw, err := sql.Open("stub_pgx", "dsn")
		if err != nil {
			t.Fatalf("sql.Open failed: %v", err)
		}
		defer raw.Close()

		raw.SetMaxOpenConns(42)
		db, err := Wrap(raw, DriverPgx)
		if err != nil {
			t.Fatalf("Wrap failed: %v", err)
		}
		if db.Driver() != DriverPgx {
			t.Fatalf("Driver() = %s; want %s", db.Driver(), DriverPgx)
		}
		if db.SQL().Stats().MaxOpenConnections != 42 {
			t.Fatalf("expected preserved MaxOpenConnections=42, got %d", db.SQL().Stats().MaxOpenConnections)
		}

		db2, err := Wrap(raw, DriverPgx,
			WithDriverName(DriverPostgres),
			WithMaxOpenConns(7),
			WithMaxIdleConns(3),
			WithConnMaxIdleTime(time.Minute),
			WithConnMaxLifetime(time.Hour),
		)
		if err != nil {
			t.Fatalf("Wrap override failed: %v", err)
		}
		if db2.Driver() != DriverPostgres {
			t.Fatalf("Driver() = %s; want %s", db2.Driver(), DriverPostgres)
		}
		if db2.SQL().Stats().MaxOpenConnections != 7 {
			t.Fatalf("expected overridden MaxOpenConnections=7, got %d", db2.SQL().Stats().MaxOpenConnections)
		}
	})

	t.Run("onInit error does not close caller sql.DB", func(t *testing.T) {
		raw, err := sql.Open("stub_pgx", "dsn")
		if err != nil {
			t.Fatalf("sql.Open failed: %v", err)
		}
		defer raw.Close()

		sentinel := errors.New("init err")
		_, err = Wrap(raw, DriverPgx, WithOnInit(func(ctx context.Context, db *DB) error {
			return sentinel
		}))
		if !errors.Is(err, sentinel) {
			t.Fatalf("expected %v, got %v", sentinel, err)
		}
		if pingErr := raw.Ping(); pingErr != nil {
			t.Fatalf("expected caller sql.DB to remain open, got ping error: %v", pingErr)
		}
	})
}

func TestTableExists(t *testing.T) {
	ctx := context.Background()

	t.Run("postgres query and placeholder", func(t *testing.T) {
		db := openStubDB(t, "stub_pgx", pgStub)
		pgStub.exists = true
		got, err := TableExists(ctx, db, DriverPgx, `"public.users"`)
		if err != nil {
			t.Fatalf("TableExists postgres failed: %v", err)
		}
		if !got {
			t.Fatal("expected true from stub_pgx")
		}

		evs := pgStub.snapshotEvents()
		if len(evs) != 1 || evs[0].query != "SELECT to_regclass($1) IS NOT NULL" {
			t.Fatalf("unexpected postgres query: %+v", evs)
		}
		if len(evs[0].args) != 1 || evs[0].args[0] != "public.users" {
			t.Fatalf("unexpected postgres args: %+v", evs[0].args)
		}
	})

	t.Run("mysql query and placeholder", func(t *testing.T) {
		db := openStubDB(t, "stub_mysql", mysqlStub)
		mysqlStub.exists = false
		got, err := TableExists(ctx, db, DriverMySQL, "`users`")
		if err != nil {
			t.Fatalf("TableExists mysql failed: %v", err)
		}
		if got {
			t.Fatal("expected false from stub_mysql")
		}

		evs := mysqlStub.snapshotEvents()
		want := "SELECT EXISTS(SELECT 1 FROM information_schema.tables WHERE table_schema = DATABASE() AND table_name = ?)"
		if len(evs) != 1 || evs[0].query != want {
			t.Fatalf("unexpected mysql query: %+v", evs)
		}
		if len(evs[0].args) != 1 || evs[0].args[0] != "users" {
			t.Fatalf("unexpected mysql args: %+v", evs[0].args)
		}
	})

	t.Run("sqlite query and placeholder", func(t *testing.T) {
		db := openStubDB(t, "stub_sqlite", sqliteStub)
		sqliteStub.exists = true
		got, err := TableExists(ctx, db, DriverSQLite, "'items'")
		if err != nil {
			t.Fatalf("TableExists sqlite failed: %v", err)
		}
		if !got {
			t.Fatal("expected true from stub_sqlite")
		}

		evs := sqliteStub.snapshotEvents()
		want := "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name = ?)"
		if len(evs) != 1 || evs[0].query != want {
			t.Fatalf("unexpected sqlite query: %+v", evs)
		}
		if len(evs[0].args) != 1 || evs[0].args[0] != "items" {
			t.Fatalf("unexpected sqlite args: %+v", evs[0].args)
		}
	})

	t.Run("DB.TableExists and errors", func(t *testing.T) {
		var nilDB *DB
		if _, err := nilDB.TableExists(ctx, "items"); err == nil {
			t.Fatal("expected error for nil *DB")
		}
		if _, err := TableExists(ctx, nil, DriverSQLite, "items"); err == nil {
			t.Fatal("expected error for nil DBTX")
		}
		db := openStubDB(t, "stub_sqlite", sqliteStub)
		if _, err := db.TableExists(ctx, "items"); err == nil {
			t.Fatal("expected error for unsupported driver 'stub_sqlite'")
		}
	})
}
