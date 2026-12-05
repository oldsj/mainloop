# Merge policy and HITL storage

Implemented: a per-project merge policy (`auto` or `approval`), three thin merge tools that
merge only when the exact head SHA is green, and the HITL storage, observation and continuation
contracts that owner decisions use. The merge tools are described in
[Pull requests](pull-requests.md#merge-tools); this page covers the policy and the HITL storage.
See the [re-scope decisions](../../ROADMAP.md#decisions) for why the policy is this small.

History before `e776537` describes the retired Python backend. Where other text on this page differs from the Go status, the Go status is current.

A newly enrolled owner workspace may discover and invoke merge tools only when the existing
`MAINLOOP_MERGE_TOOLS_ENABLED=true` gate is enabled, and its PR identity must satisfy the same
server-resolved project/repository/branch scope used by PR creation. Workspace enrollment does
not change merge policy, enable production flags or grant owner REST access.
The normal production manifests keep merge tools disabled.

## Owner policy

Each project has a merge policy:

- `auto` (the default): an agent's `merge_pull_request` squash-merges the pull request once the CI
  checks on its exact head SHA are green.
- `approval`: `merge_pull_request` refuses with `approval_required`. The only way to merge is
  `merge_pull_request_with_approval`, which kagent holds behind an ordinary tool-approval card
  (`requireApproval`) until the owner approves it.

New projects default to `auto`, version 1. Repository refresh and project upsert preserve owner
choices. There is no repository seed.

`GET /projects/{id}/merge-policy` returns `merge_policy`, `merge_policy_version` and
`writes_enabled`.
Policy mutation is **disabled by default**, returning 503 without updating policy or audit.
An operator may set `MAINLOOP_OWNER_POLICY_WRITES_ENABLED=true` only after establishing
owner-route isolation for both direct and external-gateway access. Only the exact value
`true` enables writes (`TRUE`, `1`, `t` and an empty value leave them off without failing
startup); no development-mode bypass exists. `MAINLOOP_OWNER_HITL_WRITES_ENABLED` and
`MAINLOOP_MERGE_TOOLS_ENABLED` follow the same exact-value rule. This is a deployment opt-in,
not requester authentication: once enabled the existing network boundary must exclude
actors whether they omit Authorization or present an Actor JWT. No manifest enables it here.

`PUT /projects/{id}/merge-policy` accepts only `merge_policy: auto|approval` and
`expected_version`. A changed version returns 409; a missing or other owner's project
returns 404. Actual changes increment the version and append an immutable audit row. Saving
the same value at the current version is a no-op.

The policy is read when a merge tool is called. There are no protected-path globs and no
recorded owner decision ("receipt") behind a merge: under `approval`, Mainloop relies on the
kagent approval card that guards `/mcp/merge-approval`. GitHub's ruleset on the default branch
(a pull request plus real CI checks), where the repository has one, stays the enforcement boundary; changes to the merge code
itself merge under the same policy as any other change.

The owner API uses the existing configured-owner/network-isolation boundary. It does not
add request authentication. **Production enablement requires proof that actors cannot reach
owner routes directly or through an external gateway, with or without an Actor JWT.** Unit
and isolated PostgreSQL tests do not prove deployment isolation.

### Project page

The project page shows the current policy even when editing is disabled. Saving carries the
displayed policy version; a conflict or uncertain save re-reads the current policy before
another explicit save.

React status (migration F7): the project page's merge policy section
(`web/src/features/projects/MergePolicySection.tsx`) follows this contract. A refused save, such as
the 503 while owner writes are off, shows the server's reason as text and locks the section until
the owner refreshes. A refresh rebuilds the form from the re-read policy only after that read
finishes. Proven by offline component tests against MSW handlers; not proven against a live server.

## Task completion

A code task waiting on publication completes once its own pull request is observed merged at
the head it published, whoever merged it: an agent through a merge tool, the owner on GitHub, or
anyone else. See [Tasks](tasks.md).

## Correlation and storage

`models.hitl` describes the versioned kagent extension's approval and ask-user requests and
responses. Native free-text questions preserve `choices: null`; list bounds and malformed-type
validation still apply. Approvals cannot contain a nonempty rejection reason; actual denials
retain their reason. Builder and storage validation reject contradictions before reserving
a response key or recording a decision. Unknown metadata survives decoding but confers no authority. Payloads are limited
to 128 KiB; batches/questions have at most 100 members. Malformed/unknown requests cannot
produce an actionable response. The gateway decoder retains metadata/extensions; the observer validates these types.

The outer continuation retains endpoint, gateway, runtime session, context, task, status
message, request hash, and the complete bounded request (including parent IDs). The leaf
retains independently verified task/session/context, binding when available, pending ID,
native call ID, tool name, arguments hash, and request hash. A Mainloop child observed directly
has a direct route; its parent session alone does not establish propagated A2A delegation.

Only server-verified control-plane creation or gateway continuation associations allow a
propagated leaf. Hints, child IDs, subagent names and arbitrary metadata cannot establish one.
An unverified nested claim remains unavailable with no leaf aliases; it cannot reserve or
disable a verified direct request. Standalone questions require verified session ownership,
but do not require an MCP binding.

`native_observed_sessions` stores verified owner/creator/agent/endpoint/context/revision
snapshots. Observer cursors are stored independently of native deliveries. Save observation
upserts and the covered checkpoint in the same transaction. A changed owner is rejected.
`native_hitl_requests` and `native_hitl_aliases` are rebuildable. Projection and inbox writes
share a transaction, ensuring the main-thread FK row exists and one inbox reference per
projection. Read/unread is presentation state. Consumers must derive pending/answered/
unavailable from projections and recorded responses, not queue response/status fields. Before enabling
these cards, the continuation slice must reject the legacy queue response/dismiss routes.

The response uniqueness key is SHA-256 of the canonical JSON array
`[gateway, leaf_runtime_session_id, leaf_task_id, pending_request_id, leaf_request_hash]`.
Reused native call IDs in different tasks cannot collide. Lock verified leaf keys in sorted
order before alias route selection and response recording. The observer/response consumer
must choose the outermost verified route before first recording and revalidate associations.
Every batch member reserves its leaf key atomically. Unverified aliases never join these locks.

`native_hitl_responses` and its member rows are immutable, with no foreign key to projections.
Same owner/action ID and complete body return the original response; a changed body conflicts.
Any already-answered leaf conflicts under another action or alias. Its original outer
destination/message ID cannot change when new aliases arrive. Rebuilding/deleting projections
cannot erase a recorded decision or uncertainty. Transport state is separate (`recorded`, `sending`,
`accepted`, `uncertain`, `rejected_transport`); the b2 task-bound lane dispatches and reconciles these states.

## Background discovery and structured continuation

Implemented b2: backend startup starts the existing reconciliation loop, whose independently
protected HITL observation step discovers SessionService inventory even with no browser,
Mainloop binding, or delivery row. It never creates or resumes an Actor. The configured gateway
creator must match the server's configured kagent user and Mainloop owner before task contents
are fetched. Bound sessions must also retain their stored owner/runtime identity. Gateway
agent resource names select a relative endpoint under the configured gateway; runtime
`a2a_authority` is checked as a logical actor identity and is never fetched as a URL.
Missing creator, agent, revision, conflicting bindings, archived sessions, or replacements
cannot enable answers. A standalone observation creates no project, MCP grant, or delivery.

Inventory sweeps repeat every 30 seconds, continuing unfinished pages on subsequent passes.
Each pass processes at most 50 inventory records and 50 listed tasks, at most 10 task snapshot
reads including nested reads, with a two-second scheduling budget and per-operation timeouts.
Inventory and task enumeration each get at most half a second so failed listings cannot starve
known pending requests. PostgreSQL stores the inventory cursor and per-session task cursors;
least-recently-scanned sessions and least-recently-checked tasks rotate across restart. Upserts
and the cursor covering them commit together. Invalid tokens restart that enumeration without
inferring deletions. Partial listings and temporary failures never imply completion.

`GET /hitl-observer/status` exposes pending task count, oldest check time, and bounded inventory
diagnostics. This backlog describes observation work, not a guaranteed discovery latency.
Known requests become stale on transient reads and unavailable on confirmed deletion,
cancellation, archive, replacement, or changed pending identity. Valid new requests get a new
reference; repeated identical events retain the same reference/card. A changed status-message
ID with unchanged pending payload supersedes the earlier observation: its card expires and
its aliases leave route selection, while its snapshot and any recorded response remain.
Later failures cannot reactivate superseded controls. A genuinely unavailable verified parent
still holds its relationship; it is not treated as a superseded observation. Unsupported extension
payloads and `auth_required` produce non-actionable attention. Metadata and extensions survive
A2A decoding and stream projection, including changed payloads with an unchanged task state.

`GET /hitl/{request_id}` returns the owner-scoped projection, selected route, recorded response,
transport state, and whether that particular view may answer. Inbox entries carry the same
`hitl_request_id`; read/unread remains presentation state. Card titles/status derive from
observations and recorded responses, including uncertainty after a rebuild. Generic queue
responses and internal generic status/response mutations reject HITL cards.

`POST /hitl/{request_id}/respond` accepts `action_id` and a complete typed `response`. This route
is disabled unless **`MAINLOOP_OWNER_HITL_WRITES_ENABLED=true`** exactly. Like the policy gate,
this is an operator opt-in after proving owner-route isolation, not request authentication.
Only the live dev instance (a single-owner prototype; see `charts/mainloop/ci/live-dev-values.yaml`) enables it. Fresh ownership/task checks, exact batch validation, sorted verified
leaf locks and route revalidation precede immutable recording. Same action/body is idempotent;
another action or contradictory batch cannot take any already-recorded leaf member.

After recording, the HTTP response returns the immutable response and current transport
state before native dispatch. Dispatch runs after the response; the existing durable
response reconciler recovers it if that callback is lost. Neither a slow native
stream nor post-recording reads delay acknowledgement of a recorded decision.
The client bounds this POST to 90 seconds.
Timeouts and network/5xx errors retain uncertain delivery and reconcile the stored response
without resubmitting. A 4xx displays the server's detail and ends the recording state;
an unsuccessful subsequent refresh preserves that detail.

Trusted associations are read only from the server-owned association store. No public endpoint
imports associations and no payload field creates them. Deployment integration must populate
that store from verified creation/continuation evidence before propagated answers work.
Direct Mainloop children remain direct despite their parent binding. Unverified propagated
claims get separate unavailable cards with no leaf locks or aliases. Verified but unresolved
or ambiguous parents hold only their verified relationship. Before a decision is recorded, the outermost
verified route is the sole answerable view; after it, the recorded response always wins,
including when new aliases arrive or projections are rebuilt. Nested questions preserve distinct
outer and child request IDs. Provider-local subagents have no assumed supported mapping.

Background response recovery has its own two-second budget per reconciliation pass, including
all remote phases across at most ten responses. Attempt timestamps advance before remote work,
so interrupted responses rotate behind untouched work across passes and restarts. Budget
cancellation after a send claim preserves `sending`; subsequent recovery observes uncertainty
without replay. Ordinary reconciliation and housekeeping proceed after that bounded share.

Task attention recovery has a separate two-second share over at most ten committed responses
whose trees retain approval links or an approval wait. Pending transport keeps its existing
attempt ordering; finished transport timestamps rotate attention recovery. No recovery creates
a new decision, card or native turn. Attention failures cannot consume the response transport
share, and finished transports need no further native reads or sends to repair attention.

The task-bound continuation lane bypasses ordinary queued turns and never calls session
replacement or prompt delivery. The decision and outbound message ID are durable before a
send attempt is claimed. A crash while still `recorded` can recover and send; persisted
`sending` after a crash is uncertain and is observed without replay. Only exact outbound
message identity and structured response in the original task history prove acceptance;
a changed status alone does not. Structured continuations include the required A2A message
part; the decision remains in HITL extension metadata and targets the original task/context.
The client only automatically retries the documented definite
`KAGENT_SEND_NOT_ACCEPTED`; a definite pre-send connection failure also leaves the recorded
attempt eligible. Uncertain decisions cannot be submitted again through a child alias.
A confirmed invalid destination before dispatch becomes `rejected_transport`; uncertainty
following a possible send remains uncertainty. Delivery acceptance does not complete the task.
A status-message-ID refresh alone does not invalidate an already-recorded decision: dispatch
still requires the exact original task/context, pending payload hash and verified leaf keys,
and never rewrites the response's original status snapshot or destination.

Production nested evidence import, provider restoration/retention, owner-route isolation, and
same-turn provider capabilities remain enablement prerequisites. These are fake
transport/PostgreSQL proofs, not deployed Actor restoration. Shared UI controls are described in [inbox](inbox.md) and [chat](chat.md#native-structured-input).

## Shared UI controls

HITL GET/POST responses include display context from owner-scoped observed/bound session rows,
a verified leaf provider when available, and `writes_enabled`. `GET /sessions/{id}/hitl` lists
up to 100 non-superseded request IDs for that owned session, including read-only answered
requests and alias links. Display context never grants response authority. A merge approval
is an ordinary tool-approval card for `merge_pull_request_with_approval`, rendered like any other
tool call; Mainloop adds no merge summary or merge-specific review step.

Tests feed real observer/owner-API results from isolated PostgreSQL and a fake gateway into the
shared renderer and response builder. Seeded states supplement this for provider labels,
escaping and malformed payloads. This is not deployed or browser/live-agent proof.

### Web request card and submit state

The React client (`web/src/features/hitl`) renders `HITLCard` and `HITLRequest` against the
contract in `api/openapi.yaml`. The Go endpoints and request cards have isolated PostgreSQL,
fake-runtime and component test coverage; this is not deployed proof.

- All cards for one request id share one state machine and one query-cache entry. Only one
  submit per request is in flight. The card polls only while the tab is visible and stops once
  a decision is delivered.
- A send waits 90 seconds. A timeout or network failure locks the request as uncertain, says
  not to submit again, and re-reads it. The lock clears only when the re-read shows a recorded
  decision. A 5xx is treated the same way. A 4xx shows the server's detail and refreshes.
- A refused send (503) with the owner-write gate off is shown as "Responding is disabled on the
  server. Nothing was recorded." only after a re-read proves the request is still unanswered and
  writes are off. Otherwise the 503 locks the request as uncertain. The disabled state also shows
  whenever the read reports `writes_enabled=false` and no decision exists.
- If a re-read after an uncertain send shows no recorded decision, the card titles the state "No
  decision was recorded" and says "Reload to answer again." "Refresh status" re-reads but keeps the
  lock while no decision is recorded. Reloading the page is what lets the owner answer again.
- A request view missing its session identity or payload renders an error state with a refresh
  action instead of the card.
- Controls follow the server: they are off while the read is stale, the request is not
  answerable, writes are off, a decision exists, or a send is in flight.
