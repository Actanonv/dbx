package dbx

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/uptrace/bun"
)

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
		return "", fmt.Errorf("failed to create db directory (%s): %w", dir, err)
	}

	return filepath.Abs(dbFile)
}

// DbFilePathSharded converts a database name into a 2-level directory sharded absolute path
// (e.g. <dbFolder>/e3/b0/<name>.db) based on the SHA-256 hash of the database name.
// This prevents filesystem directory performance degradation when managing tens of thousands of tenant databases.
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
		return "", fmt.Errorf("failed to create sharded db directory (%s): %w", shardedDir, err)
	}

	dbFile := filepath.Join(shardedDir, base+ext)
	return filepath.Abs(dbFile)
}

// TableExists checks if a table exists in the database.
// Supports SQLite, PostgreSQL, and MySQL.
func TableExists(ctx context.Context, db *bun.DB, tableName string) (bool, error) {
	// Normalize table name (strip quotes/backticks if any)
	tableName = strings.Trim(tableName, `"'`)

	// Get current dialect name
	dName := db.Dialect().Name()

	var query string
	switch dName := DriverName(dName.String()); {
	case IsSQLite(dName):
		query = `SELECT name FROM sqlite_master WHERE type='table' AND name = ?`
	case dName == DriverPostgres || dName == DriverPgx:
		query = `SELECT to_regclass(?)`
	case dName == DriverMySQL:
		query = `SELECT table_name FROM information_schema.tables WHERE table_schema = DATABASE() AND table_name = ?`
	default:
		return false, fmt.Errorf("unsupported dialect: %s", dName)
	}

	var result string
	err := db.NewRaw(query, tableName).Scan(ctx, &result)
	if err != nil {
		// Bun returns sql.ErrNoRows if not found — treat as "does not exist"
		if err.Error() == "sql: no rows in result set" {
			return false, nil
		}
		return false, err
	}

	return result != "", nil
}
