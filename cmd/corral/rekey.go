package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"

	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/vault"
)

// rekeySummary counts the outcomes of one `corral rekey` run.
type rekeySummary struct {
	Processed int // total rows inspected
	Rekeyed   int // rows rewritten with the current master key
	Skipped   int // rows already sealed with the current master key (verified readable)
	Failed    int // rows that could not be decrypted or updated
	Remaining int // post-run verification count of rows still not sealed under the current master key
}

// newVault builds a Vault with the current master key and optional previous key.
func newVault(master, previous []byte) (*vault.Vault, error) {
	if len(previous) > 0 {
		return vault.New(master, previous)
	}
	return vault.New(master)
}

// auditSecretsAtStartup checks every vault-sealed secret once at gateway start.
// Undecryptable rows NEVER block startup: each unreadable row is logged once
// with non-sensitive metadata (table, id, owner_id, key_id) and zero plaintext.
func auditSecretsAtStartup(ctx context.Context, st *store.Store, v *vault.Vault, log *slog.Logger) {
	secrets, err := st.ListAllSealedSecrets(ctx)
	if err != nil {
		log.Warn("startup credential check could not read secrets", "err", err)
		return
	}
	unreadable := 0
	for _, sec := range secrets {
		sealed := vault.Sealed{Ciphertext: sec.Ciphertext, WrappedKey: sec.WrappedKey, KeyID: sec.KeyID}
		if !v.CanOpen(sealed, sec.AAD()) {
			unreadable++
			log.Warn("stored secret cannot be decrypted with current or previous master key",
				"table", sec.Table,
				"id", sec.ID,
				"owner_id", sec.OwnerID,
				"kind", sec.Kind,
				"key_id", sec.KeyID,
			)
		}
	}
	if unreadable > 0 {
		log.Warn("some stored secrets cannot be decrypted; affected hosts will prompt to re-enter credentials",
			"unreadable", unreadable, "total", len(secrets))
	}
}

// runRekey executes the `corral rekey` subcommand.
func runRekey(ctx context.Context, stdout io.Writer, log *slog.Logger) error {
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
	sum, err := rekeyStore(ctx, st, v, log, nil)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "rekey complete: processed=%d rekeyed=%d skipped=%d failed=%d remaining=%d\n",
		sum.Processed, sum.Rekeyed, sum.Skipped, sum.Failed, sum.Remaining)
	if sum.Failed > 0 || sum.Remaining > 0 {
		return fmt.Errorf("rekey incomplete: failed=%d remaining=%d (do not remove CORRAL_MASTER_KEY_PREVIOUS until remaining=0)", sum.Failed, sum.Remaining)
	}
	return nil
}

// rekeyStore re-encrypts every vault-sealed secret in st with v's current
// master key. Each row is updated in its own atomic transaction so a failure
// mid-run never loses data and re-running completes remaining rows.
// beforeReplace is an optional test hook invoked right before writing each row.
func rekeyStore(
	ctx context.Context,
	st *store.Store,
	v *vault.Vault,
	log *slog.Logger,
	beforeReplace func(store.SealedSecret) error,
) (rekeySummary, error) {
	secrets, err := st.ListAllSealedSecrets(ctx)
	if err != nil {
		return rekeySummary{}, err
	}
	var sum rekeySummary
	for _, sec := range secrets {
		if err := ctx.Err(); err != nil {
			return sum, err
		}
		sum.Processed++
		sealed := vault.Sealed{Ciphertext: sec.Ciphertext, WrappedKey: sec.WrappedKey, KeyID: sec.KeyID}
		aad := sec.AAD()

		// Already sealed with the current key: verify it actually opens so
		// corrupted rows are still reported as failed.
		if v.IsCurrent(sec.KeyID) {
			if !v.CanOpen(sealed, aad) {
				sum.Failed++
				log.Error("rekey: cannot decrypt secret",
					"table", sec.Table, "id", sec.ID, "owner_id", sec.OwnerID, "key_id", sec.KeyID)
				continue
			}
			sum.Skipped++
			continue
		}

		rewrapped, err := v.Rewrap(sealed, aad)
		if err != nil {
			sum.Failed++
			log.Error("rekey: cannot decrypt secret",
				"table", sec.Table, "id", sec.ID, "owner_id", sec.OwnerID, "key_id", sec.KeyID)
			continue
		}
		if beforeReplace != nil {
			if err := beforeReplace(sec); err != nil {
				sum.Failed++
				log.Error("rekey: failed to write secret",
					"table", sec.Table, "id", sec.ID, "owner_id", sec.OwnerID, "err", err)
				continue
			}
		}
		updated, err := st.ReplaceSealedSecret(ctx, sec, rewrapped.Ciphertext, rewrapped.WrappedKey, rewrapped.KeyID)
		if err != nil {
			sum.Failed++
			log.Error("rekey: failed to write secret",
				"table", sec.Table, "id", sec.ID, "owner_id", sec.OwnerID, "err", err)
			continue
		}
		if !updated {
			// Concurrent edit or deletion while rekey was running: not lost; re-run if needed.
			log.Warn("rekey: secret changed concurrently; skipped",
				"table", sec.Table, "id", sec.ID, "owner_id", sec.OwnerID)
			sum.Skipped++
			continue
		}
		sum.Rekeyed++
	}

	// Final verification pass: ensure no secret remains on a non-current key_id
	// (e.g., skipped due to concurrent change or failed write) before reporting success.
	after, err := st.ListAllSealedSecrets(ctx)
	if err != nil {
		return sum, fmt.Errorf("post-rekey verification scan: %w", err)
	}
	for _, sec := range after {
		if !v.IsCurrent(sec.KeyID) {
			sum.Remaining++
		}
	}
	return sum, nil
}
