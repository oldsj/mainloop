# Owner instructions

Status: **implemented** (server: `server/internal/ownerinstructions`, `/owner/instructions`, task
briefs and the main session's context; web: Settings → Instructions). Tested with Postgres and
mocked API responses; not measured against a live agent. It replaces the owner-level `AGENTS.md`
that [agent dotfiles](agent-dotfiles.md) used to deliver.

The owner says some things to every agent in every project: how reports are written, what evidence
counts, which decisions are theirs, how reviews go. Owner instructions hold that text once and
render it into every brief and the main session's context, the same way
[project instructions](project-context.md#project-instructions) do for one project.

## What goes where

- **Owner instructions** (this spec): the owner's hand-written standing direction for every agent,
  in every project. Edited deliberately, like an `AGENTS.md`.
- **Owner memory** ([owner-memory](owner-memory.md)): short lines learned in chat and aged on
  purpose. A line that has held for months can be moved here.
- **Project instructions and memory** ([project-context](project-context.md)): the same, for one
  project.
- **Skills and subagents** are not Mainloop's. They ship as an Agent Plugins bundle on kagent's
  AgentTemplates, in the infrastructure repository.

## The text

One Markdown text per owner, written only by the owner. Agents read it and cannot change it.

- **Bound:** at most 8192 bytes of UTF-8, without NUL, after trimming surrounding whitespace. A
  longer text is refused with 422, not cut. It is half the 16 KiB a brief may hold, as project
  instructions are.
- **No secrets:** text that matches the secret scanner's patterns (private keys, known token
  formats, credentials in URLs, literal credential assignments) is refused with 422. Every agent
  reads it.
- **Versions:** every change is a new version (1, 2, …), and earlier versions are kept so a pinned
  brief can be rendered again. Version 0 with empty text means none were ever set. Saving empty
  text clears them as a new version. Saving the current text again changes nothing.
- **Conflicts:** a save names the version it was made from (`expected_version`). If the
  instructions changed since then, the save is refused with 409 and changes nothing.
- **Not policy:** saving needs no policy-write gate. Merge policy and every other server-side check
  apply whatever the instructions say.

### API

- `GET /owner/instructions`: `version`, `text`, `max_bytes` (8192) and `updated_at` (null at
  version 0).
- `PUT /owner/instructions` with `{text, expected_version}`: the saved instructions; 409 when
  `expected_version` is not current; 422 for text over the bound, not valid text, or holding a
  secret.

There is no list of earlier versions yet.

### In Settings

Settings → Instructions (`/settings#owner-instructions`) comes first, before Memory. It behaves as
the project page's Instructions section does: the saved version and when, a text box, the trimmed
UTF-8 byte count, Save only for a changed draft within the bound, "Save over version N" when the
saved version moved under the draft (another tab, or a 409), Discard draft, and the server's
message for any other refusal.

## Where it renders

**Task briefs.** Every task, with or without a project, carries the instructions in its first
message after `## Assigned work`, before the owner's memory and the project's sections:

```text
## Owner instructions (v3)
The owner's standing instructions for every agent in every project. Follow them unless the assigned
work, the project's instructions or memory, or the owner memory below say otherwise.

<text>
```

The version is pinned on the attempt by its first render (`owner_instruction_pins`), so a resend of
the brief carries the same text; a retry or reassign is a new attempt and gets the current version.
With no instructions the section is left out.

**The main session.** Its context block carries the current instructions after the guidance and
before the owner's memory. The block is given with the first message of each kagent Session, and
again when the guidance version moves (v13 moved it, so a running main got the instructions once).

**Running sessions** keep what they were given. An edit reaches the next task and the main
session's next context block, not a task session already briefed. Proposed: giving a running
session the changed instructions in front of its next message, as project instructions and owner
memory are.

**Precedence:** the assigned work, then project instructions, then project memory, then owner
memory, then owner instructions. Mainloop renders this order in text only.

## Test plan

- Versions, conflict, unchanged text, clearing, the bound, invalid text and a secret
  (`ownerinstructions` package, Postgres).
- A brief carries the section at the version pinned on its attempt, in order after the assigned
  work and before owner memory and project instructions; a later edit reaches the next attempt
  (`tasks`, Postgres and the kagent fake).
- The main session's context block carries it before owner memory, once (`sessions`).
- The Settings section: empty state, save, a 409 that keeps the draft, the bound (Vitest, MSW).
