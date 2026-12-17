package dbx

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// DriverName represents a supported database/sql driver identifier.
// Consumer applications must register their chosen driver via blank import
// (e.g. `_ "github.com/jackc/pgx/v5/stdlib"`, `_ "github.com/go-sql-driver/mysql"`,
// `_ "github.com/mattn/go-sqlite3"`, or `_ "modernc.org/sqlite"`).
type DriverName string

const (
	// DriverSQLite is the cgo SQLite driver identifier ("sqlite3", github.com/mattn/go-sqlite3).
	DriverSQLite DriverName = "sqlite3"
	// DriverSQLiteMc is the pure-Go SQLite driver identifier ("sqlite", modernc.org/sqlite).
	DriverSQLiteMc DriverName = "sqlite"
	// DriverPgx is the pgx/v5 stdlib PostgreSQL driver identifier ("pgx", github.com/jackc/pgx/v5/stdlib).
	DriverPgx DriverName = "pgx"
	// DriverPgxV5 is the pgx/v5 stdlib alias driver identifier ("pgx/v5", github.com/jackc/pgx/v5/stdlib).
	DriverPgxV5 DriverName = "pgx/v5"
	// DriverPostgres is the lib/pq PostgreSQL driver identifier ("postgres", github.com/lib/pq).
	DriverPostgres DriverName = "postgres"
	// DriverMySQL is the MySQL driver identifier ("mysql", github.com/go-sql-driver/mysql).
	DriverMySQL DriverName = "mysql"
)

// IsSQLite returns true if dn identifies a supported SQLite driver.
func IsSQLite(dn DriverName) bool {
	return dn == DriverSQLite || dn == DriverSQLiteMc
}

// IsPostgres returns true if dn identifies a supported PostgreSQL driver.
func IsPostgres(dn DriverName) bool {
	return dn == DriverPgx || dn == DriverPgxV5 || dn == DriverPostgres
}

// IsMySQL returns true if dn identifies a supported MySQL driver.
func IsMySQL(dn DriverName) bool {
	return dn == DriverMySQL
}

// Options holds configuration settings for opening or wrapping database connections.
type Options struct {
	driverName   DriverName
	dbFolder     string
	pathSharding bool

	maxOpenConns       int
	hasMaxOpenConns    bool
	maxIdleConns       int
	hasMaxIdleConns    bool
	connMaxIdleTime    time.Duration
	hasConnMaxIdleTime bool
	connMaxLifetime    time.Duration
	hasConnMaxLifetime bool

	onInit func(ctx context.Context, db *DB) error
}

// Option is a functional option for configuring Open, Wrap, and BuildDSN.
type Option func(*Options)

// WithDriverName specifies the database driver to use (default: DriverSQLite for Open/BuildDSN).
func WithDriverName(dn DriverName) Option {
	return func(opt *Options) {
		opt.driverName = dn
	}
}

// WithDbFolder specifies the directory where SQLite database files are stored (default: "./data").
func WithDbFolder(folder string) Option {
	return func(opt *Options) {
		if folder == "" {
			opt.dbFolder = ""
			return
		}
		opt.dbFolder = filepath.Clean(folder)
	}
}

// WithPathSharding enables or disables 2-level directory sharding based on the SHA-256 hash
// of the SQLite database name (<dbFolder>/<hash[0:2]>/<hash[2:4]>/<name>.db).
func WithPathSharding(enabled bool) Option {
	return func(opt *Options) {
		opt.pathSharding = enabled
	}
}

// WithMaxOpenConns sets the maximum number of open connections in the pool.
func WithMaxOpenConns(n int) Option {
	return func(opt *Options) {
		opt.maxOpenConns = n
		opt.hasMaxOpenConns = true
	}
}

// WithMaxIdleConns sets the maximum number of idle connections in the pool.
func WithMaxIdleConns(n int) Option {
	return func(opt *Options) {
		opt.maxIdleConns = n
		opt.hasMaxIdleConns = true
	}
}

// WithConnMaxIdleTime sets the maximum amount of time a connection may be idle before being closed.
func WithConnMaxIdleTime(d time.Duration) Option {
	return func(opt *Options) {
		opt.connMaxIdleTime = d
		opt.hasConnMaxIdleTime = true
	}
}

// WithConnMaxLifetime sets the maximum amount of time a connection may be reused.
func WithConnMaxLifetime(d time.Duration) Option {
	return func(opt *Options) {
		opt.connMaxLifetime = d
		opt.hasConnMaxLifetime = true
	}
}

// WithOnInit registers an initialization hook executed after the database connection is verified.
// In Open, if fn returns an error, the underlying *sql.DB is closed and Open returns the error.
func WithOnInit(fn func(ctx context.Context, db *DB) error) Option {
	return func(opt *Options) {
		opt.onInit = fn
	}
}

// DbFilePath converts a database name into a full absolute path to the SQLite database file.
// It ensures that the parent directory exists on disk.
func DbFilePath(name, dbFolder string) (string, error) {
	name = filepath.Clean(name)
	if filepath.Ext(name) == "" {
		name += ".db"
	}

	dbf := filepath.Clean(dbFolder)
	if after, ok := strings.CutPrefix(name, dbf); ok {
		name = strings.TrimPrefix(after, string(filepath.Separator))
	}

	dbFile := filepath.Join(dbf, name)
	dir := filepath.Dir(dbFile)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", fmt.Errorf("dbx: create db directory (%s): %w", dir, err)
	}

	return filepath.Abs(dbFile)
}

// DbFilePathSharded converts a database name into a 2-level directory sharded absolute path
// (e.g. <dbFolder>/e3/b0/<name>.db) based on the SHA-256 hash of the database name.
func DbFilePathSharded(name, dbFolder string) (string, error) {
	name = filepath.Clean(name)
	ext := filepath.Ext(name)
	base := strings.TrimSuffix(filepath.Base(name), ext)
	if ext == "" {
		ext = ".db"
	}

	hash := sha256.Sum256([]byte(base))
	hexStr := hex.EncodeToString(hash[:])

	dbf := filepath.Clean(dbFolder)
	shardedDir := filepath.Join(dbf, hexStr[0:2], hexStr[2:4])
	if err := os.MkdirAll(shardedDir, 0755); err != nil {
		return "", fmt.Errorf("dbx: create sharded db directory (%s): %w", shardedDir, err)
	}

	dbFile := filepath.Join(shardedDir, base+ext)
	return filepath.Abs(dbFile)
}

func resolveOpenOptions(opts ...Option) Options {
	var opt Options
	for _, fn := range opts {
		if fn != nil {
			fn(&opt)
		}
	}

	if opt.driverName == "" {
		opt.driverName = DriverSQLite
	}

	if IsSQLite(opt.driverName) {
		if opt.dbFolder == "" {
			opt.dbFolder = "./data"
		}
		if !opt.hasMaxOpenConns {
			opt.maxOpenConns = 1
		}
		if !opt.hasMaxIdleConns {
			opt.maxIdleConns = 1
		}
		if !opt.hasConnMaxIdleTime {
			opt.connMaxIdleTime = 15 * time.Minute
		}
		if !opt.hasConnMaxLifetime {
			opt.connMaxLifetime = 0
		}
		return opt
	}

	if !opt.hasMaxOpenConns {
		opt.maxOpenConns = 10
	}
	if !opt.hasMaxIdleConns {
		opt.maxIdleConns = 2
	}
	if !opt.hasConnMaxIdleTime {
		opt.connMaxIdleTime = 5 * time.Minute
	}
	if !opt.hasConnMaxLifetime {
		opt.connMaxLifetime = 30 * time.Minute
	}
	return opt
}

func buildDSNWithOptions(name string, opt Options) (string, error) {
	if IsSQLite(opt.driverName) {
		var dbFile string
		var err error
		if opt.pathSharding {
			dbFile, err = DbFilePathSharded(name, opt.dbFolder)
		} else {
			dbFile, err = DbFilePath(name, opt.dbFolder)
		}
		if err != nil {
			return "", err
		}

		if opt.driverName == DriverSQLite {
			return "file:" + dbFile +
				"?_journal_mode=WAL" +
				"&_synchronous=NORMAL" +
				"&_busy_timeout=5000" +
				"&_foreign_keys=on" +
				"&_cache_size=-4096" +
				"&cache=private", nil
		}
		return "file:" + dbFile +
			"?_pragma=journal_mode(WAL)" +
			"&_pragma=synchronous(NORMAL)" +
			"&_pragma=busy_timeout(5000)" +
			"&_pragma=foreign_keys(ON)" +
			"&_pragma=cache_size(-4096)" +
			"&_pragma=temp_store(MEMORY)", nil
	}

	return name, nil
}

// BuildDSN constructs the full connection string / DSN based on provided options.
// For SQLite, it resolves the file path, ensures parent directories exist, and appends WAL pragmas.
// For PostgreSQL and MySQL, it returns the provided connection string unchanged.
func BuildDSN(name string, opts ...Option) (string, error) {
	return buildDSNWithOptions(name, resolveOpenOptions(opts...))
}

// Open opens a database connection pool using database/sql, configures driver-appropriate
// pool defaults, verifies connectivity via PingContext, and runs any WithOnInit hook.
//
// For SQLite, dsn is the database name or relative file name under the configured dbFolder.
// For PostgreSQL and MySQL, dsn is the driver connection string/URI.
func Open(ctx context.Context, dsn string, opts ...Option) (*DB, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	opt := resolveOpenOptions(opts...)
	fullDSN, err := buildDSNWithOptions(dsn, opt)
	if err != nil {
		return nil, err
	}

	sqlDB, err := sql.Open(string(opt.driverName), fullDSN)
	if err != nil {
		return nil, err
	}

	sqlDB.SetMaxOpenConns(opt.maxOpenConns)
	sqlDB.SetMaxIdleConns(opt.maxIdleConns)
	sqlDB.SetConnMaxIdleTime(opt.connMaxIdleTime)
	sqlDB.SetConnMaxLifetime(opt.connMaxLifetime)

	if err := sqlDB.PingContext(ctx); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}

	if opt.driverName == DriverSQLite {
		if _, err := sqlDB.ExecContext(ctx, "PRAGMA temp_store = MEMORY;"); err != nil {
			_ = sqlDB.Close()
			return nil, fmt.Errorf("dbx: configure SQLite temp_store: %w", err)
		}
	}

	d := &DB{
		sqlDB:  sqlDB,
		driver: opt.driverName,
	}

	if opt.onInit != nil {
		if err := opt.onInit(ctx, d); err != nil {
			_ = sqlDB.Close()
			return nil, fmt.Errorf("dbx: initialize database: %w", err)
		}
	}

	return d, nil
}

// Wrap wraps an existing *sql.DB connection pool in a *DB without overriding
// pool settings unless explicitly configured via options.
// If WithOnInit is provided and returns an error, Wrap returns that error without closing sqlDB.
func Wrap(sqlDB *sql.DB, driver DriverName, opts ...Option) (*DB, error) {
	if sqlDB == nil {
		return nil, errors.New("dbx: Wrap with nil *sql.DB")
	}

	var opt Options
	for _, fn := range opts {
		if fn != nil {
			fn(&opt)
		}
	}

	resolvedDriver := driver
	if opt.driverName != "" {
		resolvedDriver = opt.driverName
	}

	if opt.hasMaxOpenConns {
		sqlDB.SetMaxOpenConns(opt.maxOpenConns)
	}
	if opt.hasMaxIdleConns {
		sqlDB.SetMaxIdleConns(opt.maxIdleConns)
	}
	if opt.hasConnMaxIdleTime {
		sqlDB.SetConnMaxIdleTime(opt.connMaxIdleTime)
	}
	if opt.hasConnMaxLifetime {
		sqlDB.SetConnMaxLifetime(opt.connMaxLifetime)
	}

	d := &DB{
		sqlDB:  sqlDB,
		driver: resolvedDriver,
	}

	if opt.onInit != nil {
		if err := opt.onInit(context.Background(), d); err != nil {
			return nil, fmt.Errorf("dbx: initialize database: %w", err)
		}
	}

	return d, nil
}

// TableExists checks whether tableName exists using the provided DBTX executor and driver.
// Supports SQLite, PostgreSQL, and MySQL.
func TableExists(ctx context.Context, db DBTX, driver DriverName, tableName string) (bool, error) {
	if db == nil {
		return false, errors.New("dbx: TableExists with nil DBTX")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	tableName = strings.Trim(tableName, "\"'`")

	var query string
	switch {
	case IsSQLite(driver):
		query = "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name = ?)"
	case IsPostgres(driver):
		query = "SELECT to_regclass($1) IS NOT NULL"
	case IsMySQL(driver):
		query = "SELECT EXISTS(SELECT 1 FROM information_schema.tables WHERE table_schema = DATABASE() AND table_name = ?)"
	default:
		return false, fmt.Errorf("dbx: unsupported driver for TableExists: %s", driver)
	}

	var exists bool
	if err := db.QueryRowContext(ctx, query, tableName).Scan(&exists); err != nil {
		return false, err
	}
	return exists, nil
}

// TableExists checks whether tableName exists in this database using the active
// transaction in ctx if present, or the underlying pool otherwise.
func (d *DB) TableExists(ctx context.Context, tableName string) (bool, error) {
	if d == nil || d.sqlDB == nil {
		return false, errors.New("dbx: TableExists on nil DB")
	}
	return TableExists(ctx, d.Conn(ctx), d.driver, tableName)
}
