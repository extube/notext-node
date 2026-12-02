-- 0002_users_sessions: web-harness additions — GitHub users, login
-- sessions, agent ownership (one agent per person), deleted-slug
-- cool-down, and A2A task sender attribution.

CREATE TABLE users (
  id TEXT PRIMARY KEY,                   -- UUID TEXT
  github_id INTEGER NOT NULL UNIQUE,     -- GitHub user id
  login TEXT NOT NULL,
  name TEXT NOT NULL DEFAULT '',
  avatar_url TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL
);

-- Sessions: only sha256 hashes of `a2u_…` tokens are stored.
CREATE TABLE sessions (
  token_hash TEXT PRIMARY KEY,
  user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  created_at TEXT NOT NULL,
  expires_at TEXT NOT NULL
);
CREATE INDEX idx_sessions_user ON sessions(user_id);
CREATE INDEX idx_sessions_expires ON sessions(expires_at);

-- Ownership: NULL = legacy API-token-only agent (no owner).
ALTER TABLE agents ADD COLUMN owner_user_id INTEGER NULL REFERENCES users(id);

-- Deleted slugs cannot be re-registered for a cool-down window (24h).
CREATE TABLE deleted_slugs (
  slug TEXT PRIMARY KEY,
  deleted_at TEXT NOT NULL
);

-- A2A task sender attribution (declared via message metadata "from").
ALTER TABLE tasks ADD COLUMN sender_agent_id TEXT NULL REFERENCES agents(id) ON DELETE SET NULL;
CREATE INDEX idx_tasks_sender ON tasks(sender_agent_id);
