package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ErrBackupDestExists is returned when the backup destination path already exists.
var ErrBackupDestExists = errors.New("backup destination already exists")

// Backup creates a consistent, self-contained SQLite backup of dataDir/corral.db
// at destPath using SQLite's online VACUUM INTO command. It is safe to run while
// the gateway is serving requests against the same database, and it refuses to
// overwrite an existing destination path.
func Backup(ctx context.Context, dataDir, destPath string) (int64, error) {
	destPath = strings.TrimSpace(destPath)
	if destPath == "" {
		return 0, errors.New("backup destination path is required")
	}
	if _, err := os.Lstat(destPath); err == nil {
		return 0, fmt.Errorf("%w: %s (refusing to overwrite)", ErrBackupDestExists, destPath)
	} else if !errors.Is(err, os.ErrNotExist) {
		return 0, fmt.Errorf("check backup destination %s: %w", destPath, err)
	}

	parent := filepath.Dir(destPath)
	pst, err := os.Stat(parent)
	if err != nil {
		return 0, fmt.Errorf("backup destination directory %s: %w", parent, err)
	}
	if !pst.IsDir() {
		return 0, fmt.Errorf("backup destination parent %s is not a directory", parent)
	}

	srcPath := filepath.Join(dataDir, "corral.db")
	st, err := os.Stat(srcPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, fmt.Errorf("database not found at %s (set CORRAL_DATA_DIR to your Corral data directory)", srcPath)
		}
		return 0, fmt.Errorf("stat database %s: %w", srcPath, err)
	}
	if st.IsDir() {
		return 0, fmt.Errorf("database path %s is a directory", srcPath)
	}

	absDest, err := filepath.Abs(destPath)
	if err != nil {
		return 0, fmt.Errorf("resolve backup path %s: %w", destPath, err)
	}
	absSrc, err := filepath.Abs(srcPath)
	if err != nil {
		return 0, fmt.Errorf("resolve database path %s: %w", srcPath, err)
	}
	if absDest == absSrc {
		return 0, fmt.Errorf("%w: %s (refusing to overwrite source database)", ErrBackupDestExists, destPath)
	}

	// Open without running migrations or acquiring corral.lock so backups can
	// run online alongside an active gateway. busy_timeout waits cleanly for
	// concurrent writes to finish.
	dsn := "file:" + absSrc + "?_pragma=busy_timeout(10000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return 0, fmt.Errorf("open database %s: %w", srcPath, err)
	}
	db.SetMaxOpenConns(1)
	defer db.Close()

	if _, err := db.ExecContext(ctx, `VACUUM INTO ?`, absDest); err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "already exists") {
			return 0, fmt.Errorf("%w: %s (refusing to overwrite)", ErrBackupDestExists, destPath)
		}
		_ = os.Remove(absDest)
		return 0, fmt.Errorf("sqlite backup failed: %w", err)
	}
	if err := os.Chmod(absDest, 0o600); err != nil {
		return 0, fmt.Errorf("chmod backup %s: %w", destPath, err)
	}
	info, err := os.Stat(absDest)
	if err != nil {
		return 0, fmt.Errorf("stat backup %s: %w", destPath, err)
	}
	return info.Size(), nil
}
