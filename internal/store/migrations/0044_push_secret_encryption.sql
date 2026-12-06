-- Vault-sealed encryption for browser push subscription keys (p256dh, auth).
-- Legacy plaintext rows remain readable until startup migration seals them and
-- clears the plaintext columns.
ALTER TABLE push_subscriptions ADD COLUMN keys_ciphertext BLOB;
ALTER TABLE push_subscriptions ADD COLUMN keys_wrapped_key BLOB;
ALTER TABLE push_subscriptions ADD COLUMN keys_key_id TEXT NOT NULL DEFAULT '';
