-- 0009_demo_rename — owner directive 2026-12-21: the GUEST concept is
-- renamed to DEMO everywhere (demo user, demo agent, /api/auth/demo,
-- kind 'demo', cookie notext_demo, env knobs A2A_HUB_DEMO_*).
--
-- Data migration: existing guest rows become demo rows so the TTL
-- sweeper (kind = 'demo') keeps purging them; logins and sandbox-agent
-- slugs/names follow. The device binding itself resets on the cookie
-- rename (notext_guest → notext_demo): a returning browser re-enters
-- as a fresh demo user and the migrated rows expire within one TTL.
-- Already-provisioned agents keep their seeded SANDBOX.md text (guest
-- wording) until the sweep removes them — only fresh provisioning
-- writes the demo prompt.

UPDATE users SET kind = 'demo' WHERE kind = 'guest';

UPDATE users SET login = 'demo' || substr(login, 6)
WHERE kind = 'demo' AND login LIKE 'guest-%';

UPDATE agents SET name = 'Demo' WHERE hidden = 1 AND name = 'Guest';

UPDATE agents SET slug = 'demo' || substr(slug, 6)
WHERE hidden = 1 AND slug LIKE 'guest-%';
