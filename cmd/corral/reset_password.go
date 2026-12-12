package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/ihainan/corral/internal/auth"
	"github.com/ihainan/corral/internal/store"
)

const tempPasswordAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789"

func generateTempPassword(length int) (string, error) {
	if length < 12 {
		length = 12
	}
	maxValid := byte(256 - (256 % len(tempPasswordAlphabet)))
	out := make([]byte, 0, length)
	buf := make([]byte, length*2)
	for len(out) < length {
		if _, err := rand.Read(buf); err != nil {
			return "", err
		}
		for _, b := range buf {
			if b >= maxValid {
				continue
			}
			out = append(out, tempPasswordAlphabet[int(b)%len(tempPasswordAlphabet)])
			if len(out) == length {
				break
			}
		}
	}
	return string(out), nil
}

// runResetPassword executes `corral reset-password [--password-stdin] [--no-must-change] <username>`.
// It updates the account's password directly in CORRAL_DATA_DIR/corral.db,
// revokes existing browser sessions and personal access tokens, clears DB-stored
// failure lockouts, and writes an audit record.
func runResetPassword(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer) error {
	fs := flag.NewFlagSet("reset-password", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var passwordStdin bool
	var noMustChange bool
	fs.BoolVar(&passwordStdin, "password-stdin", false, "read the new password from standard input")
	fs.BoolVar(&noMustChange, "no-must-change", false, "do not require changing the password on next sign-in")
	if err := fs.Parse(args); err != nil || fs.NArg() != 1 {
		return errors.New("usage: corral reset-password [--password-stdin] [--no-must-change] <username>")
	}
	username := strings.TrimSpace(fs.Arg(0))
	if username == "" {
		return errors.New("usage: corral reset-password [--password-stdin] [--no-must-change] <username>")
	}

	var pw string
	var generated bool
	if passwordStdin {
		line, err := bufio.NewReader(stdin).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return fmt.Errorf("read password from stdin: %w", err)
		}
		pw = strings.TrimRight(line, "\r\n")
		if err := auth.CheckPasswordPolicy(pw); err != nil {
			return fmt.Errorf("invalid password: %w", err)
		}
	} else {
		var err error
		pw, err = generateTempPassword(20)
		if err != nil {
			return fmt.Errorf("generate temporary password: %w", err)
		}
		generated = true
	}

	dataDir := os.Getenv("CORRAL_DATA_DIR")
	if dataDir == "" {
		dataDir = "./data"
	}
	st, err := store.Open(dataDir)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer st.Close()

	u, err := st.UserByName(ctx, username)
	if errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("user %q not found", username)
	}
	if err != nil {
		return fmt.Errorf("lookup user %q: %w", username, err)
	}

	hash, err := auth.HashPassword(pw)
	if err != nil {
		return fmt.Errorf("hash password: %w", err)
	}
	mustChange := !noMustChange
	if err := st.ResetPasswordWithAuditTx(ctx, u.ID, hash, mustChange, store.AuditRecord{
		Action: "user.cli_password_reset",
		Target: u.Username,
		Detail: map[string]any{
			"must_change": mustChange,
		},
	}); err != nil {
		return fmt.Errorf("reset password: %w", err)
	}

	fmt.Fprintf(stdout, "Password reset for %q (all active browser sessions and personal access tokens revoked).\n", u.Username)
	if generated {
		fmt.Fprintf(stdout, "Temporary password: %s\n", pw)
	}
	if mustChange {
		fmt.Fprintln(stdout, "The account will be prompted to set a new password on next sign-in.")
	}
	if u.Disabled {
		fmt.Fprintf(stdout, "Warning: account %q is currently disabled and cannot sign in until re-enabled.\n", u.Username)
	}
	fmt.Fprintln(stdout, "Note: if the running gateway currently has an in-memory login lockout for this account, wait for it to expire or restart Corral.")
	return nil
}
