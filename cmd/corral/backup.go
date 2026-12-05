package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/ihainan/corral/internal/store"
)

// runBackup executes the `corral backup <dest-file>` subcommand.
func runBackup(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) != 1 || strings.TrimSpace(args[0]) == "" || strings.HasPrefix(args[0], "-") {
		return errors.New("usage: corral backup <dest-file>")
	}
	dataDir := os.Getenv("CORRAL_DATA_DIR")
	if dataDir == "" {
		dataDir = "./data"
	}
	dest := args[0]
	size, err := store.Backup(ctx, dataDir, dest)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Backup written to %s (%d bytes).\n", dest, size)
	fmt.Fprintln(stdout, "Note: this backup does NOT include your master key. Back up CORRAL_MASTER_KEY (or the file referenced by CORRAL_MASTER_KEY_FILE) separately — and CORRAL_MASTER_KEY_PREVIOUS / CORRAL_MASTER_KEY_PREVIOUS_FILE if a key rotation is in progress — and store it apart from database backups.")
	return nil
}
