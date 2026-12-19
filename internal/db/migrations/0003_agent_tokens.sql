-- 0003_agent_tokens: multi-token per agent.
--
-- An agent is manageable by MULTIPLE a2h_ tokens simultaneously. The
-- table stores only sha256 hashes of tokens (same convention as the
-- legacy agents.token_hash column — never plaintext at rest).
--
-- Backward compatibility: every agent's legacy primary token hash is
-- pre-seeded here as one of its tokens, so existing tokens keep working
-- without any migration on the client side. The legacy agents.token_hash
-- column stays the primary token (never removed) and is always mirrored
-- by one row in this table.

CREATE TABLE agent_tokens (
  id TEXT PRIMARY KEY,                   -- UUID TEXT
  agent_id TEXT NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
  token_hash TEXT NOT NULL UNIQUE,       -- sha256 hex of `a2h_…`; hashes only
  created_at TEXT NOT NULL
);
CREATE INDEX idx_agent_tokens_agent ON agent_tokens(agent_id);

-- Pre-seed: each agent's legacy primary token becomes one of its tokens.
-- ('invalidated' is the sentinel of the legacy invalidate endpoint — no
-- real token, nothing to seed.)
INSERT INTO agent_tokens (id, agent_id, token_hash, created_at)
SELECT lower(hex(randomblob(4))) || '-' || lower(hex(randomblob(2))) || '-4' ||
       substr(lower(hex(randomblob(2))), 2) || '-' ||
       substr('89ab', abs(random()) % 4 + 1, 1) ||
       substr(lower(hex(randomblob(2))), 2) || '-' || lower(hex(randomblob(6))),
       a.id, a.token_hash, a.created_at
FROM agents a
WHERE a.token_hash != 'invalidated';
