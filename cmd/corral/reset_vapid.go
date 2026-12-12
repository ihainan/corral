package main

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/notify"
	"github.com/ihainan/corral/internal/store"
)

// runResetVAPID executes `corral reset-vapid`, generating a new Web Push VAPID
// keypair sealed under the current CORRAL_MASTER_KEY and clearing old browser
// push subscriptions bound to the previous key.
func runResetVAPID(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) != 0 {
		return errors.New("usage: corral reset-vapid")
	}
	cfg, err := config.LoadRekey()
	if err != nil {
		return err
	}
	st, err := store.Open(cfg.DataDir)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer st.Close()

	v, err := newVault(cfg.MasterKey, cfg.PreviousMasterKey)
	if err != nil {
		return err
	}
	deleted, err := notify.ResetVAPID(ctx, st, v)
	if err != nil {
		return fmt.Errorf("reset VAPID keys: %w", err)
	}
	fmt.Fprintf(stdout, "Regenerated Web Push VAPID keypair under the current master key (cleared %d existing push subscription(s)).\n", deleted)
	fmt.Fprintln(stdout, "Restart Corral if it is running, then re-enable push notifications on your devices.")
	return nil
}
