package main

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
)

// runGenkey executes `corral genkey [-o <path>]`.
// With no output path it writes a fresh base64-encoded 32-byte key to stdout.
// With -o / --out it creates the destination file exclusively (mode 0600) and
// refuses to overwrite an existing file so re-running setup commands cannot
// silently replace an instance's master key.
func runGenkey(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("genkey", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var outPath string
	fs.StringVar(&outPath, "o", "", "write key to file without overwriting an existing file")
	fs.StringVar(&outPath, "out", "", "write key to file without overwriting an existing file")
	if err := fs.Parse(args); err != nil {
		return errors.New("usage: corral genkey [-o <file>]")
	}
	if fs.NArg() != 0 {
		return errors.New("usage: corral genkey [-o <file>]")
	}
	outSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "o" || f.Name == "out" {
			outSet = true
		}
	})
	if outSet && strings.TrimSpace(outPath) == "" {
		return errors.New("output path for -o/--out must not be empty")
	}
	k := make([]byte, 32)
	if _, err := rand.Read(k); err != nil {
		return err
	}
	encoded := base64.StdEncoding.EncodeToString(k)
	clear(k)

	if !outSet {
		_, err := fmt.Fprintln(stdout, encoded)
		return err
	}
	f, err := os.OpenFile(outPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("refusing to overwrite existing master key file %q; reuse the existing key (or move it aside first if setting up a new instance)", outPath)
		}
		return fmt.Errorf("create %q: %w", outPath, err)
	}
	_, werr := fmt.Fprintln(f, encoded)
	cerr := f.Close()
	if werr != nil {
		_ = os.Remove(outPath)
		return werr
	}
	if cerr != nil {
		return cerr
	}
	fmt.Fprintf(stdout, "Wrote new master key to %s (mode 0600). Keep it separate from database backups.\n", outPath)
	return nil
}
