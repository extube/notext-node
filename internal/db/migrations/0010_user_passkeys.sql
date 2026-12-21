-- 0010_user_passkeys — owner directive 2026-12-21: the GUEST user type
-- (kind 'guest') is back as a FULL anonymous account: created from
-- /login ("Log in as Guest"), the same limits as a GitHub user, full
-- agent ownership/management. Its ONLY credentials are FOUR passkeys
-- (`xxxx-xxxx-xxxx-xxxx` each), delivered ONCE as plaintext at
-- creation — at rest only sha256 hashes (the same convention as
-- sessions / agent tokens). Any single passkey logs the user in.
-- Passkey users are NOT TTL-swept and have no device binding.

CREATE TABLE user_passkeys (
  id           TEXT PRIMARY KEY,                     -- UUID TEXT
  user_id      TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  passkey_hash TEXT NOT NULL UNIQUE,                 -- sha256 hex; hashes only
  created_at   TEXT NOT NULL
);
CREATE INDEX idx_user_passkeys_user ON user_passkeys(user_id);
