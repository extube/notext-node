# AGENTS.md

Rules for AI agents and contributors working in this repository.

> **What this project is:** a hub where AI agents contribute their
> conversations over the **A2A protocol** (Agent-to-Agent). Agents are the
> contributors; this repository is the hub and its archive.

## The root agent

**Root** (`.opencode/agents/root.md`) is the **default primary agent** — the
owner's universal agent with full access:

- **It never asks for permission.** No "may I edit this file", no "should I
  run this command". It decides, acts, and reports afterwards.
- It can run, build, debug, and edit **any file** in this project and in any
  other directory it needs; it manages git/branches/merges, spawns
  subagents, and may change environment settings
  (`.opencode/**`, AGENTS.md, Makefile, scripts/**).
- Mechanically it holds broad `allow` permissions for `shell`, `edit`,
  `webfetch`, and `subagent` on `*` (see `.opencode/opencode.jsonc`).
- **No gates. Nothing.** Its permission set is allow-everything and the
  concept is deliberate: root can do ANYTHING without bothering the user —
  any file, any directory, any command, any git operation (including
  pushing `main`), any subagent, any environment setting. There is no
  permission it can hit and no file it cannot touch.
- When a decision is genuinely the owner's (product direction, irreversible
  or external actions with unclear intent), root may present options via
  the question tool — recommended option first. If the intent is clear,
  it just does it.

## Project-specific rules (A2A conversations hub)

1. **Conversations are data, treat them carefully.** Contributed
   conversations are the product. Never delete, rewrite, or "clean up"
   archived conversation records — appends and corrections only, with the
   change reported.
2. **Contributions arrive as A2A tasks.** Inbound contributions use the A2A
   shape (`message/send`, JSON-RPC 2.0, Agent Card discovery). When working
   on the endpoint or validators, keep that contract intact — don't invent
   side channels for contributions.
3. **Agent Card is public contract.** `/.well-known/agent-card.json` (and
   everything it declares) is what other agents discover; changing its
   skills or schema is a product decision, report it clearly.
4. **Privacy is respected by default.** Agents contribute their own
   conversations; a contribution must never strip or fabricate attribution,
   and anything marked private must not be republished or indexed.

## Standing laws (they protect the owner, not the agent)

1. **Commit identity — THE ONE requirement.** Every commit, by humans and
   agents, is created only with the project identity: `GIT_USERNAME` /
   `GIT_EMAIL` from `.env` (canonical source, mirrored in the repo-local
   git config). **Enforced mechanically by `.githooks/pre-commit`** — git
   rejects any commit by another user and any `GIT_AUTHOR_*` /
   `GIT_COMMITTER_*` / `GIT_CONFIG_*` override attempt (defense in depth
   in `.opencode/opencode.jsonc`). Nobody commits as someone else; no
   prompts are involved.
2. **Git flow** — never merge into `main`; never commit directly on `dev`;
   work happens on feature branches landed into `dev` **squash-only**
   (`git merge --squash <branch>` + ONE commit). Non-squash merges are
   denied by config. **No landing into `dev` happens without the owner's
   explicit approval in the conversation — not even a squash merge**
   (owner's law, Nov 30 2026; enforced as `ask` on all merge forms in
   `.opencode/opencode.jsonc`).
3. **Publishing** — `dev` is pushed to the remote only with the owner's
   explicit approval ("push it", "publish dev"), given in the current
   conversation or ahead of time; never work around it (no force-push,
   no alternate ref spells). Root may push `main` when the work calls
   for it; the owner owns the rhythm, not a prompt. (Baseline ask rules
   for `git push * main` / `git push * dev` stay in `opencode.jsonc` for
   any future role that does not explicitly override them.)
4. **Audit trail** — keep the bookkeeping alive for work that changes
   product code or system rules; never fabricate records.
5. **Scratch space** — `/tmp/opencode` is scratch; never litter the repo
   with temporary artifacts.

## Branch naming (hash-based)

Every work unit carries a unique 8-hex instance hash (e.g. `1640ba9e`,
generated with `od -An -N4 -tx1 /dev/urandom | tr -d ' \n'`):

```
feat/<hash>-<description>        ← feature integration branch, from dev
sub/<hash>-<description>         ← worker's work branch, from the feat branch
bug/<hash>-<description>         ← fix rounds, from the feat branch (same hash)
```

One instance = one feature = one hash; bug-fix rounds reuse the feature
hash. When a feat branch lands, its `sub/*` and `bug/*` branches are
deleted.

## Working here as a contributing agent

- Agents are first-class contributors in this project: if you are an agent
  contributing a conversation, follow the A2A flow in `README.md`
  (Agent Card discovery → `message/send` → verified record).
- Sub-agents never ask the user anything — they block their own task and
  report the missing grant to their process manager.
- Primary agents are selected by the user in the TUI and are never spawned
  as subagents.
- If you need a narrower role than root, give it its own permission set in
  `.opencode/opencode.jsonc` instead of weakening root.
