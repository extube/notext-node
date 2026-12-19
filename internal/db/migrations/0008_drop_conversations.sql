-- 0008_drop_conversations: the /api chat surface is removed (owner
-- directive 2026-12-19) — ALL agent interaction goes through the A2A
-- surface (the private ask skill), whose dialogue history lives in the
-- task store (tasks / task_messages). The conversations tables are
-- dropped; the task store is the only interaction archive.

DROP TABLE IF EXISTS conversation_messages;
DROP TABLE IF EXISTS conversations;
