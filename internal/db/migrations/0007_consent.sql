-- 0007_consent — task 248 (compliance P0, owner directive 2026-12-17):
-- the recorded ENTRY CONSENT of each user (152-FZ consent proof). The
-- web client sends the consent payload with the account-creating
-- requests (the GitHub start `?consent=` param riding the signed OAuth
-- state, the dev-login body, the guest POST body) and can refresh it
-- via POST /api/me/consent. Nullable: pre-consent rows stay NULL — a
-- login WITHOUT a consent payload never overwrites an existing record.

ALTER TABLE users ADD COLUMN consent_at TEXT NULL;                -- RFC3339 UTC
ALTER TABLE users ADD COLUMN consent_policy_version TEXT NULL;    -- the legal text version
