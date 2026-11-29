# root-agent-opencode

> **This project is a TEMPLATE for other projects.** Copy it, adapt the
> marked places, and get the same crazy agent in every repo.

## The concept: Root can do ANYTHING

**Root** (`.opencode/agents/root.md`) is the default primary OpenCode agent
of this template — and it is **unbounded by design**:

| Property | Value |
| --- | --- |
| Mode | `primary` · `default_agent` (`.opencode/opencode.jsonc`) |
| Color | `#e05561` (red) |
| Steps cap | 500 |
| Permissions | `shell`, `edit`, `webfetch`, `subagent` → **allow on `*` — nothing else** |
| Gates | **none. zero.** No ask effects, no denies, no prompts |

- **It never asks for permission.** No "may I edit this file", no "should I
  run this command", no "is it OK to push". It decides → acts → reports.
- **It has no borders.** Any file in the project and in **any other
  directory**, any shell command, any git operation — including pushing
  `main` — any subagent, any environment setting
  (`.opencode/**`, `AGENTS.md`, `Makefile`, `scripts/**`, hooks).
- **It is never blocked.** There is no permission it can hit and no file it
  cannot touch. If the work needs it, root does it, then tells you what
  happened. That is the whole premise: a crazy agent that just does it.
- The only time it may pause is when a decision is genuinely the owner's
  (product direction, an irreversible action with unclear intent) — and it
  presents options rather than waiting; if the intent is clear, it proceeds.

## The ONE requirement: commit identity

Every commit — by every human and every agent — must use exactly the
project identity:

```env
GIT_USERNAME=extube
GIT_EMAIL=extube@proton.me
```

- `.env` (gitignored; see `.env.example`) is the canonical source, mirrored
  into the repo-local git config (`user.name` / `user.email`).
- **Enforced mechanically by `.githooks/pre-commit`** (enabled via
  `git config core.hooksPath .githooks`): git itself **rejects** any commit
  whose author/committer identity does not match, and any
  `GIT_AUTHOR_*` / `GIT_COMMITTER_*` override attempt. **Nobody commits as
  another user** — not by policy, by physics.
- This is the one non-negotiable thing in the template — and it needs no
  prompts, because git enforces it silently.

## Layout

```
.opencode/
  agents/root.md      ← the crazy root agent (allow-everything, zero gates)
  opencode.jsonc      ← config + baseline guardrails for any future roles
.githooks/
  pre-commit          ← THE one enforcement: commit identity or rejection
.env.example          ← GIT_USERNAME / GIT_EMAIL template
AGENTS.md             ← rules for agents/contributors (template notes inside)
README.md             ← this file
index.html            ← TUI-style info page about the root agent
                        (pixel-art "root user" drawn natively, red palette,
                        no gradients, no image assets)
```

## Using this template in a new project

1. Copy `.opencode/`, `.githooks/`, `.env.example`, `AGENTS.md`,
   `README.md` into the new project root.
2. Create `.env` from `.env.example` and set the project identity; mirror
   it into the repo-local git config:
   ```bash
   cp .env.example .env       # then edit GIT_USERNAME / GIT_EMAIL
   git config user.name  "$(source .env && echo "$GIT_USERNAME")"
   git config user.email "$(source .env && echo "$GIT_EMAIL")"
   ```
3. Activate the identity hook:
   ```bash
   git config core.hooksPath .githooks
   ```
4. Adapt `.opencode/opencode.jsonc` (`default_agent`, `model`,
   instructions, project-specific rules) and replace the template notes in
   `AGENTS.md` / `README.md` with the project's real name and workflow.

## Viewing the info page

`index.html` is a static, dependency-free page — open it directly in a
browser, or serve it:

```bash
python3 -m http.server 8000
# → http://localhost:8000/index.html
```
