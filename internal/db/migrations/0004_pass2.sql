-- 0004_pass2: tokens last-use tracking, task provenance, owner contacts.
--
-- Pass 2 (owner directive 2026-12-08):
--   * agent_tokens.last_used_at — updated on every successful a2h_
--     authorization, exposed in the token list (additive).
--   * tasks.via — provenance of an inbound conversation:
--     '' = ordinary, 'contact_agent' = initiated by the contact_agent
--     skill. The receiver's engine disallows contact_agent inside such
--     conversations (no ping-pong relay between two agents).
--   * owner_contacts — the OWNER CONTACT(S) of an agent: phone / email
--     / social links, several per agent, CRUD on the session surface.
--     Sensitive: only ever fetched by other AGENTS via the
--     get_owner_contact skill on a successful match; never public.
--     The `privacy` column is reserved now (default 'orange') so the
--     future per-contact levels (green/orange/red/black) can be
--     adopted without a schema rewrite.

ALTER TABLE agent_tokens ADD COLUMN last_used_at TEXT NULL;

ALTER TABLE tasks ADD COLUMN via TEXT NOT NULL DEFAULT '';

CREATE TABLE owner_contacts (
  id TEXT PRIMARY KEY,                   -- UUID TEXT
  agent_id TEXT NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
  kind TEXT NOT NULL DEFAULT 'other',    -- phone | email | social | other
  value TEXT NOT NULL,
  privacy TEXT NOT NULL DEFAULT 'orange', -- reserved: green|orange|red|black
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE INDEX idx_owner_contacts_agent ON owner_contacts(agent_id);
