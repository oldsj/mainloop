# Durable tasks

Blocked reports may include `owner_action`, a specific question or decision required from the
owner. This field is accepted only with outcome `blocked` and sets reason `owner_decision`.
It also stores a separate durable `owner_decision` with the report ID, attempt ID and action.
The attention projection includes that decision for the current active, unarchived attempt
until it is cleared. Native attention may change task status/reason to waiting/approval and
back without changing the owner decision. When both requests are pending, the inbox shows
both; answering the native question does not answer the owner decision. A generic
blocked/reconciliation or failed report does not create or clear an owner decision.
A progress or completed report from the same current attempt clears the decision;
task finality or replacement/removal of that attempt also clears it. Archived or retired
attempts cannot surface it. Task pages retain the reports and the existing actions and links.

Routine `progress` and `completed` reports remain durable and appear in Activity. They do not
enqueue a main-agent chat turn. Parent-task notifications retain their existing delivery;
blocked and failed reports still notify the main agent. The main agent reads routine results
through `task_get`, `task_list`, and standing task context on its next turn.

This routing also applies to a final `completed` report from an agent whose coding task was
already completed by verified merge: its report and event remain durable, with no main-thread
delivery and exactly one parent-task delivery when it has a parent. Replaying the same report
request creates no duplicate report or delivery. Recording it preserves the completed task's
status, publication projection, result reference and held capacity. The completed binding's
restricted tool scope and current authority checks still apply; Approval and protected-path
routes require the exact original owner receipt.

Implemented through S2: task/attempt/operation persistence, owner reads, project provider
preferences, transactional admission, S1 native provisioning/cancellation and durable task
notifications. MCP `delegate`, `report`, `task_get`, `task_list`, `task_history` and `task_cancel`
use shared durable task contracts and persisted role/depth/attempt authority. Main creates
supervisors; supervisors create direct children; children cannot delegate.

History before `e776537` describes the retired Python backend. Where other text on this page differs from the Go status, the Go status is current.

Reports are unverified claims with transactional recipient intents, current-authority routing
and native queue admission. Revoked unsent recipients are cancelled at promotion/send claim
and retained for authorized successor routing. Sending/uncertain outcomes are never replayed.
Explicit coordination completion requires no live children and confirmed runtime termination.
Coding task completion still requires S4 verified publication. Retry/reassign work for coordination
tasks ([task-handoff](task-handoff.md)) and stay unavailable for code tasks; retention cleanup is
also S3 scope. Offline fixtures
qualify deterministic behavior only, not live native/provider integration or published-head CI.

## Identity and state

A task records owner/project/topic, parent/root, creator binding, title/brief, code or
coordination mode, selected profile/source, optional inherited owner provider constraint,
status/reason, current attempt, version and timestamps. Code requires an owner-owned project
and typed branch/ref/depth. Coordination has no checkout or repository authority.

The server refuses a code task's checkout with 422 `invalid_checkout` when the branch or ref is
not a plain git name (a leading `-`, `..`, `@`, a `.lock` ending, spaces or any of `~^:?*[\`, empty
components, over 255 bytes) or starts with `refs/`, or when the depth is outside 0..1000. A brief over
16,384 bytes is refused with 422 `brief_too_long`. REST and MCP share these checks.

A code task also needs its project to resolve to a validated development environment (an explicit
version, or the accepted default of a followed environment). Without one the create is refused with
409 `project_environment_required` and nothing is recorded: the push gate attests only a workspace
pinned to an environment, so such a task could commit but never push. The owner's action is to select
an environment for the project (`PUT /projects/{id}/environment`) and delegate again. The refusal also
opens one Needs-you item, "Pick an environment for owner/repo", for the owner ([environments](environments.md#needs-you)), so it does not wait on the agent that hit it.

An omitted checkout `depth` is 0, which clones full history; a positive
value requests that shallow depth. Existing tasks keep the depth stored in their snapshot.

An omitted or empty checkout `ref` selects the repository's remote default branch. With both
`GIT_TRANSPORT_ENABLED` and `PUSH_GATE_ENABLED` enabled, Mainloop resolves that default or an
explicit branch, tag or commit through its repository-scoped GitHub App client before task
admission. The task and workspace store the full commit SHA; an unavailable ref returns `422`
with `checkout_ref_unavailable` and leaves no task, attempt, workspace or create plan. Retries
with the same request ID reuse the stored SHA even if the remote ref moves. Successors continue
using their checkpoint's verified `remote_sha`. With either flag off, refs pass through unchanged.
With the push gate enabled and the project's cached default branch empty, provisioning reads it
from GitHub before freezing the attempt's Git plan, for explicit SHAs as well as named refs; if
that read fails the attempt stays `creating` with evidence `git-hold:default_branch_unavailable`
and retries (see `push-gate.md`).
Existing task checkouts are not rewritten. The required checkout `branch` remains the feature
branch used for the writer claim and push target, independently of `ref`.

Public status is `queued`, `running`, `waiting`, `blocked`, `completed`, `failed` or
`cancelled`. Reasons distinguish awaiting child, approval, CI, publication, handoff and
reconciliation. A `running` task can also be blocked by the liveness sweep, with reason
`session_lost`, `stalled` or `runtime_limit` (see "Liveness bounds" below). Agent activity,
delivery, workspace health, attention and publication remain
separate observations. A provider report or finished turn cannot prove coding-task completion.
Verified merged publication is the later completion gate.

A project's [standing supervisor](project-supervisor.md) (`standing: true`) never completes: its
`completed` report puts it at rest as `waiting` / `idle`, a reason only a standing task takes, and
it is not cancelled, retried or reassigned.

**Liveness bounds.** Every `running` task is bounded, not just watched: a periodic liveness
sweep reads the kagent session behind the task's current (`active`) attempt, resolved fresh from
its binding's `kagent_session_id` on every look (never Mainloop's own session id, which kagent
does not know), and blocks the task, once, the first time one of three things is true. A
coordination attempt with no kagent session yet (before its brief is delivered) is not treated
as lost; only the runtime bound applies to it. `session_lost` means kagent reports no such session, or one whose runtime can
no longer run again (failed, or on the way out). `stalled` means the session has shown no
activity for `TASK_STALL_TIMEOUT` (default 45 minutes), where activity is a task waiting on the owner
(`input-required` or `auth-required`) in any native context the session has used — the agent is
not stalled while it waits for a reply — or else the later of the newest task status timestamp, the
delivery ledger's own record, and the last time the sweep saw kagent record something new for a
submitted or working task (a changed status, status time, newest history message, or its artifacts: a harness turn records its text and tool calls as artifact events, which add no history message, so a turn that is working changes the artifact count or last artifact id) — not kagent's
Session.updated_at, which only moves on a lifecycle operation (create, rename, delete),
never a turn. A working status alone is not activity: kagent keeps a turn working until it ends, and
a turn whose native process has wedged never ends, so a working turn that records nothing new for
the stall timeout is `stalled`. A session that ended its turn on `watch_checks` is waiting for CI,
not stalled: while it has a check watch still to settle or deliver (no later than 30 minutes past
the watch's deadline), quiet past the stall timeout does not block the task, and the watch's
message starts the next turn (see [CI checks](ci.md#watch_checks)). A supervisor with an armed
[loop](loops.md), or a loop firing to it still on its way, is waiting the same way. The sweep stores what it last saw on the attempt
(`progress_marker`, `progress_at`), so the clock survives restarts and the first look after a
restart or deploy starts a fresh window. `runtime_limit` is the last-resort safety net: the
attempt has run longer than `TASK_MAX_RUNTIME` (default 6 hours) regardless of activity, including
a task the agent is actively working or one waiting on the owner. It needs no read from kagent, so
a failed read does not skip it, and a read that keeps failing for the stall timeout is `stalled`
(counted in `task_attempts.liveness_failing_since`). None of these cancels the
native session; they only move the task to `blocked` with the matching reason, the same way a
`blocked` / `reconciliation` task does. That opens a Problems item (kind `problem`), not a Needs-you
decision: Mainloop is not yet asking the owner anything, since there is no automatic retry to have
failed first (see [inbox](inbox.md#reconciliation-and-merge-attention-a1)). Today the owner's only
lever is still to inspect the task and decide whether to let the agent keep working or cancel it
(`task_cancel`); that inspection starts from Problems, not Needs you. A progress report from the task's current attempt recovers `session_lost` and
`stalled` back to `running` — the sweep can be wrong, and a report is proof it was — but not
`runtime_limit`, which stays blocked until the owner acts, since it fires regardless of activity.
A project's standing supervisor is the exception: it is rolled over to a new attempt instead of being
blocked on the runtime bound (see [project supervisor](project-supervisor.md#rollover)).
A task already blocked, for this or any other reason, is left alone until the owner or a report
moves it.

Cancelling a task whose kagent session kagent has entirely forgotten (for instance across a
kagent restart with no persistence) still settles: the stop resolver's own liveness check treats a
session kagent has no record of, or that has settled terminal, as stopped at once, the same test
the liveness sweep uses, rather than retrying `ListTasks`/`FindTaskForMessage` against a session
that will never reappear. A runtime reported `DELETING` is not that confirmation: it is still on
its way out, not yet gone, so the resolver falls through to its own task listing instead of
treating the stop as settled.

A verified observation of the task's own linked PR projects both `pr_state: merged`
and `merge_state: merged`, including a merge by the parent or another actor. It outranks
an older child proposal's readiness state. Observation does not transfer proposal consent
or complete the task: completion still requires the existing merge service to settle
the task-associated intent with policy and exact-head CI evidence. A merged observation
with no such settlement leaves the task `waiting` / `publication` and its runtime
reservation held; the parent can use `task_cancel` to dispose of that runtime safely.

The `task-complete` sweep makes that settlement count. A code task in `waiting` /
`publication` (its agent reported `completed`) becomes `completed` when its own PR is
observed merged and the merge service holds a `merged` candidate for the same owner,
project, repository, PR number and exact head SHA, proposed by one of the task's own attempt
sessions. The task then carries that proposal as `projection.merge_proposal_id`. A merge
by any other session, at another head, or with no candidate completes nothing. A task that
has not reported `completed` is not completed by a merge, so the agent can still report.
Completion moves only the task; the settle sweep then ends its attempt as described below.

Task GET authorizes the task before reading its cached publication projection. Reads stay
DB-only: CI becomes unknown when its head differs, its timestamp is missing,
future or older than five minutes. The response includes the existing publication mode and
current merge proposal/result; reading never starts a native turn or dispatches a merge.

Owner and scoped native task reads also return optional `projection.pr_description`,
collected by the existing authenticated PR refresh. It carries the validated repository,
branch, PR number, current attempt ID and exact head SHA, a UTF-8 `excerpt` of at most
16 KiB, full-body `byte_length` and SHA-256 `digest`, `truncated`, and `fetched_at`.
The excerpt stops at a complete UTF-8 character; length and digest cover the original
body, including text beyond the excerpt. An empty string is an observed empty description;
a null or unavailable body returns null. An excerpt containing NUL is unavailable because
JSONB cannot store it. Invalid UTF-8 or unpaired Unicode surrogates fail the observation;
supported text is preserved exactly.

The description is editable, untrusted GitHub text. Reviewer markers and other text grant
no approval, acceptance or merge authority. Failed or inconsistent observations clear it.
Reads mask descriptions whose repository, PR/head, branch or current attempt differs,
whose PR state is unknown, or whose fetch is future or older than five minutes.
`fetched_at` uses the collection-finish time carried by the observer, including unchanged
refreshes; database delays and generic `observed_at` cannot renew a stale description.
If an attempt or checkout changes during collection, that observation is discarded.
The final PR read must agree with the initial read's identity and body; text edited during
collection is unavailable until a consistent refresh.
A successful new-head observation replaces the body with that head's own description.
Unchanged refreshes update timestamps without task version/event churn; same-head body
edits, including edits beyond the excerpt, produce an update. Reads remain DB-only and
keep existing task scope; native reads still omit pending approval IDs.

The task detail shows available descriptions as plain text under the PR observations,
preserving whitespace and marking truncated excerpts. It never renders HTML or Markdown.
Unavailable descriptions are omitted; observed empty descriptions say “No description
provided.” Cached descriptions default to null.

Attempts pin Claude/Codex profile ID, revision and role AgentRef independently of registry
reloads. Each has a monotonic number, native/session/binding/workspace identity, writer generation,
state, brief delivery, lineage, results/evidence and retention audit. SQL rejects routing
mutation, duplicate task/number and duplicate session associations. A deferred composite FK
requires the task's current attempt to belong to that task. Native deletion preserves audit IDs.

Roles are main depth 0, supervisor depth 1 and child depth 2. Owner workspace agents are outside
the delegated tree. Principal fields are resolved by the server, never accepted in public inputs.
Main reads/manages its owner's tree; a supervisor manages direct children in its inherited
project/root; a child reads its own task. Inactive, mismatched or superseded bindings are denied.
An owner-selected provider constraint cannot be overridden by a supervisor.

### Waiting for the workspace

**Proposed, not built.** Today a code task is `queued` / `provisioning_unavailable` from the
moment its attempt is recorded, so every normal create reads "workspace provisioning is not
available yet".

- While a code attempt's workspace is being created, including while Mainloop reconciles a
  `CreateSession` whose outcome is unknown (see
  [workspaces](workspaces.md#create-deadline-and-an-unknown-outcome)), the task is `queued` with
  no reason. The task page shows the create operation's step and the workspace's own `detail`.
- The task is `queued` / `provisioning_unavailable` only while the workspace create is retrying
  after a definite transient refusal: kagent unreachable, not ready (`FAILED_PRECONDITION` other
  than a deleted Session), or a credential still being cleaned up. It returns to no reason when the
  next look no longer fails that way.
- When the workspace's create ends `gave_up` or `rejected`, the attempt is aborted at once (the
  existing abort: the task fails and its create operation is `blocked` /
  `provisioning_unavailable`). `TASK_PROVISION_WINDOW_SECONDS` stays the outer bound.

## REST

Owner routes use the configured-owner dependency, ignoring caller identity headers. MCP never
uses the owner REST listener.

| Route                                         | Implemented result                                                                 |
| --------------------------------------------- | ---------------------------------------------------------------------------------- |
| `GET /tasks?project_id=&parent_task_id=`      | Array of task views within owner scope                                             |
| `GET /tasks/{id}`                             | Task, attempt history, projection, action eligibility                              |
| `POST /tasks`                                 | 202, idempotent provisioning operation; admission reserves task/attempt/capacity   |
| `POST /tasks/{id}/retry`                      | 202, handoff operation after authority/version check ([handoff](task-handoff.md))  |
| `POST /tasks/{id}/reassign`                   | Same, with explicit target profile                                                 |
| `POST /tasks/{id}/cancel`                     | 202, durable cancellation operation; capacity retained until confirmed termination |
| `POST /tasks/{id}/follow-up`                  | 202, a message to the task's own session; reopens a completed coordination task    |
| `PATCH /tasks/{id}`                           | Proposed: 200, the owner [renames](#rename) the task                               |
| `GET /task-operations/{id}`                   | Durable operation, including step and reason                                       |
| `GET /tasks/{id}/loops`                       | The task's [loops](loops.md) with their latest firings                             |
| `GET /main-thread/loops`                      | Main's [loops](loops.md), with or without a task, with their latest firings        |
| `POST /loops/{id}/pause`, `/resume`           | Pause or resume a loop ([loops](loops.md#the-owners-view-and-controls))            |
| `POST /loops/{id}/fire`, `DELETE /loops/{id}` | Fire a loop now (idempotent `request_id`), or stop it for good                     |
| `GET /projects/{id}/default-provider`         | Profile or null, preference version (initially 0)                                  |
| `PUT /projects/{id}/default-provider`         | Compare-and-swap preference; null removes selection                                |

The owner's `POST /tasks` with a `project_id` makes a child of the project's standing supervisor
([owner tasks](project-supervisor.md#owner-tasks)); without one it makes a root task.

Example create input:

```json
{
  "request_id": "create-1",
  "title": "Fix task list",
  "brief": "Implement the specified change",
  "mode": "code",
  "project_id": "project-1",
  "provider_profile_id": "codex",
  "checkout": { "branch": "feature/task-list", "ref": "main", "depth": 0 }
}
```

Disconnected-port action response (timestamps and digest shortened here for readability; S1 installs provisioning):

```json
{
  "id": "operation-1",
  "owner_id": "owner",
  "principal_key": "owner",
  "request_id": "create-1",
  "request_digest": "sha256-digest",
  "kind": "create",
  "task_id": null,
  "attempt_id": null,
  "state": "blocked",
  "last_confirmed_step": "requested",
  "reason": "provisioning_unavailable",
  "created_at": "2026-10-07T00:00:00Z",
  "updated_at": "2026-10-07T00:00:00Z"
}
```

Actions require `request_id`, `expected_version`, and `expected_attempt_id` (explicit null
when no attempt exists). Reassign also requires `target_profile_id`. Same owner/principal/request
and normalized payload return the same operation. Changed payload/kind/target returns 409;
stale version/attempt returns 409; out-of-scope reads return 404. Authority fields, unknown
fields and old delegation `kind`/session payload aliases are rejected with 422.

Example read state of a code task in an installation without a GitHub App (nothing can read its
branch head, so retry and reassign are unavailable):

```json
{
  "task": {
    "id": "task-1",
    "owner_id": "owner",
    "project_id": "project-1",
    "topic_id": null,
    "parent_task_id": null,
    "root_task_id": "task-1",
    "creator_binding_id": null,
    "title": "Fix task list",
    "brief": "Implement the specified change",
    "mode": "code",
    "assigned_profile_id": "codex",
    "selection_source": "explicit",
    "provider_constraint": "codex",
    "status": "queued",
    "reason": null,
    "current_attempt_id": null,
    "version": 1,
    "checkout": { "branch": "feature/task-list", "ref": "main", "depth": 0 },
    "created_at": "2026-10-07T00:00:00Z",
    "updated_at": "2026-10-07T00:00:00Z"
  },
  "attempts": [],
  "projection": {
    "agent_activity": null,
    "delivery_state": null,
    "workspace_health": null,
    "environment_version_id": null,
    "repository": null,
    "branch": null,
    "pr_url": null,
    "pr_number": null,
    "pr_head_sha": null,
    "pr_state": "unknown",
    "ci_state": "unknown",
    "ci_head_sha": null,
    "merge_state": null,
    "merge_proposal_id": null,
    "publication_state": null,
    "pending_approval_ids": [],
    "observed_at": null
  },
  "actions": {
    "retry": { "available": false, "reason": "handoff_unavailable" },
    "reassign": { "available": false, "reason": "handoff_unavailable" },
    "cancel": { "available": false, "reason": "cancel_unavailable" }
  }
}
```

The read shape is identical for each task status. Examples of status/reason pairs:

```json
[
  { "status": "queued", "reason": null },
  { "status": "running", "reason": null },
  { "status": "waiting", "reason": "approval" },
  { "status": "blocked", "reason": "reconciliation" },
  { "status": "completed", "reason": null },
  { "status": "failed", "reason": null },
  { "status": "cancelled", "reason": null }
]
```

Operation states. A handoff uses `requested`, `draining`, `source_fencing`, `target_creating`,
`target_ready` and `completed`, and a code task's also `checkpoint_required`
([task-handoff](task-handoff.md)); `checkpoint_verified` is reserved:

```json
[
  { "state": "requested" },
  { "state": "draining" },
  { "state": "checkpoint_required" },
  { "state": "checkpoint_verified" },
  { "state": "source_fencing" },
  { "state": "source_fenced" },
  { "state": "target_creating" },
  { "state": "target_ready" },
  { "state": "completed" },
  { "state": "blocked", "last_confirmed_step": "checkpoint_required", "reason": "handoff" },
  { "state": "uncertain", "last_confirmed_step": "source_fencing", "reason": "reconciliation" }
]
```

Attempt states are `creating`, `active`, `draining`, `fenced`, `superseded`, `failed`,
`cancelled`, `completed`. Allowed moves: `creating` to `active` or `draining`; `active` to
`draining`; `draining` to `fenced`; `fenced` to `superseded`, `failed`, `cancelled` or `completed`;
and `completed` back to `active`, only by a [follow-up](#follow-up) that reopens a completed
coordination task. Capacity remains held separately until confirmed fencing/termination;
reporting alone never releases it. Unknown creates/stops/publication retain their reservation.

**After a report.** A report never ends an attempt. An attempt is one native session's time on a
task; it ends when its task ends, or when a [retry or reassign](task-handoff.md) replaces it.
Each outcome moves the task, never the attempt:

| Outcome     | Task                                                                | Attempt, session, credential and capacity                                                                                                                |
| ----------- | ------------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `progress`  | unchanged (recovers `owner_decision`, `session_lost`, `stalled`)    | held                                                                                                                                                     |
| `blocked`   | `blocked` / `owner_decision` or `reconciliation`                    | held: the answer goes to this same session, which idles (kagent sleeps it)                                                                               |
| `failed`    | `blocked` / `reconciliation`                                        | held, as for `blocked`                                                                                                                                   |
| `completed` | `waiting` / `reconciliation` (coordination) or `publication` (code) | held until the task completes; then the attempt settles and releases them. A coordination task keeps its kagent Session; a merged code task's is deleted |

The outcomes differ only in whether resources stay held while the task waits. A
[follow-up](#follow-up) works the same way after any of them: to a waiting or blocked task it is
the session's next message, and to a completed coordination task it reopens the settled attempt
on its kept session.

A stop request closes the attempt's session to new messages, even if the session's activity
status is `completed`. Only a [follow-up](#follow-up) to a completed coordination task opens it
again, after the stop is confirmed and the attempt has settled. The retained attempt's `stop_state` is the send fence: it changes
from `none` to `requested` with the move to `draining`, and stays non-`none` through unresolved
stops, confirmation and settlement. Recording a message checks it in the recording transaction;
dispatching an already-recorded message checks it before native preparation. The admission
transaction serializes with stop: a committed decision before stop permits the native send, and
a stop committed first refuses admission. Cancellation retains task-owned `sending` and
`uncertain` deliveries and their claims until reconciliation resolves them, without replay.
Stop confirmation requires no unresolved admitted delivery and a native observation showing all
tasks final, with no delivery outcome change since that observation began. A `delivered` message
has been accepted by a native task that may still be working, so a late delivery or recovery
requires another observation before releasing the branch writer claim and capacity. This does
not change ordinary standalone or adopted scheduled sessions.

Verified merged coding tasks enter automatic runtime cleanup through the existing task
reconciler. It waits for all outstanding native deliveries and held child attempts, drains and
revokes MCP/push authority, confirms deletion of the exact persisted kagent Session, then fences
and releases the writer generation and capacity. Unknown, mismatched or unsettled deletion
keeps capacity held and is retried. Confirmed deletion is reusable after a restart; missing
runtime identity is insufficient. Pending cancellation/handoff and unresolved PR, merge or Git
publication hold release. Older completed rows with held attempts recover on reconciliation
without manual SQL. Failed/cancelled held coding attempts follow the same recovery path.
Cleanup preserves stored product outcome and publication projection for owner reads and ends
the completed binding's agent status access when authority is revoked during draining.

A confirmed kagent `TASK_STATE_FAILED` for the current active attempt's first brief moves the
task to `blocked` / `reconciliation` and the attempt to `draining` on the existing dispatcher's
next pass, only when that brief remains the session's sole delivery. The native ledger records
the accepted A2A task receipt with a `#failed` evidence fragment only for the observed FAILED
outcome; delivery state `failed` or a task receipt alone is insufficient. The scan and locked
mutation both revalidate this qualification, even after create completion or dispatcher restart.
Submission admission takes the same task-tree authority lock before its row/delivery locks,
so a concurrent submission either commits first and disqualifies the failure or waits and is
denied after the drain. No timestamp comparison is used to infer which turn governs a task.

This rule deliberately covers only first-brief bootstrap failure. Any additional delivery,
including queued, recorded, uncertain or failed recovery work, prevents automatic draining.
Later-turn native failures, historical failures lacking the confirmed FAILED evidence marker,
gateway outages, exhausted not-accepted retries, preparation exceptions and control/configuration
refusals remain delivery diagnostics and leave the attempt active. Uncertain messages are never
replayed by this projection. Late failure evidence cannot revoke newer accepted/completed work,
reopen a terminal task or mutate a noncurrent attempt.

For a qualifying failure, the attempt's owner-readable `evidence_refs` retain the message ID
and sanitized diagnostic. The task page shows the existing reconciliation reason; diagnostic
detail is available through the linked native session or owner REST attempt history. Revocation,
attempt/task state and the `task:updated` event commit together, and repeat passes are idempotent.

Turn failure does not prove runtime termination or a clean no-start. The writer claim and
capacity stay held until the reconciler confirms native deletion and settles the failed attempt;
the task retains its blocked/reconciliation diagnostic. Unknown deletion retries with capacity
held, and no prompt is replayed or replacement writer started. Owner cancellation uses the
existing API/MCP drain/fence/settlement path and takes precedence while disposal is pending;
the task page's existing cancel eligibility remains unavailable.

## Admission and integration ports

All persistence mutations run inside one transaction. Lock
order is global admission key, request key, parent task, branch claim. Trusted cap settings
(default 3 per parent, 6 globally) count held reservations including uncertain creates/drains.
Idempotency is checked before reservation, and transaction rollback removes all admission rows.

Capacity counts reservations rather than task status. Blocked, waiting and completed tasks
still count while their attempts hold capacity; their runtimes may remain writable or have
an uncertain stop. Confirmed fencing releases the slot regardless of the task's diagnostic
status. There is no age-based expiry of abandoned blocked tasks. The parent can cancel its
managed tasks through the existing `task_cancel` tool; `task_get` supplies the current
version and attempt for that request. A `409 parent_capacity` includes `limit`, `held_tasks`
(task ID, title, status/reason, version, current attempt, held attempt and attempt state),
and guidance to cancel abandoned work. The list covers only the caller's admission bucket,
including root tasks in the owner's main bucket. MCP returns these details in the error
text and owner REST returns them alongside `detail.reason`. Cancellation does not free a
slot until runtime termination is confirmed; uncertain disposal remains visible in the list.

### Capacity

<a id="project-worker-limit"></a>
**Project worker limit.** A project also limits its own worker tasks: every child task in it,
counted as above (a held slot, or no attempt yet). That includes a standing supervisor's workers
and those of any other supervisor in the project; the standing supervisor itself is a root task
and does not count. The limit is the project's own `projects.max_workers` (1 to 100), or
`TASK_MAX_WORKERS_PER_PROJECT` (6) when it sets none. A child that would go past it is refused
`409 project_capacity` and counted in `mainloop_task_capacity_refusals_total{reason="project_capacity"}`.
The project limit and the global limit both apply, so the effective limit is the smaller of the
two. A **standing supervisor's** children are not under the per-parent limit: it delegates all of
its project's work, so the project limit is its bound. Every other parent still has the per-parent
limit as well. The check runs under the same owner-wide lock as the others, in this order:
per-parent, project, global.

The owner reads and changes it with `GET`/`PUT /projects/{id}/worker-limit` (`max_workers`, or
`null` to return to the default). The answer gives the project's own value, the default, the
effective limit (the smaller of the project's limit and the global one; other projects' workers
count against the global one too), the global limit and `workers_running`, the project's workers
holding a slot now. The `PUT` answers the same view after the change.
`Project.max_workers` carries the project's own value. Main changes it for the owner with the MCP
tool `project_settings(project_id, max_workers | reset_max_workers)`, which with neither only
reads; no supervisor or worker has the tool. A lower limit stops nothing that runs: it only
refuses new workers until enough end. Setting the value it already has records nothing. Every
change is a row in `project_worker_limit_audit` (who: `owner` or `main` with its session id, the
old and new value), which is never rewritten.

The global limit has two tiers. `TASK_MAX_CHILDREN_GLOBAL` (6) is the base tier.
`TASK_MAX_CHILDREN_OVERFLOW` (0) is an overflow tier above it, for slots the cluster may not have
room for yet (a spare worker that wakes on demand). Admission counts held slots as above. Below the
base limit a child gets a base slot. From the base limit up to base + overflow it gets an overflow
slot. At base + overflow it is refused `409 global_capacity`. The per-parent limit
(`TASK_MAX_CHILDREN_PER_PARENT`, 3) is unchanged and checked first, then the project limit. With the overflow tier at 0,
the default, admission is exactly the single global limit. The tier of a task's last admission is
`capacity_tier` on the task (`base` or `overflow`). Root tasks and every task admitted while the
overflow tier is 0 are `base`. Every admission records it: create, retry, reassign, the handoff
successor and a follow-up reopen. A task keeps its tier while it holds the slot; it does not move to
base when a base slot frees.

An overflow slot can also choose where the task runs. Substrate places an actor on any worker whose
labels match its Agent's pool, preferring the less loaded of two, so a spare worker that shared the
base pool's labels would take ordinary sessions and never sleep. The overflow pool therefore has its
own labels and its own kagent Agent, and a profile names it as its `agent-overflow` Agent: for the
built-in profiles `KAGENT_WORKSPACE_CLAUDE_OVERFLOW_AGENT` and `KAGENT_WORKSPACE_CODEX_OVERFLOW_AGENT`
(empty by default; an operator profile sets `agents.agent-overflow`). A code child given an overflow
slot records that Agent on its new attempt, and its workspace is made on it, so the session lives on
the overflow pool for the attempt's life; a follow-up reopen keeps the attempt and its Agent. A
successor attempt takes the Agent of the tier its own admission gives. Without an `agent-overflow`
Agent, an overflow task runs on the workspace Agent, and the overflow tier only lets admission take
more children than base. Coordination children and supervisors always run on their role's Agent.

An overflow task waits for runtime capacity. `runtime_wait_since` is set when it is given its slot,
and set again when a successor attempt replaces its attempt (the new attempt needs a runtime of its
own). It is cleared when kagent first accepts a message for the current attempt (a delivery of the
attempt's session that has a kagent task id and was recorded after the wait began), and when the
task ends.

"No room" looks like this from Mainloop. kagent creates the session's Substrate actor suspended,
with no placement, so session creation succeeds whether or not a worker is free. Placement happens
when the first message wakes the actor. Substrate (v1.0.1) then answers `ResourceExhausted` ("no
worker has room for the actor"; its scheduler records the outcome `no_capacity`), the atenet router turns that into HTTP 503 for kagent's A2A gateway, and kagent revokes
the dispatch and answers the send "not accepted" (`KAGENT_SEND_NOT_ACCEPTED`). Mainloop's kagent
client retries a not-accepted send for `KAGENT_SEND_RETRY_BUDGET_SECONDS` (30), then reports it as
not sent. The "no worker has room" text does not reach Mainloop, so the wait keys on what does: a send
kagent did not accept, for the current active attempt of a task that is waiting. Such a delivery is
put back to `recorded` (detail `waiting for runtime capacity: ...`) and claimed again 15 s later,
instead of failing; nothing was sent, so sending it again is safe. Every session also waits so
for its first runtime, and any send kagent says found no room waits too (see
[sessions](sessions.md#runtime-capacity)); other not-accepted sends still fail as before.

The `task-runtime-wait` sweep (every `TASK_RECONCILE_SECONDS`) reads only the database. It clears
the wait of a task kagent has accepted a message for. It fails a task still waiting after
`TASK_OVERFLOW_WAIT_SECONDS` (900): under the task lock it moves the current attempt to `draining`
with evidence `provision-aborted: no runtime capacity within 15m0s` and the task to `failed`
(reason empty, as for a failed provision), then settles the attempt. The slot is released when the
stop is confirmed, as for any other attempt. No lock or transaction is held across a kagent call:
the delivery reconciler does the I/O and the sweep only reads the ledger. A wait the sweep read is
acted on only if it is still the same wait (same `runtime_wait_since`) and the task is still open.

### Metrics

`serve-api` serves Prometheus metrics at `GET /metrics` on `MAINLOOP_METRICS_ADDR` (`:9100`; `off`
turns the listener off), apart from the API and unauthenticated. The chart exposes it as container
port `metrics` and Service `mainloop-metrics`; `networkPolicy.metricsIngress` lists the peers
allowed in (none by default). Labels carry no task, owner or other personal data. Every value is
read from the database at scrape time, so it covers every process that admits tasks.

| Metric                                          | Type    | Meaning                                                                                                                              |
| ----------------------------------------------- | ------- | ------------------------------------------------------------------------------------------------------------------------------------ |
| `mainloop_task_slots_held`                      | gauge   | Child tasks holding a global slot, counted as admission counts them, summed over owners                                              |
| `mainloop_task_slots_limit{tier="base"}`        | gauge   | `TASK_MAX_CHILDREN_GLOBAL`                                                                                                           |
| `mainloop_task_slots_limit{tier="overflow"}`    | gauge   | `TASK_MAX_CHILDREN_OVERFLOW`                                                                                                         |
| `mainloop_task_slots_waiting`                   | gauge   | Open tasks with `runtime_wait_since` set: given an overflow slot and not yet accepted by kagent                                      |
| `mainloop_task_capacity_refusals_total{reason}` | counter | Admissions refused to a caller, `reason` `global_capacity` or `child_capacity`; kept in `task_capacity_refusals`, so it never resets |

A refusal is counted for create, retry, reassign and follow-up. It is counted after the refused
transaction rolls back, in a statement of its own. The handoff successor's refusal is not counted:
it is not answered to anyone, and the operation waits for a slot and tries again.

Writer claims key owner/canonical repository/exact branch, covering project URL/name aliases.
Generations increase when a released claim is reused. Compare-and-swap release checks generation
and durable fenced state for delegated attempts. Coordination has no claim. S1 connects ordinary owner workspace creation to this helper, requires confirmed fence evidence
for owner release, and installs lifecycle guards. This is an offline-qualified implementation,
not live runtime fencing proof.
No retained sessions, topics or claims are backfilled.

Provisioning exposes `create`, `cancel`, `reconcile`; handoff exposes `start`, `reconcile`;
projection exposes `refresh`. Disconnected mutations return stable reasons and cannot dispatch.
Startup installs the existing publication projection port alongside provisioning at the same
installation seam. The existing task reconciler observes at most ten current active coding
tasks in a two-second share per pass, rotating by task ID with a process-local cursor. It
advances before each refresh and isolates revoked, terminal or failing sources so later tasks
can progress. A restart begins a new scan. The port revalidates source authority and only
records observations; qualification/activation gates and unavailable action flags are unchanged.
Later ports must persist intent in the caller transaction before external operations, use the
operation ID for reconciliation, consume the pinned attempt routing, and qualify readiness before
releasing a brief. They must not issue native calls while holding the admission transaction.
`update_projection` atomically updates observations/version and reserves an outbox event; it
cannot complete a task or grant consent. S4 owns trusted publication completion.

The managed MCP listener installs the same provisioning and projection ports after connecting
to PostgreSQL. It accepts transactional task intent and serves stored task reads alongside the
API process; only the API starts the task dispatcher and native reconciliation loop. Installing
ports does not create a runtime, send a turn or refresh a projection.

Creates already recorded as `blocked` / `provisioning_unavailable` remain terminal after ports
become available. The reconciler skips them, and an identical `delegate` or `POST /tasks` with
the same principal and `request_id` returns the original blocked operation. Changing that
request's payload still returns 409. Main or the owner must submit a new `request_id` to make a
fresh attempt. The blocked operation holds no task, attempt, capacity slot or branch claim.

## Follow-up

**Implemented (server, MCP, web).** A follow-up is a message to a task's own native session, so
the agent keeps its context: the herdr way of prompting the same worker again. The owner sends it
with `POST /tasks/{id}/follow-up` (`{request_id, text}`, text 1 to 8000 characters) or the
"Follow up" box on the task page; main (any task of its owner) and a supervisor (its direct
children) send it with the MCP tool `follow_up(task_id, request_id, text)`. Main's message reads
`[message from main]` and a supervisor's `[message from supervisor task <id>]`; the owner's is
their own words. The message id derives from the caller and `request_id`, so a retry returns the
first send and never sends twice. The result (`202`) names the attempt, session and message, says
`delivery: sent` (the session's next turn) or `queued` (behind the turn that is open), whether the
task `reopened`, and the task's version after it. `view.actions.follow_up` says whether a task
takes one: not before it has an attempt, and not when it is cancelled, failed, or a completed code
task (`follow_up_unavailable`).

- **An open task with an active attempt** (`running`, `waiting/*`, `blocked/*`) gets the message
  as an ordinary send on its session and moves back to `running`: someone answered, and a task that
  waited on its completion now waits for the agent's next report instead. `blocked` /
  `runtime_limit` is lifted only by the owner, whose follow-up also starts the runtime bound again
  (main and supervisors get 409 `runtime_limit_needs_owner`, except for a project's standing
  supervisor, which anyone's follow-up lifts: it is never left blocked on the bound). `blocked` / `owner_decision` is the
  owner's question: the owner's follow-up answers it (the task runs, the decision is cleared),
  while main's or a supervisor's message reaches the agent and leaves the task blocked on the owner
  until the owner answers or the agent reports again.
- **A completed coordination task** reopens on the **same attempt and native session**, in one
  transaction with the message: task `completed` to `running` (version + 1), attempt `completed`
  to `active` with `stop_state` back to `none`, `capacity_held` again (a child's parent must still
  be open and under its limit), `reopened_at` set (the runtime bound counts from it), and the
  session back to `active`. Before it sends, the delivery loop publishes the binding's MCP
  credential again under the same Secret name the kagent Session already references, so the
  reopened agent can call `report` and the other task tools. When the task completes again it
  settles as before.
- **Refused:** a cancelled or failed task (409 `task_terminal`; a failure is retried), a completed
  code task (409 `follow_up_code_task_completed`: its branch merged, more work is a new task), a
  completed task whose attempt is still settling (409 `task_settling`, try again), an archived
  session (409 `session_archived`), a task with a cancel, retry or reassign in progress (409
  `operation_pending`), and a queued task (409 `task_not_running`).
- **The native session is checked first.** A kagent Session that no longer exists (deleted, or
  terminal) is refused with 409 `session_gone`, not replaced by a new, empty one, since the
  agent's context is what a follow-up is for. An asleep Session is fine: the send wakes it. If the
  Session goes between the check and the send, the delivery fails with "the task's kagent session no
  longer exists, so its context is lost; retry the task" (see [sessions](sessions.md)).
- **One writer.** The follow-up takes the session's send lock, then the task and attempt locks, in
  the order every send and stop uses. Two follow-ups at once reopen the task once; the other's
  message is queued behind the first, or refused `operation_pending` with nothing written when it
  lost the race for the open turn (a retry with its request id sends it). A follow-up racing a
  cancel either lands first (the cancel then sees a new version, and the owner cancels the task as
  it is now, which stops the follow-up's turn) or is refused once the cancel's operation exists.
- **Completion waits for the session.** A coordination task, and a merged code task, completes only
  when its task session has no queued or open message, so a follow-up that arrives while the agent
  reports is never cancelled by the stop that follows completion.

Not built: a follow-up to a completed code task (it needs a new branch and publication), and
carrying context into a new Session when kagent lost the old one; both are later slices. A
[retry](task-handoff.md) starts a new session with a continuation note instead.

## Holds

**Implemented (server):** the main thread can set a task aside until a time with the MCP tool
`task_hold` (`task_id`, and one of `minutes` (1 to 10080), `until` (RFC 3339, within seven days)
or `clear: true`; an optional `reason` of up to 500 characters). Only the main thread has the
tool; a supervisor or child cannot hold its own work or a child's. The task records
`held_until` and `held_reason`, which every task view shows.

A hold is not a status. The task's lifecycle goes on: it keeps running, reports, and the liveness
and runtime bounds still apply. What it changes is the owner's view: until `held_until` the task
stays out of **Working**, out of **Ready for review** and **Landing**, and out of the Needs you rows
the explorer derives from task state. It waits in a **Snoozed** group instead, folded by default
and left out when empty, where its row reads `<project> · until 15:40 · <reason>` (with the weekday,
as in `until Sat 09:00`, when the hold ends on another day) with the at-rest icon. The explorer reads `held_until` against the
browser's clock, so the row returns to its usual group when the time passes, without waiting for
the sweep. An owner action that `/attention` lists for the task still shows under Needs you, and a
problem under Problems; the server clears the hold in both cases anyway (below).
**Implemented in the web app, checked against fixtures, not a live backend.**

A hold never hides a failure. It is cleared at once, by triggers in the database, when:

- the task stops being live: any move to `failed`, `blocked`, `completed` or `cancelled`
  (liveness's `stalled`, `session_lost` and `runtime_limit` are `blocked`, so they clear it too);
- anything needs the owner about it: an attention item opens (or reopens) naming the task, or the
  session of one of its attempts.

For the same reason a task that is not `queued`, `running` or `waiting`, or that has an open
attention item, cannot be held (`409` `hold_task_not_live` / `hold_task_needs_owner`). A hold and
a concurrent attention item serialize on one advisory lock per task, so one never slips past the
other. A hold cleared early sends nothing of its own: the failure or the attention item is
already the news.

When a hold runs out, the `task-holds` sweep (every minute) sends the main thread one message
naming the task, its status and the reason it was held, then clears the hold, so the task is
back in the owner's views. The message id is derived from the task and its `held_until`, so a
sweep that sent it but failed to clear the hold finds the message instead of sending another;
the clear applies only while the hold is unchanged, so a hold main moved meanwhile waits for its
new time.

## Rename

Status: **accepted, not implemented**. This is the contract the rename pull requests build to.

A task's title is set when it is created, by whoever created it, and an agent's title is often an
internal label ("Work items, slice 1") rather than what the task is for. The owner can rename any
of their tasks. The title is a label for people: renaming changes nothing about the task's status,
attempts, session, branch or pull request, and the running agent is not told.

### Rename route

`PATCH /tasks/{task_id}` with `TaskUpdate` → `200 TaskView`.

```json
{
  "title": "Track James's asks as work items on the Board",
  "expected_title": "Work items, slice 1"
}
```

- **`title`** (required): the new title. The server trims leading and trailing white space; what
  is left must be 1 to 200 characters with no control characters (no newline or tab: a title is
  one line). The schema caps the raw string at 200 characters.
- **`expected_title`** (optional): the title the owner saw when they started editing. If the
  stored title is different, the rename is refused `409` with reason `title_conflict` and the
  current title in the error's `title` field, so the client can show it and let the owner save
  again on purpose. Without it, the last writer wins.
- The body has no other fields (`additionalProperties: false`). Today only the title can change;
  the operation is named `updateTask` so that a later field does not need a new route.

Optimistic concurrency is on the title, not on `expected_version`. A task's version moves on
every status change and every pull-request or CI observation, so a version check would refuse
most renames of a running task for changes that have nothing to do with its title. The only
writers of a title are the owner's own clients, and `expected_title` catches the one real race:
two of them editing at once.

Outcomes:

| Case                                                            | Result                                                                |
| --------------------------------------------------------------- | --------------------------------------------------------------------- |
| New title, `expected_title` absent or equal to the stored title | `200` with the task view; the version goes up by one                  |
| Trimmed title equal to the stored title (any `expected_title`)  | `200`, nothing changes: no new version, no event. A retry is safe     |
| Empty after trimming, or holds a control character              | `422` `TaskError` reason `title_invalid`                              |
| Over 200 characters, missing `title`, unknown field             | `422` `HTTPValidationError` (schema)                                  |
| `expected_title` differs from the stored title                  | `409` `TaskError` reason `title_conflict`, `title` = the stored title |
| Unknown task, or another owner's                                | `404`                                                                 |

Any status may be renamed, including `completed`, `cancelled` and `failed` tasks and a standing
supervisor, so the owner can tidy finished work too. A rename does not take the task's request
key and records no task operation: it is not lifecycle, and the title compare makes a replay
harmless.

**Who may rename: the owner only.** The route is an owner route like the rest of `/tasks`
(scope `owner`; the `read` and `canary` scopes cannot call it, and an unsafe method needs
`X-Mainloop-Client` as every owner write does, see [authentication](authentication.md)). No MCP
tool renames a task: main, supervisors and workers cannot. The fix for a poor agent title is the
title rule in the [shared guidance](delegation.md#shared-agent-guidance), not an agent that
renames tasks after the fact.

### Rename event

The rename runs in one transaction: it locks the task row, checks `expected_title`, writes
`title`, bumps `version` and `updated_at`, and publishes `task:updated` (`task_id`, the new
`version`, the attempt, parent and root ids, as every task change does) in the same transaction.
The event's shape does not change. The web app already refetches the task, the task lists and
attention on `task:updated` ([events](events.md)), so every open view shows the new title:
the task page, the Board and the sidebar's task tree. Task links already written in chat keep the text they were written with.

Side effects of the version bump, both as for any other task change:

- an action sent with the old `expected_version` (cancel, retry, reassign) is refused
  `409 stale_task_version`, and the client reads the task again;
- the Board card's age ("from its last change") restarts.

Messages Mainloop writes about the task afterwards (loop firings, hold expiry, the standing
supervisor's child list, the closed-pull-request note) read the current title and so use the new
one. Already-delivered messages and stored briefs keep the old one.

Not changed: the Mainloop session rows of the task's attempts keep the title they were created
with (there is no session rename), and the native session is untouched. A later attempt (retry,
reassign) is created with the current title.

### Rename in the app

The task page and the Board's task cards share one rename control.

- **Task page.** A **Rename** button (pencil icon, `type="button"`, accessible name
  "Rename task") sits after the title. It turns the heading into a one-line text field holding the
  current title, all of it selected, with **Save** and **Cancel**.
- **Board card.** A task card has the same button (accessible name "Rename <title>") in its top
  row, after the age. It sits above the stretched title link (`relative z-10`, as the pull-request
  link does), so clicking it does not open the task. It shows on hover and when the card holds
  focus, and always on a touch screen. While the field is open the title is not a link.
- **Editing.** Enter or **Save** saves; Escape or **Cancel** closes the field with no request.
  **Save** is disabled while the trimmed text is empty or the request is in flight. Unchanged
  text closes the field without a request. The client sends `expected_title`, the title shown when
  the field opened.
- **After saving.** The field closes, the new title shows at once from the returned task view, and
  focus goes back to the **Rename** button.
- **Errors**, shown under the field, which stays open with the owner's text:
  `title_conflict`: "Renamed elsewhere to “<title>”. Save again to replace it." (the next save
  sends that title as `expected_title`); `title_invalid` or a schema `422`: "A title is one line of
  1 to 200 characters."; anything else: the usual request-failure line.
- Owner-action cards (Inbox rows that name no task) have no rename. With
  [work items](work-items.md#board-in-slice-1), a task that serves an item is nested in the item's
  card, and the nested row has no rename (its task page does); the item card's own rename edits the
  item, through `PATCH /work-items/{id}`, not the task.

The iOS app is not part of this contract; it picks up `updateTask` in its generated client and can
add the control later.

### Rename proof

Server tests against scratch PostgreSQL cover each row of the outcome table, that a rename bumps
the version and publishes exactly one `task:updated` in its transaction, that a no-op publishes
none, and that the `read` scope is refused. Web tests cover the control on the task page and on a
Board card: open, Enter and Escape, the disabled Save, the conflict and validation messages, and
that clicking Rename on a card does not navigate. These are fixture and fake-backed; renaming a
task on a deployed instance is the live check.

## Notifications and recovery

```json
{
  "type": "task:updated",
  "event_id": "event-1",
  "task_id": "task-1",
  "version": 2,
  "attempt_id": "attempt-1",
  "root_task_id": "task-1",
  "parent_task_id": null,
  "occurred_at": "2026-10-07T00:00:00Z"
}
```

Task events are reserved in the mutation transaction. A separate connection publishes only
committed rows to the existing owner SSE bus, with SSE event name `task:updated` and the same
stable event ID. Delivery is at least once: duplicates and missed/disconnected events reconcile
through GET, never replay agent prompts. The dispatcher also routes persisted pending operations
to installed ports; blocked/unavailable operations never dispatch.

Retention settings reserve archive at 21 days and delete after two calendar months from
supersession. Validation conservatively requires archive no later than 28 days times the deletion
month count, guaranteeing order for any calendar. Destructive cleanup and holds are S3 behavior,
not implemented by S0. No transcript conversion, snapshot import or automatic fallback exists.

Task detail also includes `operations`, `artifacts` and `reports` arrays (empty before their
producer slices connect). Artifacts include operation ID, kind, SHA-256 and canonical JSON
payload. `unverified_provider_summary` remains a labelled claim; immutable manifests/checkpoints
are capped at 32 KiB and summaries at 8 KiB. Task operation records retain the validated
`request_payload` for durable recovery. Reports never imply completion or release capacity.
Report and recipient delivery tables provide stable request/event keys for S2 outbox routing.
Writer release requires a server-supplied `fence_evidence_ref` as well as generation/identity CAS;
S1 verifies that evidence, including ordinary owner workspace fencing, before calling it.

Action eligibility may express an available action without a blocker:

```json
{ "available": true, "reason": null }
```

An unavailable action must carry a typed reason; omitting it or passing null is invalid:

```json
{ "available": false, "reason": "handoff_unavailable" }
```

For cancel/retry/reassign, mutation locks are acquired in global admission, request key,
target task order. The target is authorized before any operation FK is inserted; missing or
foreign-owner targets return the same scoped 404 `task_not_found`. An identical authorized
request returns its existing operation before checking task version, preserving lost-response
replay after a version change. A changed payload still returns 409.

## A pull request closed without merging

A code task waits on publication until its own pull request is merged, so one whose pull request
reads `closed` can never complete by itself. The owner is not the first to decide it: agents often
close a pull request because they replaced it. The task-completion sweep decides each closed pull
request once, keyed by task and pull request number (`task_pr_closures`, state `supervisor`, `owner`
or `superseded`), and a sweep that runs again changes nothing:

1. **Replaced: the task completes.** The task completes, linked to the replacement, when the closed
   pull request's own body says it was superseded (`superseded by #10`, `replaced by #10`,
   `in favour of <pull request link>`, in the same repository), or when another task in the same
   task tree has a newer, open or merged pull request in the same repository whose body refers to
   the closed one (`Supersedes #3`). The link is a completed report on the task's attempt, written
   by Mainloop and saying so, with the replacement's number and URL; it reaches the task's parent
   like any report. The bodies are the agents' own, untrusted text: they decide only that the task
   needs no decision, and a body that merely names the closed pull request in passing counts. The
   closing comment on GitHub is not read by the server; the supervisor sees it (below). Not proven
   against a live repository.
2. **Otherwise the task's supervisor decides.** A task with a parent that has not ended gets a notice
   in its parent's session, sent with the parent's children's reports (batched with them, never
   steered into a running turn, and not repeated): the child, the closed pull request, what it can do
   (`task_cancel` it, follow up for a new pull request, or report `blocked` with an `owner_action`),
   and that the owner is asked only if it escalates. The closure is recorded as `supervisor` and
   nothing reaches the owner. A supervisor that escalates does so as any supervisor does: a `blocked`
   report with an `owner_action`, which opens an ordinary owner decision on the supervisor's task. It
   states what happened and what it recommends, such as `PR #3 was closed. I suggest: cancel, since
it was replaced by #10.` A supervisor that does nothing leaves the task waiting, as before; its
   own loops can watch it.
3. **Otherwise the owner decides.** A task with no parent, a parent that has ended, or whose notice
   the parent could not take (its delivery was cancelled) becomes `owner`, and the attention sweep
   opens the item ([inbox](inbox.md)), with the plain ask `Pull request #12 was closed without
merging. Cancel the task, or ask its agent to open a new pull request.`

A task sent on to a new pull request is a new closure when that one closes. A replacement that shows
up after the supervisor was told still completes the task. The task page says which of the three
applies ([React status](#react-status-f6)); a task whose supervisor ended after the page read it
shows the supervisor wording until its next read.

## Operator smoke observations

`GET /projects/{project_id}/smoke-observations?branch={branch}` is an owner-only,
read-only ledger snapshot. Missing and foreign projects return 404 before any
ledger reads. It does not sync native sessions, dispatch work, reconcile state,
or expose grants, credentials, messages or raw session data.

The response contains:

- `parent_capacity` and `capacity_holders`: configured owner-main admission limit
  and owner root task IDs whose attempts still hold capacity, across projects.
- `global_capacity_available`: a boolean only (held slots below base + overflow); other owners'
  identities are hidden.
- `deliveries_busy`: true when the owner's project or main session has any
  recorded, sending, delivered, queued or uncertain delivery. Uncertain delivery
  is a hold until separately reconciled; this route does not change owner rules.
- `deliveries`: at most 100 objects with `message_id` and `state`, ordered by ID.
  `deliveries_truncated` indicates omitted rows. Busy remains true if truncated.
- `pushes`: at most 100 objects with `request_id`, `state` and `branch`, for the
  exact supplied branch and owner/project, ordered by newest update then ID.
  `pushes_truncated` indicates omitted rows. Without a branch this list is empty.
- `push_confirmed`: an independent existence check for a confirmed publication
  on that branch; omitted detail rows cannot hide confirmed evidence.

Detail reads fetch at most 101 rows to detect truncation. This snapshot confers
no execution authority; task admission and publication policy remain authoritative.

## React status (F6)

Labels: **implemented** means built in `web/` and covered by component tests against MSW. Nothing here is live-proven.

- **Implemented:** the task page at `/tasks/$id` leads with what the owner needs to know and do. In order: the status (a plain word, no brackets) and title; one muted line with the reason, the provider and attempt, and the model and effort when set; the parent link; the brief in small quiet type, cut to two lines with **Show the whole brief** when it is long; any pending owner approval, which links to its row in the answer view (`/inbox?item=<request id>`); for a task that waits on publication, where its pull request stands and what moves the task on (below); the actions; the follow-up box; the task's **Loops** when it has any ([loops](loops.md#the-owners-view-and-controls)); then the facts and history. A section is drawn only when it has something to say: **Workspace** lists only the repository, branch and environment the server reported (**Session** alone when there is only a session, and nothing when there is neither); **Pull request** appears only when the task has a repository or branch to publish from or a reported publication fact, says **No pull request yet.** before one exists (**No pull request.** once the task has finished without one), and otherwise shows PR and CI (and Merge once reported); **In progress**, **Attempts**, **Reports** and **Child tasks** appear only when there is an operation, attempt, report or child. A report that names [preview screenshots](workspaces.md#preview-screenshots) shows them below its summary, each read once from `GET /tasks/{task_id}/screenshots/{screenshot_id}` and captioned with its viewport, port and path. Nothing reads "Not reported" or "Unknown" for a thing the task does not have. A provider summary is labelled as unverified.
- **Implemented:** a task with an open `owner_decision` (`Task.owner_decision` non-null) shows the decision's `action` text under a **Needs you** label with the red status edge, directly above the actions; the facts and history sit behind a collapsed **Task details** disclosure. A task with no open decision shows them uncollapsed.
- **Implemented:** a code task whose agent reported `completed` waits on publication, and completes only when its own pull request is merged by a merge its own session proposed. "Awaiting publication" alone does not say that, so the page says where the pull request stands, above the actions, in the states where nothing more happens by itself. Pull request open, CI passed, no merge proposed: under **Needs you**, `PR #12 is open and CI passed. Nothing merges it on its own.`, then the two ways on (ask the task's agent in a follow-up to merge it, or cancel the task), and a link to the pull request. Merged: the task completes within a minute if its own agent merged it, and otherwise cannot, so cancel it. Closed without merging: nothing can merge it, so the task would wait for ever. It is decided first ([below](#a-pull-request-closed-without-merging)): a task whose pull request was replaced completes by itself, and one with a supervisor above it is the supervisor's to decide, so the page says `PR #12 was closed without merging, so this task cannot finish on its own. Its supervisor was asked to decide, and will raise it with you if it needs you.` and offers the same cancel and follow-up. A task nobody above it can decide is under **Needs you** (the server opens an attention item for it, so it is counted, listed in the Inbox and pushed once; see [inbox](inbox.md)), with `PR #12 was closed without merging, so this task cannot finish on its own. Cancel the task, or ask its agent in a follow-up to open a new pull request.` No pull request linked: it will keep waiting; ask the agent for a pull request or cancel. A pull request merged by something other than the task's own session is the same dead end but cannot be told from a merge about to complete the task, so it is not raised. These two are under **Waiting on its pull request**, not Needs you. While CI is running or has failed, or a merge is under way, the page adds nothing.
- **Implemented:** owner actions are Retry, Reassign and Cancel task, in one row with the actions that move the task on first. Retry is the primary button when the server offers it on a task that has stopped (`blocked` or `failed`); on a task that is running, or waiting on CI or its pull request, it is offered as an outline button, since a new attempt is not the next step there. A task that waits on the owner (an open decision, or `blocked` or `failed`) also offers **I fixed it, retry** (when the server's Retry is not available) and **Answer in chat**, which open the main chat with a message about the task in the composer, not sent (`About task <title> (<short id>): I fixed it. Retry this task.`, or the same start with nothing after it), and **Open session** when the current attempt has one. **Cancel task** is last and quiet (an outline button with red text); only its confirmation is red. A task that has ended (completed, failed or cancelled) has nothing to cancel, so it shows no Cancel button and no reason for one; when no other action is left either, the page shows no actions at all. A disabled action's reason is shown under the row, named (`Retry: <reason>`). The page shows no version or attempt bookkeeping; every submission still carries the version and attempt the owner saw. Each is enabled only when the server reports it available, nothing is in flight, the connection is up, and no unconfirmed request is held. While the server reports the handoff unavailable (a code task without a GitHub App), Retry and Reassign are not shown at all, and nothing on the page says why (how the server is built is not the owner's concern). Reassign with no other provider to offer is one line, not an empty picker. Every submission carries the version and attempt the owner saw. Reassign offers only the enabled other providers that offer the role; the server still decides whether the target is accepted. Cancel asks in an in-app dialog; **Keep running** sends nothing. If the task changes while that dialog is open, the dialog closes and sends nothing, and one line says so. That line stays until the owner acts again; a new **Cancel task** asks again, on the version now shown.
- **Implemented:** a lost reply (no response, or a 5xx) is kept as **Resend original request** with its original version, attempt, target and request ID. **Discard** drops it. A 409 or 404 re-reads the task before the notice appears. The notice shows the backend's message, and the reason code beneath it as `Server reason: <code>`.
- **Implemented:** an unconfirmed request is kept only while its task stays on screen. Leaving the page drops it, so a later visit offers no **Resend**. A resend carries the original expected version and request ID, which the server checks. Whether that stops a doubled change when the first request was recorded is not proven against a live backend.
- **Implemented:** version-gated live updates. An older task read never replaces a newer one held. A `task:updated` event refetches the task only when its version is newer than the held one. The task list takes its membership from the latest read. A failed refresh keeps the last view under "Showing the last known state" with **Retry loading**. Only a successful task read clears that line.
- **Implemented:** the project task tree (`TaskTree`), exported from `web/src/features/tasks`. A row is one line: status icon, title, state and age. It shows CI only when the PR head, the CI head and the observation agree and are fresh, and the task is not finished. Otherwise it says nothing about CI. A row this page cannot read is not shown, and the list says how many: "1 task could not be read and is not shown."
- **Wording:** while the connection is down, every action is disabled with "Mainloop is offline." A resend waits for the connection probe to confirm the link, so a lost reply on a dead link cannot be resent blindly.
- **Wording:** the task list is read under its own query key, below the `keys.tasks()` prefix. It does not share the sessions list's `['get', '/tasks']` query. Live invalidation still reaches it. A task page reads its parent by id and its children through the list's `parent_task_id` filter, so it does not read the whole list.
- **Implemented:** tasks appear as agents in the sidebar (see [layout](layout.md)): in their project's group while they have not ended or need the owner, or for ten minutes after they completed or were cancelled when they have not been looked at (then behind the project's **N done**), with the Needs-you icon when they wait on the owner. The Needs-you count (the activity bar's Inbox, the status bar, the phone's bottom bar) replaced the old tasks count and the compact Inbox tab; neither exists now. A task waits on the owner when it has a pending approval, a reason that needs a decision (`owner_decision`, `approval`), or is `waiting` / `publication` with its pull request `open` and CI `success`: nothing automated merges it, so it counts as Needs you rather than Working even though no formal approval or decision is pending. A task whose pull request closed without merging is not derived from its row: the server's attention item lists and counts it, and only when nobody above the task can decide it. A task `blocked` for `session_lost`, `stalled`, `runtime_limit` or `reconciliation` is none of these: it is not an owner decision yet, so it counts under Problems, muted rather than attention-coloured, until automatic recovery fails and a concrete choice exists (not built; see [task-handoff](task-handoff.md)). A `failed` task is Needs you only while at least one of its actions (`retry`, `reassign`, `cancel`) is still available; with every action refused (`cancel_unavailable`, `handoff_unavailable`) there is nothing left for the owner to do about it, so it carries no group here and falls back to wherever else it is listed: **Finished recently** within that group's seven-day window, or its project's task tree beyond it.
- **Implemented:** a blocked task that nobody is working on (`blocked` for `stalled`, `runtime_limit`, `session_lost`, `provisioning_unavailable`, `reconciliation` or `handoff_unavailable`) reads as stuck wherever its session shows, never as working. Its session and attempt can still read `active` (the runner froze, and nothing closed the session), so the session page's badge, the live view's status row and a project's session row say **Stalled**, **Stopped** or **Stuck** in the Needs-you colour with no spinner, instead of **Active** or **working**, and the live transcript stops showing a turn in flight. The task page and the session page add a short notice in plain words (`Stalled: its session showed no activity (marked 4d ago)`; the time is when Mainloop marked it, since the read carries no last-activity time). On the task page Retry is in the actions under it when the server offers it; the session page links to the task for it. A blocked task that waits on the owner (`owner_decision`, `approval`) is not stuck and keeps its own wording. **Not built:** the server does not report when the agent last did anything, so the notice cannot say "no activity since <time>"; that needs a last-activity time on the task projection.
- **Implemented:** the task list has a shared visible-only poll fallback for missed live events, using the same task-list cache as the tree and the explorer. Task detail and list reads consume cancellation signals, so leaving their last observer or hiding an active poll cancels its read.
- **Not proven:** any run against a live backend, the live SSE stream (the event handling is tested through the applier, not a real stream), and layout at phone width in a browser.

## Go status (G8a)

Labels: **implemented** means built in `server/` and covered by tests on a scratch PostgreSQL. Nothing here is live-proven.

- **Implemented:** the task record (migration `00060_tasks`): tasks, attempts, operations, artifacts, reports and event deliveries. The database refuses a changed owner, mode or hierarchy, a version that goes down, a second unfenced attempt for a task, and a writer generation that does not rise by exactly one.
- **Implemented:** the task, attempt and operation state machines in `server/internal/tasks`. Every allowed and refused move is tested.
- **Implemented:** `GET /tasks`, `GET /tasks/{id}`, `GET /task-operations/{id}` and `POST /tasks`, `/tasks/{id}/retry`, `/reassign` and `/cancel`. Reads carry the task version. Writes answer 202 with an operation. An operation is keyed by owner, principal and request ID. The same request ID with the same payload returns the stored operation; with a different payload it answers 409 `request_payload_conflict`.
- **Implemented:** the MCP tools `delegate`, `report`, `task_get`, `task_history` (the same read as `task_get`), `task_list`, `task_cancel`, and the transcript reads `task_transcript` and `transcript_search` ([transcripts](transcripts.md#mcp-tools)), with the per-actor visibility in `api/mcp-tools.json`. A supervisor or child binding authenticates only while its attempt is the task's current, live attempt. `whoami` returns the task fields. Only an `active` attempt authenticates; `creating` does not. A child also needs its parent's current attempt to be `active` and the parent task to be open. Every write re-checks the caller's attempt under the task lock, so an attempt drained after authentication is refused with 403 `inactive_principal`. Merge status stays readable only when merge tools are on, the grant is `workspace`, and the attempt is still `active` and current while its task is `completed`; G10 adds the condition that the task has a merged proposal. `owner_action` is accepted only with `blocked`; a later blocked report with a new `owner_action` replaces the earlier decision even when the status does not change. Agent reads blank the owner-only fields: operation `principal_key`, `request_payload`, `request_digest`, and attempt `evidence_refs`, `result_ref`, `brief_delivery_id`, `retention_hold`.
- **Implemented:** every task change commits with its `task:updated` event in one transaction, from the API and the MCP process alike. A rolled-back change publishes nothing.
- **Implemented:** the preview lookup refuses a workspace owned by a task attempt unless that attempt is `active` and the task's current one.
- **Implemented (G8b):** `delegate` and `POST /tasks` record the task and a `create` operation, and the reconcile loops below provision it. Cancel of a task with no attempt completes at once and ends the task's `requested` create operation (`blocked`, no reason), so a cancelled task is never provisioned. Cancel of a task with an attempt moves the operation to `draining`; the attempt is stopped, fenced and ended.
- **Blocked by contract:** without a GitHub App, a code task's retry and reassign return a `blocked` operation with reason `handoff_unavailable`, and the task view reports both actions as unavailable. The F6 page shows what the server reports, so it does not show them.
- **Not built:** the publication projection beyond the GitHub observation (G8b).

## Go status (G8b)

Labels: **implemented** means built in `server/` and covered by tests on a scratch PostgreSQL with fakes. The tests use a fake workspace runtime, the real sessions service with no kagent client, and fake GitHub observations or the production observer against `githubtest`. Nothing here is live-proven.

- **Implemented:** provisioning (`task-operations` loop). A `requested` create operation locks the task, re-checks it is open, and inserts the attempt (`creating`, capacity held, writer claim for a code task) in one transaction. A coordination task then gets its session and binding from the sessions service. A code attempt also stores an immutable `workspace_request_id`, derived from its attempt ID, before calling the workspace service's idempotent `CreateWithRequestID`. A replay looks up only that request ID before retrying, so an owner's workspace on the same project and branch is never adopted, briefed or deleted by the attempt. The attempt waits for its workspace's kagent Session, then goes `creating → active`, the task `running`, and the brief reaches the agent as one ledger message with a derived id, written before the attempt notes it, so a replay finds it. An interrupted create never makes a second workspace, session or brief.
- **Implemented:** workspace cleanup for an attempt that never received its brief. Cancel and abort delete only the workspace with the attempt's request ID. Each workspace service call has a durable reservation (`workspace_creates_inflight`), committed under the task lock before the call and released when it returns, without a transaction across the call. A drain prevents new reservations; a stale operation claim cannot reserve a call. The settle sweep also checks final attempts until `workspace_cleanup_confirmed`: the workspace is absent and every reserved call has returned. Ending the create operation alone is not proof of absence. A workspace that commits after cancel completed is deleted on return when attachment is refused, or by the sweep if the return was lost or deletion was unconfirmed. An interrupted process that never records its call's return leaves cleanup unresolved; the sweep continues checking its request ID without assuming that a timeout proves absence. Attempts that received a brief retain their workspace for inspection.
- **Implemented:** unresolved final workspace cleanup uses a separate batch of at most 50 attempts per settle sweep, so it cannot consume the runtime stop resolver's batch. Each unresolved look, including an observation or deletion error, durably advances `workspace_cleanup_after` with exponential backoff from 5 seconds to a 5-minute cap. Unchecked cleanup precedes deferred cleanup; due retries are ordered by their retry time. A returning create clears the retry time for a prompt fresh look. Retry time never releases an uncertain reservation or confirms absence. Owner cancel of an already-final task records a completed no-op and preserves its outcome; the settle sweep still finishes runtime disposal and pending workspace cleanup independently.
- **Implemented:** delegate brief prefix. The agent's first message opens with its role and tool guidance (`whoami`, `task_get`, for code the checks, dev sync and pull request tools, `report`) and then `## Assigned work` with the brief as written. A code task's brief, once its workspace exists, opens with "Clone <repo> and create or check out branch <branch> on your first turn." (`tasks.CheckoutLine`, from the workspace row; not repeated when the brief already says it), since kagent's Session carries no workspace. Code tasks add the workspace-environment notes. The stored brief is unchanged.
- **Implemented:** writer claims. A code task claims `(owner, repository, branch)`. The generation rises by exactly one when a released claim is taken again. A branch that another attempt holds leaves the create `requested` with no attempt until the holder is fenced or the provision window passes.
- **Implemented:** capacity. `TASK_MAX_CHILDREN_PER_PARENT` (3) and `TASK_MAX_CHILDREN_GLOBAL` (6) count child tasks that hold a slot: an attempt with `capacity_held`, or a task with no attempt yet. A refusal is 409 `child_capacity` or `global_capacity`, decided under an owner-wide lock. `TASK_MAX_CHILDREN_OVERFLOW` (0) adds an overflow tier above the global limit; an overflow task waits for runtime capacity for up to `TASK_OVERFLOW_WAIT_SECONDS` (900) and then fails, and `/metrics` on `MAINLOOP_METRICS_ADDR` reports slots and refusals (see [Capacity](#capacity) and [Metrics](#metrics)). A slot is freed only when the attempt is fenced with the runtime stop confirmed. The stop is a durable state on the attempt, `stop_state`: `none` while it runs, `requested` from the moment it moves to `draining` (written in the same transaction, before any kagent call, so a crash leaves the request), `confirmed` once the stop observer has proven the session stopped, and `unresolved` after the bound. The database refuses `creating`/`active` with anything but `none`, `draining` with `none`, and `fenced` without `confirmed`, so a claim and slot cannot be released on a guess. Only the observer confirms: the result of cancelling the session in the sessions ledger only closes Mainloop's own open deliveries, and `evidence_refs` is a diagnostic record that nothing reads for safety. The observer takes every kagent context the session has used (the binding's, and each delivery's own), lists all the tasks in each, and cancels any that is not final; a read error, a task it cannot read, or a task it had to cancel means "not stopped yet". A message that was sent but that no kagent task carries yet counts as possibly running until the sessions ledger's hold (`SESSION_UNCERTAIN_HOLD_SECONDS`, 1800) has passed since its row last changed, so an owner cancel that races an in-flight send keeps the claim and slot until the landed turn is stopped; a message that was never sent cannot be running. A resolver (in the settle sweep, or in the cancel operation that is waiting) asks the observer with backoff. A runtime that never answers a cancel (crashed, asleep, or wedged inside a turn) is not left waiting for the owner: once the stop has been requested for a set time without a confirmation (time, not number of looks, from `task_attempts.stop_requested_at`, set with the move to `draining`) the observer also acts on the native session. Both graces are configurable (`TASK_FORCE_SUSPEND_AFTER_SECONDS`, default 120; `TASK_FORCE_DELETE_AFTER_SECONDS`, default 300; the delete grace is at least the first grace). At `ForceSuspendAfter` nothing is pressed any more, because kagent has no suspend call. Mainloop does not read the runtime association, so a runtime kagent has put to sleep is not told apart from an awake one: a turn still unconfirmed waits for the delete grace. A turn that is still unconfirmed at `ForceDeleteAfter` is deleted: the observer deletes the kagent session directly with force (`DeleteSession(force=true)`, idempotent), which terminates a running turn instead of being refused, to release the capacity, and the session's workspace and any unpushed work in it are lost. The delete records `native_deleted_at` on the attempt and `kagent_deleted_at` on the binding when kagent accepts it. An attempt that was already draining when `stop_requested_at` was added has it backfilled from `updated_at`. It does not go through the workspace service's own delete, which purges the session row and would erase the audit trail. A session kagent has lost or settled as failed or deleted is stopped (a stopped attempt takes no more sends: it is cancelled and its credentials are revoked); one already deleting is waited for; the next look confirms. A failed delete, including kagent refusing a delete with `Aborted` while another lifecycle operation runs, confirms nothing and is retried on the next look. After 8 looks without a confirmation the attempt becomes `unresolved` and its task is blocked (`blocked` / `reconciliation`) if still open, and the resolver keeps looking at the slowest pace; a later confirmation still ends the task `cancelled` and releases the claim and slot. A task that already ended (a child cancelled with its parent, or cancelled by the owner) is not blocked and gets no attention card: it keeps its claim and slot until the stop is confirmed, which is internal cleanup the resolver finishes. The unresolved stop is logged as an error on every look past the bound, and every unresolved stop, whatever its task's state, is listed in the orchestration-health view (`stops`: attempt, task and its status, when the stop was requested, how many looks, whether the session was already deleted) until it is confirmed.
- **Implemented:** abort. A refused workspace, a workspace session that does not start within `TASK_PROVISION_WINDOW_SECONDS` (900), or a branch that stays held takes the attempt `creating → draining → fenced → failed`, fails the task, and blocks the create operation (`provisioning_unavailable`). A cancel that arrives mid-provision removes a workspace the agent never used and ends the task `cancelled`, not `failed`; an abort that finds the attempt already taken by a cancel blocks its create operation and leaves the task to the cancel. A workspace request that can never succeed (invalid, or a project that does not exist) aborts at once instead of retrying; any other create failure (database, transport) is retried with backoff only within the provision window, then aborts.
- **Implemented:** settlement. Drain, stop the session, revoke credentials, release the claim, fence, final. Every step is idempotent on the attempt's stored state. Lock order is the task, then its child tasks in id order, then the attempt; a supervisor's drain cancels its open children in the same transaction (task, child tasks in id order, attempt), so they stop even while the supervisor's own stop is unconfirmed; their attempts then settle on their own. A child's report and every child write also hold the parent's current attempt `FOR SHARE` and refuse when it is not `active` or the parent task is closed. A sweep (`task-settle`) finishes attempts left behind by a crash, and ends the attempts of completed coordination tasks. The attempt of a code task that reported `completed` stays live for merge status until the merged completion above completes the task; the sweep then settles it like any completed task's attempt (session cancelled, writer claim and capacity released). Its agent has already reported `completed`, so a further `completed` report is refused (409 while the attempt is live, 403 once it has drained).
- **Implemented:** reports to parents (`task-event-deliveries` loop). Each report row sends its text (`[report from child task <id> attempt <n>; <outcome>; unverified claim]`, plus `Owner action needed:` when set) to `parent-task:<id>` and, for `blocked` and `failed`, to the main thread, through the sessions ledger under a derived message id. A busy session (one open turn) admits the report at once as a `queued` sessions-ledger delivery, in the order it arrived behind whatever else is already queued there, rather than being retried at this layer; the `task-event-deliveries` row moves straight to `queued` and is only watched (not resent) while the sessions-ledger delivery is itself `queued`, `recorded` or `sending`. A parent that ended after the report committed gets no message: the delivery is `cancelled` and the report stays on the child. A ledger row that failed is sent again under a new id, three sends in all (a parent that has ended meanwhile gets no message and the delivery is `cancelled`). A row the ledger failed as never sent (its detail starts `not sent: `, for example kagent's `-32004` refusal while the recipient cannot take input) is safe to repeat, so it is sent up to ten times in all, each resend after a backoff from the failure (30 seconds, doubling to 5 minutes: about half an hour of trying); a recipient that is merely busy for a minute or two does not block the reporting task. A row that ended `cancelled` is the owner stopping the parent's turn, or the parent's session ending: the report is not sent over it, the delivery ends `cancelled`, and the child is not blocked. After three failed sends (ten, when the latest failure was a never-sent one; a send that failed any other way after three gives up at once) the delivery is `uncertain`, `native-delivery-failed:<id>: <detail>` is written to the reporting attempt, and its task becomes `blocked` / `reconciliation`. The first brief is sent and watched the same way: a send to a session that has ended, been archived or is missing gives up at once (`brief-delivery-failed` evidence and `blocked` / `reconciliation`), while a busy session admits the brief at once as `queued` and a workspace not yet ready is tried again. In the `task-briefs` sweep, a ledger row that failed is sent again under the next derived id, three sends in all, then the attempt gets `brief-delivery-failed` evidence and its task becomes `blocked` / `reconciliation`. A session that has ended or been archived gives up at once the same way; one whose workspace is not ready is tried again on the next pass. A row that ended `cancelled` is the owner stopping the turn and steering the child: the attempt is left as it is and the brief is not sent again.
- **Implemented:** GitHub observation (`task-projection` sweep, every `TASK_PROJECTION_SECONDS`, 60). For open code tasks with an attempt it reads the pull request and CI of the task's branch through an `Observer`, stores them on the task and publishes `task:updated`. CI in any state counts only when its head equals the pull request head; otherwise it is `unknown`. A pull request for another branch or repository is ignored, and a PR identity read error makes the projection unavailable. A CI-only error keeps the freshly rechecked PR and description with CI `unknown` and no CI head SHA; partial CI pages are discarded. A moved or missing PR, cancellation or stale observation is not kept. An unchanged observation only refreshes `projected_at` (no version, no event). A projection never changes a task's status.
- **Implemented (G10b):** the production GitHub observer is installed in `serve-api` when the GitHub App is configured. It lists all PR states for the task branch, prefers the newest open PR and otherwise the newest closed or merged PR, and validates both repositories and the branch. That pick applies only when the task has no recorded PR (see the next item). It reads all check-run and commit-status pages for the exact PR head, uses the latest run of each `(app, name)` and latest status of each context, then re-reads the PR. A changed head or identity is not observed. No results mean `unknown`; a failure outranks pending, and only successful results from every reported check/context give `success`. Skipped, neutral and unfamiliar results fail closed. This is CI observation, not merge-policy readiness: required checks, rules and check suites are evaluated by the merge service.
- **Implemented (PRLINK):** a task links the pull request its current attempt opened through Mainloop. The sweep reads the newest `created` `pr_creations` row whose session id is the attempt's binding id (the binding is unique to the attempt) and whose owner, project and head branch are the task's, and passes its PR number to the observer as the expected PR. The observer then reads only that PR and reports it open, closed or merged; if it is missing, or is not a PR for the task's branch and repository, it reports no PR and does not pick another from the branch, so a second PR on the branch, or one someone else opened, never replaces it. A new attempt has a new binding, so it does not inherit the previous attempt's PR. With no such row (the agent opened the PR outside Mainloop, or has not opened one) the branch pick above applies.
- **Implemented (G10b):** observations are read afresh on every sweep, with a five-minute collection bound. The observer captures `observed_at` when collection finishes, before database work, and persistence preserves it in `projected_at` for both changed and unchanged facts. A database delay never refreshes old evidence. Task reads use only the database and mask CI to `unknown` when `projected_at` is absent, in the future or older than five minutes, or the CI head does not equal the PR head. Job completion time is independent of observation freshness. Rate limits (including rate-limit 403s) and 5xx/transport failures are classified for a later sweep: such a failure, of the whole read or of the CI read alone, writes nothing, so the last facts stay with their own `projected_at` (no version, no event) and a green pull request does not flicker to `unknown` for one bad minute; failures that last past five minutes still read as `unknown` by the rule above. Other 4xx refusals fail closed at once. A 404 means absent: no PR when its read is missing, or a known PR with `unknown` CI when a CI source is missing. The observer makes no repository writes and requests read permissions only.
- **Implemented:** retry and reassign: the request drains the running attempt in its own transaction (or reopens a failed task), and the operation stops it, fences it and makes the successor in one transaction, then provisions the successor with a continuation brief. A code task's successor first reads the task branch on origin and starts its workspace at the branch head, or at the base commit when the branch was never pushed. Main and supervisors are limited to `TASK_MAX_HANDOFFS` (3) per task, then 409 `handoff_limit`; the owner is not. See [task-handoff](task-handoff.md). Without a GitHub App a code task's retry and reassign return the `blocked` operation (`handoff_unavailable`, source attempt set) after the target provider is validated; a code task that is already final refuses with 409 `task_terminal`.
- **Implemented:** agent views. An agent sees the reports of its task's current attempt only, no artifacts, no checkpoint or manifest refs, and no `pending_approval_ids`.
- **Implemented:** merged completion (`task-complete` sweep) and `projection.merge_state` / `merge_proposal_id`: `merge_state` is `merged` while the task's own PR is observed merged, and `merge_proposal_id` is set when the sweep completes the task from the merge service's merged candidate. `publication_state` stays null.
- **Implemented:** the liveness sweep (`task-liveness`). It lists the current attempt of every task whose status is still `running` and whose attempt is `active`, so a task it has already blocked drops out on its own and the sweep never repeats work on it; a look that finds nothing to do still touches the attempt's `updated_at` alone, so the batch (capped at 100, ordered by `updated_at`) rotates through a backlog larger than one pass instead of reading the same oldest rows forever. For each it asks `KagentLiveness.ObserveLiveness` with the attempt's own Mainloop session/binding id, never a kagent id: it resolves `agent_bindings.kagent_session_id` fresh from the database first, and a binding with none yet (a coordination attempt before its brief is delivered) is not judged for session loss or stalling, only against the runtime bound. With a kagent session resolved, `kagent.Client.ObserveLiveness` (which wraps `ObserveSession`) answers whether it exists at all (`connect.CodeNotFound` answers "does not exist" rather than an error) and whether its runtime state is terminal (failed or deleting/deleted); either blocks the task `blocked` / `session_lost`. Otherwise activity comes from the A2A tasks of every native context the session has used (the same contexts the stop observer lists): a task waiting on the owner counts as activity now, and otherwise the later of the newest task status timestamp, the delivery ledger's own last-activity record, and the time the sweep first saw the current fingerprint of the session's submitted or working tasks (task id, state, status time, newest history message and its artifacts, stored as `task_attempts.progress_marker` / `progress_at`) stands in — a working status alone is not activity, since a wedged turn stays working forever — kagent's own `Session.updated_at` is not used for this, since it only moves on a lifecycle operation, never a turn. The sweep compares that activity against its own clock (`stalled` past `TASK_STALL_TIMEOUT_SECONDS`, default 2700) and the attempt's `created_at` against the runtime bound (`runtime_limit` past `TASK_MAX_RUNTIME_SECONDS`, default 21600; or
  its `reopened_at`, when a follow-up reopened it or lifted a `runtime_limit` block, if later), in that order, so a session that looks fine but has run too long is still caught. The plain task list is read without artifacts, so it stays small however long the conversation is; the artifacts are read only for the submitted and working tasks (one filtered list per state present), since a finished task's artifacts say nothing about liveness. A read error from kagent is logged and does not skip the bounds that need no read: the runtime bound is still judged from the attempt's `created_at`, and so it is for an attempt with no kagent session yet. A read that keeps failing is counted from its first failure (`task_attempts.liveness_failing_since`, cleared by the first read that works): once it has failed for `TASK_STALL_TIMEOUT_SECONDS` the task is blocked `stalled`, since an attempt that cannot be read is as unjudged as one that shows no activity, and a progress report recovers it like any stalled task and restarts that count, as it restarts the stall clock. The task row and the attempt are locked and re-read before any write: the move is skipped if the attempt is no longer active, the task has ended, is no longer pointed at the checked attempt, or is no longer exactly `running` with no reason — a report that reached the task first (completed, blocked on an owner question, or anything else) owns it, and the liveness signal that raced it is stale. A later progress report from the task's current attempt recovers `session_lost` and `stalled` back to `running` (`reportedState`) and restarts the stall clock, so the next sweep does not block it again from the old fingerprint; `runtime_limit` does not recover this way, since it fires regardless of activity; only the owner's
  [follow-up](#follow-up) lifts it.
- **Implemented:** a cancel of an attempt whose kagent session kagent has entirely forgotten settles instead of waiting forever. `KagentStops.Stopped`, given a `Liveness` observer, checks the same existence/terminal test the liveness sweep uses before listing anything, and answers stopped at once when kagent has no record of the session or reports it terminal: no native context can still carry a live task for a session kagent has forgotten, so there is nothing for `ListTasks`/`FindTaskForMessage` to usefully retry against.
- **Not built:** the rest of the publication projection (`publication_state`; merge states other than `merged`). Without a configured GitHub App, the observation sweep does nothing.
- **Not proven:** any run against kagent, a real workspace, GitHub or a cluster.
