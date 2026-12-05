# Agent dotfiles

Status: **removed** (2026-12-05, [re-scope onto kagent](../../ROADMAP.md#decisions)). Mainloop no
longer reads a dotfiles repository, pins or serves bundles, or sends dotfiles on a kagent
`CreateSession`. The `/dotfiles`, `/projects/{project_id}/dotfiles`, `/sessions/{session_id}/dotfiles`
and `/sessions/{session_id}/dotfiles/refresh` routes, the MCP listener's `GET /dotfiles/{digest}`,
the Settings and project-page sections, the "dotfiles changed" hint and the session page's pin are
gone, and their tables are dropped (migration `01181`). Sessions created before keep whatever
kagent already laid out for them; nothing new arrives.

Agent dotfiles carried the owner's standing context into agents as native user-level files, from
one directory of a git repository (owner-wide, with a per-project override), exported server-side,
secret-scanned, pinned to a commit per Session and laid out read-only by kagent before each turn.

## Where each part went

| What dotfiles carried                                                     | Now                                                                                     |
| ------------------------------------------------------------------------- | --------------------------------------------------------------------------------------- |
| `AGENTS.md` (and `CLAUDE.md`): owner-level instructions                   | [Owner instructions](owner-instructions.md), rendered into every brief and main context |
| `skills/<name>/**` (Claude and Codex)                                     | Agent Plugins bundle on kagent AgentTemplates (infrastructure)                          |
| `agents/<name>.md`: Claude subagents                                      | Agent Plugins bundle (infrastructure)                                                   |
| `commands/<name>.md`: Claude slash commands                               | Agent Plugins bundle (infrastructure)                                                   |
| `claude/settings.json`: `autoMode` lists and `permissions` allow/deny/ask | No home yet: see below                                                                  |
| Owner memory's "Already in your dotfiles" flag and "Move to dotfiles"     | "Move to instructions" ([owner memory](owner-memory.md))                                |

## No new home yet

These are for the infrastructure repository's plugin bundle or AgentTemplate settings. Mainloop
does not deliver them and adds no mechanism for them.

- **Claude permission and auto-mode rules** (`claude/settings.json`): `permissions.allow`, `deny`
  and `ask`, and `autoMode.environment`, `allow`, `soft_deny` and `hard_deny`, which the Claude SDK
  runner joined under the harness's own settings layer, ahead of its ask rules and approval hook.
  A plugin cannot set them; they need the AgentTemplate's settings.
- **Hooks**, **MCP server configuration**, `env` and every other `settings.json` key: dotfiles
  refused these on purpose, so they were never delivered, and still have no owner-level path.
- **A per-project override**: a project's own dotfiles source replaced the owner's skills and
  subagents for that project's sessions. Project instructions cover the text, not the skills.
- **Read-only layout with restore**: kagent rewrote the files from the pinned bundle at every start,
  so an agent's edits never persisted.
- **Pinning and refresh**: a Session kept one commit until the owner refreshed it, and a fork kept
  its source's. A bundle on the AgentTemplate follows the template's rollout instead.
- **Codex execpolicy rules** (`CODEX_HOME/rules`) and Codex custom agents (`agents/*.toml`) were
  never mapped.
