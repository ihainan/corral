// Package store is Corral's persistence layer (SQLite).
//
// Every accessor for user-owned rows takes the owner id and filters on it in SQL.
// There is deliberately no "get host by id" without an owner: handlers cannot
// forget an ownership check they never had the option to skip.
package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

// ErrNotFound is returned for missing rows and for rows owned by someone else.
var ErrNotFound = errors.New("not found")

// ErrConflict is returned when a conditional update detects that a row changed
// concurrently since it was validated.
var ErrConflict = errors.New("conflict")

// ErrDatabaseTooNew is returned when the database contains schema migrations
// newer than the highest migration known to this Corral binary.
var ErrDatabaseTooNew = errors.New("database schema is newer than this version of Corral")

type Store struct {
	db  *sql.DB
	now func() time.Time
}

func Open(dataDir string) (*Store, error) {
	dbPath := filepath.Join(dataDir, "corral.db")
	// Pre-create a brand-new database file with 0600 so SQLite never leaves a
	// 0644 window under a default 0022 umask.
	if f, err := os.OpenFile(dbPath, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600); err == nil {
		_ = f.Close()
	}
	dsn := "file:" + dbPath +
		"?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)"
	s, err := open(dsn, true)
	if err != nil {
		return nil, err
	}
	tightenSQLiteFilesSilent(dbPath)
	return s, nil
}

// tightenSQLiteFilesSilent ensures corral.db and its WAL/SHM sidecars are not
// accessible by group or other users after opening.
func tightenSQLiteFilesSilent(dbPath string) {
	for _, p := range []string{dbPath, dbPath + "-wal", dbPath + "-shm"} {
		info, err := os.Lstat(p)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if info.Mode().Perm()&^0o600 != 0 {
			_ = os.Chmod(p, 0o600)
		}
	}
}

func isSensitiveDBFile(name string) bool {
	lower := strings.ToLower(name)
	switch lower {
	case "corral.db", "corral.db-wal", "corral.db-shm", "corral.db-journal":
		return true
	}
	if strings.HasPrefix(lower, "corral.db.") || strings.HasPrefix(lower, "corral-backup") {
		return true
	}
	for _, suffix := range []string{".db", ".db-wal", ".db-shm", ".db-journal", ".sqlite", ".sqlite3", ".bak", ".backup"} {
		if strings.HasSuffix(lower, suffix) {
			return true
		}
	}
	return false
}

// TightenDataDirPermissions checks dataDir and any database, WAL/SHM sidecar,
// or backup files inside it. If any permission is wider than 0700 (for the
// directory) or 0600 (for files), it tightens the mode and logs a message.
func TightenDataDirPermissions(dataDir string, log *slog.Logger) {
	if dataDir == "" {
		return
	}
	if info, err := os.Stat(dataDir); err == nil && info.IsDir() {
		perm := info.Mode().Perm()
		if perm&^0o700 != 0 {
			if err := os.Chmod(dataDir, 0o700); err != nil {
				if log != nil {
					log.Warn("failed to tighten overly permissive data directory permissions",
						"path", dataDir, "mode", fmt.Sprintf("%04o", perm), "err", err)
				}
			} else if log != nil {
				log.Warn("tightened overly permissive data directory permissions",
					"path", dataDir, "from", fmt.Sprintf("%04o", perm), "to", "0700")
			}
		}
	}
	entries, err := os.ReadDir(dataDir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if !isSensitiveDBFile(name) {
			continue
		}
		p := filepath.Join(dataDir, name)
		info, err := os.Lstat(p)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		perm := info.Mode().Perm()
		if perm&^0o600 != 0 {
			if err := os.Chmod(p, 0o600); err != nil {
				if log != nil {
					log.Warn("failed to tighten overly permissive database file permissions",
						"path", p, "mode", fmt.Sprintf("%04o", perm), "err", err)
				}
			} else if log != nil {
				log.Warn("tightened overly permissive database file permissions",
					"path", p, "from", fmt.Sprintf("%04o", perm), "to", "0600")
			}
		}
	}
}

// OpenMemory opens a private in-memory database, for tests.
func OpenMemory() (*Store, error) {
	return open("file::memory:?_pragma=foreign_keys(1)", false)
}

func open(dsn string, enableWAL bool) (*Store, error) {
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// SQLite allows one writer; a single connection also keeps :memory: databases alive.
	db.SetMaxOpenConns(1)
	s := &Store{db: db, now: time.Now}
	ctx := context.Background()
	// Check schema version before enabling WAL or running migrations so a
	// database created by a newer version of Corral is never modified.
	if err := s.checkSchemaNotNewer(ctx); err != nil {
		db.Close()
		return nil, err
	}
	if enableWAL {
		if _, err := db.ExecContext(ctx, `PRAGMA journal_mode=WAL`); err != nil {
			db.Close()
			return nil, err
		}
	}
	if err := s.migrate(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

// SetClock overrides the store's clock (used by tests to advance time).
func (s *Store) SetClock(fn func() time.Time) {
	if fn == nil {
		fn = time.Now
	}
	s.now = fn
}

// Now returns the store's current time (respects SetClock in tests).
func (s *Store) Now() time.Time { return s.now() }

func (s *Store) unix() int64      { return s.now().Unix() }
func (s *Store) unixMilli() int64 { return s.now().UnixMilli() }

// migrationVersion parses the leading integer prefix of a migration file name
// (e.g. "migrations/0040_speech.sql" -> 40).
func migrationVersion(name string) (int, bool) {
	base := filepath.Base(name)
	prefix, _, ok := strings.Cut(base, "_")
	if !ok || prefix == "" {
		return 0, false
	}
	n, err := strconv.Atoi(prefix)
	if err != nil {
		return 0, false
	}
	return n, true
}

func isMigrationNewer(applied, maxKnownName string, maxKnownVer int, hasMaxVer bool) bool {
	if v, ok := migrationVersion(applied); ok && hasMaxVer {
		if v != maxKnownVer {
			return v > maxKnownVer
		}
		return applied > maxKnownName
	}
	return applied > maxKnownName
}

// checkSchemaNotNewer verifies in read-only mode that the database has not been
// migrated past the highest schema migration known to this binary.
func (s *Store) checkSchemaNotNewer(ctx context.Context) error {
	var tableName string
	err := s.db.QueryRowContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table' AND name = 'schema_migrations'`).Scan(&tableName)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}

	names, err := fs.Glob(migrationFS, "migrations/*.sql")
	if err != nil {
		return err
	}
	sort.Strings(names)
	known := make(map[string]struct{}, len(names))
	var maxKnownName string
	var maxKnownVer int
	var hasMaxVer bool
	for _, n := range names {
		known[n] = struct{}{}
		if maxKnownName == "" || isMigrationNewer(n, maxKnownName, maxKnownVer, hasMaxVer) {
			maxKnownName = n
			maxKnownVer, hasMaxVer = migrationVersion(n)
		}
	}

	rows, err := s.db.QueryContext(ctx, `SELECT name FROM schema_migrations`)
	if err != nil {
		return err
	}
	defer rows.Close()

	var highestNewer string
	var highestNewerVer int
	var hasHighestNewerVer bool
	for rows.Next() {
		var applied string
		if err := rows.Scan(&applied); err != nil {
			return err
		}
		if _, ok := known[applied]; ok {
			continue
		}
		if isMigrationNewer(applied, maxKnownName, maxKnownVer, hasMaxVer) {
			if highestNewer == "" || isMigrationNewer(applied, highestNewer, highestNewerVer, hasHighestNewerVer) {
				highestNewer = applied
				highestNewerVer, hasHighestNewerVer = migrationVersion(applied)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if highestNewer != "" {
		return fmt.Errorf("%w (database has %s, maximum supported is %s): this database was created by a newer version of Corral; please upgrade Corral or restore from a backup",
			ErrDatabaseTooNew, highestNewer, maxKnownName)
	}
	return nil
}

func (s *Store) migrate(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (name TEXT PRIMARY KEY, applied_at INTEGER NOT NULL)`); err != nil {
		return err
	}
	names, err := fs.Glob(migrationFS, "migrations/*.sql")
	if err != nil {
		return err
	}
	sort.Strings(names)
	for _, name := range names {
		var exists int
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations WHERE name = ?`, name).Scan(&exists); err != nil {
			return err
		}
		if exists > 0 {
			continue
		}
		body, err := migrationFS.ReadFile(name)
		if err != nil {
			return err
		}
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		for _, stmt := range splitSQL(string(body)) {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				tx.Rollback()
				return fmt.Errorf("migration %s: %w", name, err)
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations (name, applied_at) VALUES (?, ?)`, name, s.unix()); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

// splitSQL splits a migration file on semicolons at line ends, dropping comment-only chunks.
func splitSQL(body string) []string {
	var out []string
	var cur strings.Builder
	for _, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "--") {
			continue
		}
		cur.WriteString(line)
		cur.WriteString("\n")
		if strings.HasSuffix(trimmed, ";") {
			if stmt := strings.TrimSpace(cur.String()); stmt != "" {
				out = append(out, stmt)
			}
			cur.Reset()
		}
	}
	if stmt := strings.TrimSpace(cur.String()); stmt != "" {
		out = append(out, stmt)
	}
	return out
}

func notFound(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

func affectedOrNotFound(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}
