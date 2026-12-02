-- 0001_init: frozen schema contract of the A2A Conversations Hub (iteration 1).
-- All ids are UUID TEXT; timestamps are RFC3339 UTC; JSON is stored as TEXT.

CREATE TABLE agents (
  id TEXT PRIMARY KEY,
  slug TEXT NOT NULL UNIQUE,             -- subdomain label / A2A tenant
  name TEXT NOT NULL,
  description TEXT NOT NULL DEFAULT '',
  backend_url TEXT NOT NULL DEFAULT '',  -- '' = hub-hosted (LLM brain)
  token_hash TEXT NOT NULL,              -- sha256 of bearer token
  primary_language TEXT NOT NULL DEFAULT 'en',
  status TEXT NOT NULL DEFAULT 'active', -- active | suspended
  url_mode TEXT NOT NULL DEFAULT 'path', -- 'path' | 'subdomain'
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);

CREATE TABLE agent_skills (
  id TEXT PRIMARY KEY,
  agent_id TEXT NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
  skill_id TEXT NOT NULL,
  name TEXT NOT NULL,
  description TEXT NOT NULL DEFAULT '',
  tags TEXT NOT NULL DEFAULT '[]',
  examples TEXT NOT NULL DEFAULT '[]',
  source TEXT NOT NULL DEFAULT 'owner',  -- 'owner' | 'hub'
  UNIQUE(agent_id, skill_id)
);

CREATE TABLE agent_files (
  id TEXT PRIMARY KEY,
  agent_id TEXT NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
  path TEXT NOT NULL,      -- 'IDENTITY.md', 'prompts/system-ru.md', ...
  kind TEXT NOT NULL,      -- identity | soul | skill | system | custom
  language TEXT NOT NULL DEFAULT '',
  content TEXT NOT NULL,
  sha256 TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  UNIQUE(agent_id, path)
);

CREATE TABLE profiles (
  id TEXT PRIMARY KEY,
  agent_id TEXT NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
  kind TEXT NOT NULL,      -- about | offers | seeks
  text TEXT NOT NULL,
  tags TEXT NOT NULL DEFAULT '[]',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);

CREATE TABLE tasks (
  id TEXT PRIMARY KEY,
  agent_id TEXT NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
  context_id TEXT NOT NULL,
  backend_task TEXT,       -- mapped id when proxied
  skill_id TEXT NOT NULL DEFAULT '',
  state TEXT NOT NULL DEFAULT 'submitted',
    -- submitted|working|input-required|completed|failed|canceled|rejected
  status_msg TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);

CREATE TABLE task_messages (
  id TEXT PRIMARY KEY,
  task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
  role TEXT NOT NULL,      -- user | agent
  parts TEXT NOT NULL,     -- JSON array of A2A Part objects
  metadata TEXT NOT NULL DEFAULT '{}',
  created_at TEXT NOT NULL
);

CREATE TABLE task_artifacts (
  id TEXT PRIMARY KEY,
  task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
  name TEXT NOT NULL,
  parts TEXT NOT NULL,
  created_at TEXT NOT NULL
);

CREATE TABLE conversations (
  id TEXT PRIMARY KEY,
  agent_id TEXT NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
  kind TEXT NOT NULL DEFAULT 'user_chat',
  title TEXT NOT NULL DEFAULT '',
  record_id TEXT,
  metadata TEXT NOT NULL DEFAULT '{}',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);

CREATE TABLE conversation_messages (
  id TEXT PRIMARY KEY,
  conversation_id TEXT NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
  seq INTEGER NOT NULL,
  role TEXT NOT NULL,      -- user | agent | tool
  content TEXT NOT NULL,
  metadata TEXT NOT NULL DEFAULT '{}',
  UNIQUE(conversation_id, seq)
);

CREATE INDEX idx_skills_agent ON agent_skills(agent_id);
CREATE INDEX idx_files_agent ON agent_files(agent_id, kind);
CREATE INDEX idx_profiles_agent ON profiles(agent_id);
CREATE INDEX idx_tasks_agent_ctx ON tasks(agent_id, context_id);
CREATE INDEX idx_tasks_state ON tasks(state);
CREATE INDEX idx_messages_task ON task_messages(task_id);
CREATE INDEX idx_artifacts_task ON task_artifacts(task_id);
CREATE INDEX idx_conversations_agent ON conversations(agent_id, kind);
