-- 0006_guest_agent_quota — two owner directives of 2026-12-15:
--
-- (a) The endpoint-space restructure: the LLM token quota becomes a
--     PER-AGENT feature (billed by a2h_ acting agents, inbound A2A
--     receivers and nested contact_agent runs) — the meter moves from
--     user_token_usage(user_id, day) to agent_token_usage(agent_id,
--     day). Existing per-user usage is backfilled onto the owner's
--     agent; legacy ownerless agents simply start at zero.
--
-- (b) Guest mode preparation: users.kind ('github' | 'guest') marks
--     guest accounts; agents.hidden marks the guest sandbox agents —
--     they are invisible to the public directory, the hub skills
--     (search_contacts / networking / the empty-search fallback) and
--     inbound A2A.

ALTER TABLE users ADD COLUMN kind TEXT NOT NULL DEFAULT 'github';
ALTER TABLE agents ADD COLUMN hidden INTEGER NOT NULL DEFAULT 0;

CREATE TABLE agent_token_usage (
  agent_id          TEXT NOT NULL,
  day               TEXT NOT NULL,             -- 'YYYY-MM-DD' (UTC)
  prompt_tokens     INTEGER NOT NULL DEFAULT 0,
  completion_tokens INTEGER NOT NULL DEFAULT 0,
  updated_at        TEXT NOT NULL,
  PRIMARY KEY (agent_id, day)
);

-- Backfill: every owner-attributed day row rides onto the owner's
-- agent (one agent per person — at most one row each).
INSERT INTO agent_token_usage (agent_id, day, prompt_tokens, completion_tokens, updated_at)
SELECT a.id, u.day, u.prompt_tokens, u.completion_tokens, u.updated_at
FROM user_token_usage u
JOIN agents a ON a.owner_user_id = u.user_id;

DROP TABLE user_token_usage;
