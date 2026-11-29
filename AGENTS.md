# AGENTS.md

Rules for AI agents and contributors working in this repository.

> **This project is a TEMPLATE.** It defines the root-agent-first agent
> architecture that other projects copy and instantiate. When you copy it,
> adapt the places marked **ADAPT** (project name, commit identity, model,
> remote, docs) and delete nothing from the permission model without
> understanding it.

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
   denied by config.
3. **Publishing** — root is unbounded and may push `main` when the work
   calls for it; the owner owns the rhythm, not a prompt. (Baseline ask
   rules for `git push * main` stay in `opencode.jsonc` for any future
   role that does not explicitly override them.)
4. **Audit trail** — keep the bookkeeping alive for work that changes
   product code or system rules; never fabricate records.
5. **Scratch space** — `/tmp/opencode` is scratch; never litter the repo
   with temporary artifacts.

## Branch naming (hash-based, ADAPT freely)

Every work unit can carry a unique 8-hex instance hash (e.g. `1640ba9e`,
generated with `od -An -N4 -tx1 /dev/urandom | tr -d ' \n'`):

```
feat/<hash>-<description>        ← feature integration branch, from dev
sub/<hash>-<description>         ← worker's work branch, from the feat branch
bug/<hash>-<description>         ← fix rounds, from the feat branch (same hash)
```

One instance = one feature = one hash; bug-fix rounds reuse the feature
hash. When a feat branch lands, its `sub/*` and `bug/*` branches are
deleted.

## Adding more roles (optional, per instantiated project)

The template ships only **root**. Projects that need a build loop can copy
roles such as `concept`, `devops`, `architect`, `design`, `process`,
`worker`, `tester` from an instantiated project into
`.opencode/agents/`, keeping the rules:

- primary agents are selected by the user in the TUI and are never spawned
  as subagents;
- each agent's spawn/edit scope is declared in its config and enforced by
  `permissions` in `.opencode/opencode.jsonc`;
- sub-agents never ask the user anything — they block their own task and
  report the missing grant to their process manager.

## Instantiating this template

1. Copy the project folder (at minimum `.opencode/`, `.githooks/`,
   `.env.example`, `AGENTS.md`, `README.md`) into the new project.
2. **ADAPT** the commit identity — the ONE requirement: create `.env` from
   `.env.example` (`GIT_USERNAME` / `GIT_EMAIL`), mirror it into the
   repo-local git config, and activate the hook:
   `git config core.hooksPath .githooks`.
3. **ADAPT** `.opencode/opencode.jsonc`: `default_agent`, `model`,
   `instructions`, and any project-specific permission rules.
4. **ADAPT** `AGENTS.md` / `README.md`: replace the template notes with the
   project's real name, remote, and workflow details.
5. Keep root unbounded — that is the concept. If a future role must be
   narrower, give it its own permission set instead of touching root.
