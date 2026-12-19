-- 0005_user_token_usage — the per-user LLM usage meter (owner directive
-- 2026-12-08): each user carries a monthly quota (config: budget in nano-
-- rubles, per-token prices); the meter accumulates every LLM round's
-- prompt/completion tokens attributed to the agent's owner — one row per
-- user per day, summed over the calendar month by the quota check.
CREATE TABLE IF NOT EXISTS user_token_usage (
  user_id           TEXT NOT NULL,
  day               TEXT NOT NULL,             -- 'YYYY-MM-DD' (UTC)
  prompt_tokens     INTEGER NOT NULL DEFAULT 0,
  completion_tokens INTEGER NOT NULL DEFAULT 0,
  updated_at        TEXT NOT NULL,
  PRIMARY KEY (user_id, day)
);
