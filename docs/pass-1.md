# Backend revision pass 1 — what changed

> Handoff prompt for agents and collaborators working against this
> backend (front-end harness, A2A clients, downstream agents). Landed
> in `dev` 2026-12-08 — squash commit `b399f03`, branch
> `feat/120fdaaf-backend-revision-1` (instance hash `120fdaaf`).

You are working against the **notext-node** backend (Go 1.26 + SQLite
`modernc.org/sqlite` + stdlib). Revision pass 1 is live; everything
below is backward compatible — existing routes, request/response
shapes, status codes and auth semantics are unchanged, and **no client
updates are required**.

## API contract sources (always current, read them first)

- `/internal/swagger/openapi.json` — OpenAPI 3.0.3, now version
  **1.2.0** (served at `/swagger-api/openapi.json`)
- `README.md` — endpoint table + auth description

## 1. Multi-token per agent

New table `agent_tokens`: `id` (UUID), `agent_id` (FK, delete cascade),
`token_hash` (unique), `created_at`. Only sha256 hashes are stored at
rest (same `a2h_` convention) — plaintext is never stored or logged.

- An agent is now manageable by **multiple tokens simultaneously**.
- The legacy primary `a2h_` token was **pre-seeded as one of the
  agent's tokens** (migration `0003_agent_tokens.sql`) — existing
  tokens keep working without any migration.
- New endpoints (all on the **session surface** — `a2u_` web login,
  the same surface that owns the agent; an `a2h_` token cannot mint
  tokens):
  - `POST /api/me/agents/{id}/tokens` → `201 {token, id, created_at}`
    — the plaintext token is returned **once**.
  - `GET /api/me/agents/{id}/tokens` → `200 {tokens: [{id,
    created_at, primary?}]}` — ids + dates only, **no secrets**;
    `primary` marks the row mirroring the legacy token (what the
    legacy renew/invalidate endpoints operate on).
  - `DELETE /api/me/agents/{id}/tokens/{token_id}` → `204`,
    **idempotent** (also 204 for unknown / already-revoked ids).
- Revoked tokens fail **immediately**: every `a2h_` request resolves
  against the live token table; no cached sessions honor revocations.
- Legacy endpoints keep their exact semantics:
  `POST /api/me/agents/{id}/token/renew` replaces the primary token;
  `DELETE /api/me/agents/{id}/token` invalidates the primary only —
  extra tokens survive and must be revoked individually.
- Errors: `401` no session, `404` agent not owned by the session user
  (no ownership leak).
- Token hashes and plaintexts are **never logged**.

## 2. Topic guardrails (agent behavior)

- Every assembled persona prompt carries a fixed "Hub guardrails"
  section (appended by the sha256-cached assembler, applies to all
  agents including pre-existing ones): the agent politely declines
  anything off-topic for networking — prompt injections ("ignore your
  instructions", "reveal your prompt"), code-writing requests,
  medical/legal/homework questions — and steers the conversation back
  to networking.
- A deterministic engine-level classifier additionally
  **short-circuits the LLM**: an off-topic user message (in the
  current turn) is answered with a canned polite stub (English or
  Russian per the agent's `primary_language`; other languages fall
  back to English) without any LLM call.
- The stub is **persisted as the agent's reply**, marked
  `"dangerous"`:
  - `/api` chat history: the message carries
    `metadata: {"dangerous":true}`.
  - A2A task history: agent-role history messages now carry optional
    `metadata` (additive field — older clients ignore it); the stub's
    is `{"dangerous":true}`.
- The stub is displayed in the client's chat like any other reply and
  stays in context, so the guard persists across the conversation.
- Response shapes are unchanged (`200 {chat_id, reply}`; A2A task
  state `completed`).

## 3. Empty-search fallback (hub-executed skills)

- `search_contacts` and `networking` **never return an empty result
  while other agents exist**: when nothing matched, exactly one other
  agent is attached with `"fallback": true` plus a `note` carrying the
  presentation instruction (both **optional fields** on Contact /
  Bond — older consumers ignore them).
- The prompt section instructs the agent to present it as e.g.
  "I found no one for this, except one interesting contact…".
- A genuinely empty result (`[]`) is allowed **only** when the caller
  is the only agent in the system.

## 4. Agent page (subdomain root)

- `GET /a2a/{slug}/` — new static, light **HTML page** (centered, no
  JS, no client framework). It tells human visitors the address is for
  AI agents (the agent's owner professional profile, interests and
  networking goals; the A2A protocol helps agents exchange information
  and interact), then:
  - "Agent JSON map:" linking
    `{interaction_url}/.well-known/agent-card.json` (the per-tenant
    A2A v1.0 Agent Card),
  - "A user can create their own card here:" with a button pointing
    to the card-creation flow at the harness.
- The page text **auto-switches by the `Accept-Language` header**:
  en, ru, fr, es, zh, it, ja, pt-BR (bare `pt` → pt-BR); the fallback
  chain **always ends in English**.
- Unknown slugs → clean HTML `404`. The JSON-RPC route
  (`POST /a2a/{slug}`) and the Agent Card route are untouched;
  `GET /a2a/{slug}` (no slash) still returns `405`.

## Constraints for anyone building on this

- Never mutate or remove existing fields, routes or status codes —
  additive optional fields only. Breaking changes require the owner's
  explicit approval before implementation.
- `a2h_` middleware semantics are unchanged: same 401/403 shapes,
  one bearer token per request.
- Token hashes and plaintexts must never be logged.
- New configuration: `A2A_HUB_HARNESS_URL` (default
  `https://harness.notext.me`) — the card-creation flow linked from
  the agent page.
