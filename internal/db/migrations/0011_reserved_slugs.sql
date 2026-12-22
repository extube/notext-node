-- 0011: reserved and censored agent slugs.
-- The seed lists live in Go (internal/db/reserved_slugs.go) as
-- base64-encoded strings — plain text is never stored in the source —
-- and are decoded into this table when the seed runs (idempotent,
-- INSERT OR IGNORE). Registration checks this table via the single
-- rejectBadSlug funnel.
--
-- kind:
--   reserved — system/infra slugs (routes, protocols, product names)
--   censored — moderation blocklist: discrimination slurs, war/terror
--              and politics-related slugs; never registrable.
CREATE TABLE IF NOT EXISTS reserved_slugs (
  slug       TEXT PRIMARY KEY,
  kind       TEXT NOT NULL CHECK (kind IN ('reserved', 'censored')),
  created_at TEXT NOT NULL
);
