# Work items

Status: **slice 1 accepted, not implemented**; slices 2 and 3 proposed. Nothing on this page is
implemented yet. It is the design for a layer above tasks; the slices at the end say what ships
first, and the [slice 1 contract](#slice-1-contract) is what the first pull requests build to.
Where this page differs from [tasks](tasks.md), [chat](chat.md) or the [Board](board.md), those
pages describe today.

## Why

The owner's asks arrive as chat prompts to main or to a project supervisor and live only in the
transcript. A task is an agent run, not an ask: one ask can take several tasks (a plan, a build, a
review, a fix), and some asks never get a task. So an ask that was not delegated at once is easy to
lose, and the Board can only show runs, not what the owner asked for.

A **work item** (an "item" for short) is one tracked ask. The word "card" stays reserved for
approval requests.

## Two tiers, per item

The tier belongs to the item, not to the project or repository:

- **Internal**: the item lives in Mainloop only.
- **Tracked**: the item is linked to one issue in an external tracker, reached through an explicit
  adapter: GitHub Issues first, then GitLab.

A project may have a **tracker setting** (which tracker, which project in it) and a **capture
default**, `internal` (the default), `issue` or `ask` ([below](#capture)). Neither forces a tier. Any item in any project can be internal, and a project with a tracker
holds internal and tracked items side by side. Nothing assumes that a repository maps to one
tracker mode, and tasks and pull requests on the same repository can serve either kind of item.

Example, one GitLab repository at work, `team/payments`, with tracker setting GitLab:

- "Fix the retry bug in #318" adopts GitLab issue 318: item `W-40`, tracked.
- "Add a rate limit to the refund endpoint" is captured with the default: item `W-41`, which files
  a new GitLab issue.
- "Try a faster test setup locally, don't file anything" is captured internal: item `W-42`.
- A week later the owner says "make W-42 a real issue": it is promoted and files GitLab issue 331.

All four have tasks and merge requests on `team/payments`, and all four sit on the same Board.

**Promotion** turns an internal item into a tracked one by filing an issue (or adopting an existing
one) and linking it. It is one way: a tracked item is never unlinked back to internal (dropping the
item is the way out), so the item and its issue never disagree about whether a link exists. The
filing is a reconciled remote write like any other (below).

### Tracked under: roll-up

Status: proposed, **expect to tune**; ships in slice 2 at the earliest, kept minimal.

Much of the owner's work is too granular for a shared tracker, yet belongs to an issue colleagues
follow. So an **internal** item can be **tracked under** one open tracker issue, its parent. The
item stays internal: no issue is filed for it, and nothing granular goes to the tracker. Many items
can sit under one issue. This is separate from promotion (one item becomes one issue); a tracked
item has its own issue and is never tracked under another.

- **Capture suggests it.** When an ask clearly belongs to an open issue the project's items already
  touch, the agent records the item internal and says so: `Tracked: <title> (internal, under #318)
· <link>`. "Not under #318" or "under #320" corrects it.
- **Updates are digests.** The agent does not comment per step. It posts a short summary on the
  parent issue when an item under it finishes or its pull request merges, or when the issue's own
  state should change (all items done: it proposes closing; it does not close the parent itself).
  Digests are debounced per issue (one per window, `tracker_digest_window`, a project setting,
  default an hour) and written through the reconciler like any comment.
- **Board.** Items under one issue group beneath a collapsible card for that issue, in the column of
  their most urgent item.

The tracker interface is generic: an adapter implements create, look up by marker or id, read since
a cursor, comment, and set state, plus its own config fields. Another tracker is a new adapter, not
a change to the item model.

## The item

| Field       | Meaning                                                                        |
| ----------- | ------------------------------------------------------------------------------ |
| `ref`       | Short per-owner id, `W-42`, shown in chat and on the Board                     |
| `project`   | The project, or none (an owner-level ask)                                      |
| `title`     | One line, written by the capturing agent, editable                             |
| `ask`       | The owner's own words, quoted, never paraphrased                               |
| `sources`   | Chat messages the ask came from (conversation and message id), first is origin |
| `state`     | `open`, `done`, `dropped` or `merged` (into another item)                      |
| `links`     | Tasks that serve it, and through them their pull or merge requests             |
| `decisions` | Owner decisions recorded on it, plus those of its linked tasks (derived)       |
| `parent`    | For an internal item, the tracker issue it is tracked under, if any            |
| `external`  | Absent for internal; tracker kind, issue id, number, URL, last remote version  |

Item state is the owner's ask, not the agents' work. It is kept apart from task status, agent
activity, attention and publication: an item does not become "working" because a task runs, and a
task completing does not close an item. "Working", "Needs you" and "Waiting" on the Board are
derived from the linked tasks at read time. An item becomes `done` when an agent marks it with
evidence (a merged pull request or a completed report it names) or the owner does; the owner can
reopen it.

## Capture

The agent that receives the ask records it: main for the owner's chat, a supervisor for a message
the owner sends it directly. It does not prompt first. It files the item with the project's capture
default and replies in one line:

`Tracked: <title> (internal | issue #N) · <link> · make it an issue`

**Capture default**, per project:

- `internal` (the default): the item stays in Mainloop; "make it an issue" promotes it later.
- `issue`: the agent opens the tracker issue itself, through the reconciler.
- `ask`: the agent asks the owner one question ("file this as an issue?") before filing, for
  repositories where issues are visible to colleagues. Until answered, the item is internal.

The owner's words override the default: "internal only", "file it", "that's #318" (adopts the
existing issue). With no tracker setting, or no project, an item is internal.

**What counts as actionable.** An ask is an item when it asks for a change or a deliverable that
outlives the current turn: anything the agent would delegate, `supervisor_send`, file as an issue,
or answer with "I'll do that later". A rule of thumb: an item exists before the first `delegate`
or `supervisor_send` that serves it. Not items: questions ("what are cards?"), status checks,
approvals and answers to cards, instructions about how agents should behave (those are memory or
instructions), and chat.

**Follow-ups amend.** A message that refines, narrows or adds to an open item amends it instead of
creating a new one: the message is added as a source, the agent edits the title or ask summary if
needed, and passes the amendment to the item's running tasks with `follow_up` or `supervisor_send`.
The reply is `Amended: <title> · <link>`. Before creating anything, the agent lists the project's
open items; a match is an amendment.

**Corrections.** The owner corrects in plain words, and the agent applies them: "that's part of
X" moves the sources and links into X (this item becomes `merged`); "don't track that" sets
`dropped`; "make it an issue" promotes; "split that" creates a second item from the same source;
renames and project moves are edits. The Board offers rename, drop, reopen and promote directly.
Every change is an item event with its actor.

**Hand-off and lifecycle.** `delegate` and `supervisor_send` take an optional `work_item_id`. Main
captures and passes the id; the supervisor links its workers and their pull requests to the same
item. A task serves at most one item. On the Board the item moves Working (a linked task runs),
Waiting (linked tasks wait: review, CI, the owner's merge) and Done once the pull request merges and
the agent marks the item done, naming the merge as evidence. For a tracked item, the agent comments
the pull request link on the issue when it opens, and closing the item closes the issue, both
through the reconciler.

The server fills `sources` itself from the calling session's open turn (the user message the
delivery answers), so an agent cannot attribute an ask to a message the owner did not send. Main's
`pending_add` and `pending_done` are retired: pending records become owner-level items.

### Worked example

From the chat that produced this page, in `oldsj/mainloop` (capture default `internal`):

1. Owner: "I want a kanban view of my work." Main records item `W-17` and replies
   `Tracked: Board view of tasks (internal) · <link> · make it an issue`, then
   `supervisor_send` with `work_item_id: W-17`. The supervisor delegates the work; its task links to
   W-17, and W-17 shows under Working.
2. Owner: "and an icon for it in the left bar." Same ask, refined: main adds the message to W-17's
   sources, `follow_up`s the running task, and replies `Amended: Board view of tasks · <link>`.
3. Owner: "what are cards?" A question: main answers it, no item.
4. Owner: "skip linear, it was just an example" about the design ask `W-18`: an amendment to W-18.
5. The Board pull request opens: W-17 sits in Waiting on CI and review. It merges, the worker
   reports done, the supervisor marks W-17 `done` with the merge as evidence, and W-17 moves to Done.
   Had W-17 been GitHub issue #600, the pull request link would have been commented on #600 and
   the issue closed with it.

## Sync with external trackers

Every remote write (file, adopt, comment, state change) follows the reconciler rule. The MCP call
or API request writes an intent row (`work_item_syncs`) with an explicit state (`pending`,
`dispatching`, `uncertain`, `done`, `refused`, `superseded`) and an idempotency key
(`wi:<item>:<op>:<n>`), in the transaction that checks the caller's credential. A loop in the API
process claims the row, commits, then makes the one remote call with no transaction open. An
unknown outcome is resolved by reading the remote side before any retry, never by sending again.
GitHub and GitLab have no idempotency key for a create, so the body carries a hidden marker
(`<!-- mainloop:work-item <id> -->`), as [issue writes](issue-writes.md) already do, and the loop
looks for it. The item links to the issue only once the write is `done`; until then it shows as
filing.

Mainloop writes to a tracker only: filing the issue for a new or promoted item, commenting with the
pull or merge request that serves it, and closing or reopening the issue when the item is marked
done or reopened in Mainloop. Inbound changes
come from a per-project poll (Mainloop receives no tracker webhooks today), using the tracker's
`updated since` cursor, and only for issues that back an item. Issues the owner never captured or
adopted do not appear.

**Who wins.** The tracker is authoritative for title, description and open or closed, because
other people edit it. Mainloop is authoritative for sources, links, decisions and the item's ref.
Before an outbound state or title write, the loop reads the issue: if it changed since the version
Mainloop last saw, the remote edit wins, the intent ends `superseded`, and the item takes the
remote value. A close finds the issue already closed (by a `Closes #n` in the pull request, or a
colleague) and ends `done` without a second write. An issue closed remotely makes the item `done`,
reopened makes it `open`.

**Credentials.** GitHub uses the App installation already scoped to the project's repository
(Issues: read and write, which the App holds). A GitLab token lives in 1Password and reaches the
server the way the personal tools' credentials do: an optional server-side Secret, never in a
Session or a brief, named by the tracker setting (`credential: mainloop-gitlab-<name>`). No tool
takes a token, URL or repository argument; the tracker setting fixes them. A tracker whose
credential is missing or refused raises one Needs-you item for the project; its items keep their
last synced state, and new captures fall back to internal until it is fixed.

## Board

Items are the primary cards, internal and tracked together in the same columns. Each card shows
its ref, title, project, a small source marker (`internal`, `GitHub #123`, `GitLab #331`), its
linked tasks nested with their status, and pull-request chips. Its column is derived:

- `done`, `dropped`, `merged` go to **Done** (dropped and merged hidden by default);
- any linked open task needs the owner: **Needs you**;
- any linked task running: **Working**;
- otherwise **Waiting**, with a "not started" mark when no task is linked yet.

A task that serves no item is its own card, as the Board shows it today. The standing supervisor
task is never a card.

## Slices

Each slice ships to production on its own. Migration numbers are the next free ones above `main`
and open pull requests at implementation time, re-checked before each pull request merges.

1. **Internal items, capture, Board.** Accepted; the contract is [below](#slice-1-contract).
   Migrations `01120_work_items.sql` and `01130_retire_pending.sql`.
2. **GitHub Issues adapter.** Proposed.
   - Migration `<next>_work_item_trackers.sql`: `project_trackers` (project, kind, config,
     credential name, poll cursor, health), nullable `work_items.external_*`, `work_item_syncs`.
   - Contract: `GET`/`PUT`/`DELETE /projects/{id}/tracker`, `WorkItem.external` and sync state,
     `POST /work-items/{id}/promote`, `tier` on create. `projects.work_item_capture` values
     `issue` and `ask` start to act.
   - Tracked-under roll-up (expect to tune): nullable `work_items.parent_external_*`,
     `project_trackers.digest_window`; `parent` on `WorkItem` and `work_item_update`.
   - MCP: `tier` (`default`, `internal`, `issue`) on `work_item_create`; `work_item_adopt(project_id,
number)`; `work_item_promote(id, number?)`. The `mainloop_tracker_sync` loop and poll sweep. No
     new App permission.
3. **GitLab.** Deferred by the owner. Migration `<next>_tracker_gitlab.sql` (the `gitlab` kind:
   base URL, project path). Contract: GitLab fields on the tracker setting. MCP: none new; adopt
   and promote take an issue iid. Marker-based lookup as for GitHub. The deployment adds the
   1Password item and Secret.

Default tests use a fake for each tracker and scratch PostgreSQL; a live check per adapter is an
opt-in proof, not CI.

## Slice 1 contract

Status: **accepted**, not implemented. This is the contract the slice-1 pull requests build to.
Internal items only: no tracker, no `external`, no `parent`. Where this section is more precise
than the design above, it wins for slice 1.

### Data: `01120_work_items.sql`

- `work_item_counters (user_id PK, last integer)`: the per-owner ref sequence, bumped with
  `INSERT … ON CONFLICT DO UPDATE SET last = last + 1 RETURNING last` in the creating transaction.
- `work_items`: `id` (uuid text), `user_id`, `number` (`UNIQUE (user_id, number)`; the ref is
  `W-<number>`), `project_id` (nullable, `REFERENCES projects (id)`), `title` (1–200 chars), `ask`
  (1–8000 chars), `state` (`open`, `done`, `dropped`, `merged`), `merged_into_id` (nullable self
  reference, set exactly when `state = 'merged'`), `request_key` (nullable, `UNIQUE (user_id,
request_key)`: the caller's `request_id` for create), `version` (bumped on every change),
  `created_at`, `updated_at`, `closed_at` (set when the state leaves `open`, cleared on reopen).
- `work_item_sources`: `id`, `work_item_id`, `session_id` (nullable, `ON DELETE SET NULL`),
  `message_id` (nullable; the delivery id of the owner's message), `excerpt` (the first 280
  characters of the message), `added_at`; `UNIQUE (work_item_id, message_id)`. The earliest is the
  origin.
- `work_item_events`: `id` (bigserial), `work_item_id`, `kind` (`created`, `edited`,
  `state_changed`, `source_added`, `task_linked`, `task_unlinked`, `merged_into`, `absorbed`),
  `actor_kind` (`owner`, `main`, `supervisor`, `task`, `mainloop`), `actor_session_id`,
  `actor_task_id`, `data` (jsonb: changed fields as `from`/`to`), `evidence_refs` (text[]),
  `created_at`.
- `tasks.work_item_id` (nullable, `REFERENCES work_items (id)`), not a link table: a task serves at
  most one item, and an item's pull requests are its linked tasks' pull requests (the task
  projection already carries them). A trigger keeps the item's owner equal to the task's owner,
  as `tasks.topic_id` does.
- `projects.work_item_capture` (`internal`, `issue`, `ask`; default `internal`). Only `internal`
  acts in slice 1; the column ships now so the project settings contract is stable.
- Down drops all of it.

### Data: `01130_retire_pending.sql`

Ships with the removal of `pending_add` and `pending_done`, after the work-item tools exist.

- Every `topic_records` row of kind `pending` becomes an owner-level item (`project_id` null):
  `title` its first line cut to 120 characters, `ask` its full text, `state` `open` or `done` as
  the record was (`closed_at` the record's `created_at` for a done one, the only time known),
  numbers allocated per owner in `created_at` order. Its source is the record's session with no
  message id. A `created` event by `mainloop` holds `migrated_from` (record id, topic id, topic
  name, session id, created_at).
- The pending rows are then deleted and `pending` leaves the `topic_records.kind` check.
- Down puts `pending` back in the check, recreates the records from `migrated_from`, and deletes
  those items.

### Who may change an item, and to what

| From      | To        | Who                                                                     |
| --------- | --------- | ----------------------------------------------------------------------- |
| `open`    | `done`    | Owner (no evidence needed); main or a supervisor with evidence (below)  |
| `open`    | `dropped` | Owner, main, supervisor                                                 |
| `open`    | `merged`  | Only through merge, into another open item                              |
| `done`    | `open`    | Owner, main, supervisor (reopen: the owner's call, applied by an agent) |
| `dropped` | `open`    | Owner, main, supervisor                                                 |

Any other change is `409 invalid_transition`; a change to the current state is a no-op that
returns the item. A `merged` item cannot change.

**Done needs evidence from an agent.** An agent's `state: done` names at least one evidence ref
and is accepted when either:

- a task linked to the item is `completed`, or its pull request is `merged` in the task
  projection, and an evidence ref names that task id or that pull request's URL; or
- the call answers the owner's own message (the open owner turn, below), which is recorded as
  `message:<id>` evidence: the owner said it is done.

Otherwise `422 evidence_required`. Nothing closes an item automatically: a merge or a completed
task only makes the item eligible, and the supervisor (or main) marks it done when the worker
reports, naming the merge.

Reopening clears `closed_at`. Linked tasks are untouched by any item state change, and an item's
state never changes a task.

### REST

All owner-scoped, like every other resource. `{work_item_id}` takes the id or the ref (`W-42`).

- `GET /work-items` → `WorkItemList {items: WorkItem[]}`. Query: `state` (repeatable; default
  `open`), `project_id` (an id, or `none` for owner-level items), `closed_after` (date-time; only
  narrows closed states), `limit` (1–500, default 200). Open items newest first, closed ones by
  `closed_at` descending.
- `POST /work-items` with `WorkItemCreate {request_id, title, ask, project_id?}` → `201 WorkItem`.
  The same `request_id` returns the first item. An owner-created item has no source.
- `GET /work-items/{work_item_id}` → `WorkItemDetail`: the item plus `sources` and `events`.
- `PATCH /work-items/{work_item_id}` with `WorkItemUpdate {title?, ask?, project_id? (null makes
it owner-level), state? (open | done | dropped), expected_version?}` → `WorkItem`. A stale
  `expected_version` is `409 version_conflict`.
- `POST /work-items/{work_item_id}/merge` with `{into}` (id or ref) → the target `WorkItem`.
  Sources and linked tasks move to the target, the item becomes `merged`. Both must be open and
  different (`409 invalid_transition`).
- `TaskCreate.work_item_id` (optional, id or ref) links the new task; `Task.work_item_id`
  (nullable) reads it back.

`WorkItem`: `id`, `ref`, `project_id`, `title`, `ask`, `state`, `merged_into` (id or null),
`task_ids`, `source_count`, `version`, `created_at`, `updated_at`, `closed_at`.
`WorkItemSource`: `conversation_id` (session id or null), `message_id`, `excerpt`, `added_at`,
`origin`. `WorkItemEvent`: `id`, `kind`, `actor {kind, task_id?}`, `data`, `evidence_refs`, `at`.

Errors use the existing shapes: `404` for an unknown or other owner's item; `409` with a `code`
of `invalid_transition`, `version_conflict`, `item_closed` (linking a task to an item that is not
open), `already_linked` (the task serves another item), `standing_task` (a standing supervisor
never serves an item) or `project_mismatch`; `422` for validation and `evidence_required`.

Every change publishes `work_item:updated` `{work_item_id, ref, version}` in its transaction. A
task whose link changes also publishes `task:updated`.

### MCP

| Tool               | Input                                                                                                                  | Result                                                       |
| ------------------ | ---------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------ |
| `work_item_create` | `request_id`, `title`, `ask`, `project_id?`                                                                            | `{id, ref, url}`; text `Tracked: <title> (internal) · <url>` |
| `work_item_list`   | `project_id?` (or `none`), `state?` (`open` default, `done`, `dropped`, `merged`, `all`)                               | refs, titles, states, task counts                            |
| `work_item_get`    | `id` (id or ref)                                                                                                       | the item, sources, linked tasks, last events                 |
| `work_item_update` | `id`, `title?`, `project_id?`, `state?`, `evidence_refs?`, `amend?`, `ask_append?`, `link_task_id?`, `unlink_task_id?` | the item; text `Amended: <title> · <url>` on amend           |
| `work_item_merge`  | `id`, `into`                                                                                                           | the target item                                              |

- **Sources come from the server.** `work_item_create` and `work_item_update` with `amend: true`
  add the calling session's open owner turn as a source: its newest delivery in an open state
  (`recorded`, `sending`, `delivered`) whose source is the owner (`user`). Without one, create
  records no source, and `amend` is `409 no_owner_turn`. A message already among the item's
  sources is not added twice. `ask_append` (with `amend` only) appends the owner's added words to
  `ask` after a blank line. Agents do not rewrite `ask`; the owner can, through the API.
- **Hand-off.** `delegate` and `supervisor_send` take `work_item_id?` (id or ref). `delegate`
  links the new task; a delegate without it from a task that serves an item links the child to
  the same item. `supervisor_send` links nothing (the standing supervisor serves many items): it
  prefixes the message with `[work item W-n]` so the supervisor passes it on, and makes an
  owner-level item the supervisor's project's (`project_mismatch` if it already has another).
  `link_task_id` and `unlink_task_id` link an existing task the caller may manage.
- **Who holds them.** Main (depth 0): all five, for any item of its owner. A supervisor: all five,
  for items of its own project (create fills `project_id` with it; owner-level and other projects'
  items are invisible, `404`). A code task: `work_item_get` for the item it serves only. No other
  actor gets them. All writes run in the guarded transaction like every other write tool.
- **Retired.** `pending_add` and `pending_done` are removed with migration `01130`, as are the
  pending counts in `topics` and in `TopicLine.pending` on `GET /main-thread` (and the main thread
  header's pending badge). `note`, `decide`, `topics` and `topic_open` stay.
- **Guidance.** The capture rule (record an actionable ask before the first `delegate` or
  `supervisor_send` that serves it, list open items first and amend a match, reply in one line,
  mark done with the merge as evidence) goes into main's context and the supervisor's standing
  guidance. The shared guidance version takes the next free version (13, after the main chat's async-by-default rule took 12) so running main sessions are given the
  new context.

### Board in slice 1

Items join the Board's existing client-side derivation (`docs/specs/board.md`) from one more
read, `GET /work-items?state=open&state=done&state=dropped&state=merged&closed_after=<24h ago>`,
refreshed on `work_item:updated`. The Board still adds no server state.

- Each item is a card: ref, title, project chip, an `internal` marker, its linked tasks nested
  with their status dots, and their pull-request links.
- Its column is the most urgent of its linked tasks' Board columns (Needs you, then Working, then
  Waiting). With no linked task, or none still shown, it is Waiting, marked "not started" when no
  task was ever linked. A done, dropped or merged item is in Done; dropped and merged are hidden
  unless "Show dropped" is on, and "Show older" pages back like tasks.
- A task that serves an item is not also its own card. Tasks that serve no item, owner-action
  cards and the idle-supervisor toggle behave as today. Filters and lanes use the item's project;
  an owner-level item is in "No project".
- A card offers rename, drop and reopen, through `PATCH`. It opens the item's page,
  `/work-items/<ref>`: title, the ask, sources with their excerpts and a link to the conversation,
  linked tasks, and the event history with actors.

## Decisions

Recorded from the owner's answers on 2026-11-30:

1. **Which issues show on the Board?** Only items that were captured or adopted (or promoted),
   not every open issue of a project.
2. **GitLab** is deferred; slice 3 waits.
3. **Who closes an item?** An item is done when its pull request merges and the agent reports:
   the supervisor or main marks it done with the merge as evidence. There is no "check it" state;
   the owner can reopen it.
