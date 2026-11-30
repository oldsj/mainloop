-- Task locks. The request key serialises operations with the same idempotency key; the task row
-- lock serialises changes to one task. Take them in that order.

-- name: LockTaskRequest :exec
SELECT pg_advisory_xact_lock(hashtextextended(sqlc.arg(key)::text, 0));

-- Tasks

-- name: InsertTask :one
-- reason stays NULL: a new task has nothing wrong with it yet, and provisioning has not been
-- attempted. See Service.Create. model and effort are the create request's own, already
-- validated against the resolved profile; NULL means the profile's default.
INSERT INTO tasks (
    id, owner_id, project_id, topic_id, parent_task_id, root_task_id, creator_binding_id, title, brief,
    mode, assigned_profile_id, selection_source, provider_constraint, checkout_branch, checkout_ref,
    checkout_depth, model, effort, standing, web_fetch
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20
)
RETURNING *;

-- name: GetStandingTask :one
-- The project's standing supervisor, in any state but retired (docs/specs/project-supervisor.md).
SELECT * FROM tasks
WHERE project_id = $1 AND standing AND status NOT IN ('completed', 'cancelled', 'failed');

-- name: CountStandingTasks :one
-- How many standing supervisors the project has had, retired ones included.
SELECT count(*)::integer FROM tasks WHERE project_id = $1 AND standing;

-- name: ListStandingSupervisors :many
-- Every standing supervisor of the owner's projects that is not retired, with the session of its
-- current attempt
-- (NULL before the attempt has one, or while a successor is being made).
SELECT t.project_id::text AS project_id, t.id AS task_id, t.status, t.reason, t.created_at,
       a.session_id
FROM tasks t
LEFT JOIN task_attempts a ON a.id = t.current_attempt_id AND a.state = 'active'
WHERE t.owner_id = $1 AND t.standing AND t.status NOT IN ('completed', 'cancelled', 'failed');

-- name: GetTask :one
SELECT * FROM tasks WHERE id = $1 AND owner_id = $2;

-- name: GetTaskForUpdate :one
SELECT * FROM tasks WHERE id = $1 AND owner_id = $2 FOR UPDATE;

-- name: ListTasks :many
SELECT * FROM tasks
WHERE owner_id = $1
  AND (sqlc.narg(project_id)::text IS NULL OR project_id = sqlc.narg(project_id))
  AND (sqlc.narg(parent_task_id)::text IS NULL OR parent_task_id = sqlc.narg(parent_task_id))
ORDER BY created_at, id;

-- name: ListChildTasks :many
SELECT * FROM tasks WHERE owner_id = $1 AND parent_task_id = $2 ORDER BY created_at, id;

-- Move a task to a new status. The version check makes a concurrent writer lose: no row back
-- means the task changed. The owner decision is set or cleared with the status.
-- name: UpdateTaskState :one
UPDATE tasks
SET status = $3,
    reason = sqlc.narg(reason),
    decision_attempt_id = sqlc.narg(decision_attempt_id),
    decision_report_id = sqlc.narg(decision_report_id),
    decision_action = sqlc.narg(decision_action),
    version = version + 1,
    updated_at = now()
WHERE id = $1 AND version = $2
RETURNING *;

-- Attempts

-- name: GetTaskAttempt :one
SELECT * FROM task_attempts WHERE id = $1;

-- name: ListTaskAttempts :many
SELECT * FROM task_attempts WHERE task_id = ANY(sqlc.arg(task_ids)::text[]) ORDER BY task_id, number;

-- name: ListTaskAttemptSessions :many
-- The sessions the given tasks' attempts ran in, with their task.
SELECT DISTINCT session_id::text AS session_id, task_id FROM task_attempts
WHERE task_id = ANY(sqlc.arg(task_ids)::text[]) AND session_id IS NOT NULL;

-- name: SetAttemptResult :exec
UPDATE task_attempts SET result_ref = $2, updated_at = now() WHERE id = $1;

-- The task principal behind an MCP binding: its attempt, the task it belongs to, whether that
-- attempt is still the task's current one, and the state of the parent's current attempt.
-- name: GetAttemptPrincipal :one
SELECT a.id AS attempt_id, a.task_id, a.state AS attempt_state, a.role AS attempt_role, a.depth AS attempt_depth,
       t.owner_id, t.status AS task_status, t.mode AS task_mode, t.project_id, t.root_task_id, t.parent_task_id,
       (coalesce(t.current_attempt_id = a.id, false))::boolean AS is_current,
       -- The attempt's runtime identity is one id (session = binding, and the workspace of a code attempt), and the
       -- session it names belongs to the task's project.
       (a.session_id IS NOT DISTINCT FROM a.binding_id
        AND a.workspace_id IS NOT DISTINCT FROM (CASE WHEN t.mode = 'code' THEN a.binding_id END)
        AND (s.id IS NULL OR s.project_id IS NOT DISTINCT FROM t.project_id))::boolean AS scope_consistent,
       coalesce(pt.status, '')::text AS parent_task_status, coalesce(pa.state, '')::text AS parent_attempt_state,
       coalesce(pt.standing, false)::boolean AS parent_standing
FROM task_attempts a
JOIN tasks t ON t.id = a.task_id
LEFT JOIN tasks pt ON pt.id = t.parent_task_id
LEFT JOIN task_attempts pa ON pa.id = pt.current_attempt_id
LEFT JOIN sessions s ON s.id = a.binding_id
WHERE a.binding_id = $1;

-- Locks an attempt against being moved while the caller's write commits, and reads its state.
-- name: LockTaskAttemptShared :one
SELECT * FROM task_attempts WHERE id = $1 FOR SHARE;

-- name: GetTaskCurrentAttempt :one
SELECT current_attempt_id FROM tasks WHERE id = $1;

-- Operations

-- name: InsertTaskOperation :one
INSERT INTO task_operations (
    id, owner_id, principal_key, request_id, request_digest, request_payload, kind, task_id, attempt_id,
    state, last_confirmed_step, source_attempt_id, reason
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13
)
RETURNING *;

-- name: GetTaskOperationByKey :one
SELECT * FROM task_operations WHERE owner_id = $1 AND principal_key = $2 AND request_id = $3;

-- name: GetTaskOperation :one
SELECT * FROM task_operations WHERE id = $1 AND owner_id = $2;

-- name: ListTaskOperations :many
SELECT * FROM task_operations WHERE task_id = ANY(sqlc.arg(task_ids)::text[]) ORDER BY task_id, created_at, id;

-- name: SetTaskOperationState :one
UPDATE task_operations
SET state = $2, last_confirmed_step = $3, reason = sqlc.narg(reason), updated_at = now()
WHERE id = $1
RETURNING *;

-- name: SetTaskOperationTask :one
UPDATE task_operations SET task_id = $2, updated_at = now() WHERE id = $1 RETURNING *;

-- Artifacts

-- name: ListTaskArtifacts :many
SELECT a.* FROM task_artifacts a
JOIN task_operations o ON o.id = a.operation_id
WHERE o.task_id = ANY(sqlc.arg(task_ids)::text[])
ORDER BY o.task_id, a.created_at, a.id;

-- Reports

-- name: InsertTaskReport :one
INSERT INTO task_reports (
    id, task_id, attempt_id, request_id, request_digest, summary, outcome, owner_action, evidence_refs, task_version,
    screenshot_ids
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, sqlc.arg(screenshot_ids)::text[]
)
RETURNING *;

-- name: GetTaskReportByRequest :one
SELECT * FROM task_reports WHERE attempt_id = $1 AND request_id = $2;

-- name: ListTaskReports :many
SELECT * FROM task_reports WHERE task_id = ANY(sqlc.arg(task_ids)::text[]) ORDER BY task_id, created_at, id;

-- name: HasCompletedReport :one
SELECT EXISTS (SELECT 1 FROM task_reports WHERE task_id = $1 AND outcome = 'completed');

-- Event deliveries

-- name: InsertTaskEventDelivery :exec
INSERT INTO task_event_deliveries (id, report_id, recipient_key) VALUES ($1, $2, $3);

-- name: InsertTaskNoticeDelivery :exec
-- Tells a supervisor that the owner started a task under it (docs/specs/project-supervisor.md#owner-tasks).
INSERT INTO task_event_deliveries (id, notice_task_id, recipient_key) VALUES ($1, $2, $3);

-- name: InsertPRClosureDelivery :exec
-- Tells a task's delegating supervisor that the task's pull request was closed without merging
-- (docs/specs/tasks.md#a-pull-request-closed-without-merging).
INSERT INTO task_event_deliveries (id, pr_closure_id, recipient_key) VALUES ($1, $2, $3);

-- name: ListTaskEventDeliveries :many
SELECT * FROM task_event_deliveries WHERE report_id = $1 ORDER BY recipient_key;

-- A change that leaves the status alone but that clients should reread: a new operation or report.
-- name: TouchTask :one
UPDATE tasks SET version = version + 1, updated_at = now() WHERE id = $1 AND version = $2 RETURNING *;

-- A task cancelled before it was provisioned ends its create request with it, so the reconcile
-- loop does not provision a cancelled task.
-- name: BlockRequestedCreateOps :exec
UPDATE task_operations SET state = 'blocked', reason = NULL, updated_at = now()
WHERE task_id = $1 AND kind = 'create' AND state = 'requested';

-- An attempt that has ended no longer needs its create request driven further.
-- name: BlockCreateOpsForAttempt :exec
UPDATE task_operations
SET state = 'blocked', reason = NULL, lease_owner = NULL, lease_until = NULL, updated_at = now()
WHERE kind = 'create' AND target_attempt_id = $1 AND state IN ('target_creating', 'target_ready');

-- Provisioning and settlement. The attempt, the task's pointer to it and the writer claim change
-- in one transaction under the task row lock.

-- name: InsertTaskAttempt :one
-- model and effort are copied from the task row: the create request's own choice, already
-- validated against the resolved profile, or NULL for the profile's default.
INSERT INTO task_attempts (
    id, task_id, number, profile_id, native_provider, configuration_revision, agent_namespace, agent_name,
    role, depth, writer_generation, initial_ref, session_id, binding_id, workspace_id, workspace_request_id,
    model, effort, predecessor_id
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, sqlc.narg(predecessor_id)
)
RETURNING *;

-- name: NextAttemptNumber :one
SELECT (coalesce(max(number), 0) + 1)::int FROM task_attempts WHERE task_id = $1;

-- The native session of a code attempt, once the workspace exists. The environment is filled once.
-- name: AttachAttemptSession :one
UPDATE task_attempts
SET session_id = $2, binding_id = $2, workspace_id = $2,
    environment = coalesce(environment, sqlc.narg(environment)::jsonb), updated_at = now()
WHERE id = $1 AND state = 'creating' AND (session_id IS NULL OR session_id = $2)
RETURNING *;

-- name: SetAttemptInitialRef :execrows
-- Records where a successor's workspace starts, once.
UPDATE task_attempts SET initial_ref = $2, updated_at = now()
WHERE id = $1 AND initial_ref IS NULL AND state = 'creating';

-- name: SetAttemptBrief :exec
UPDATE task_attempts SET brief_delivery_id = $2, updated_at = now() WHERE id = $1;

-- Moves an attempt along an edge of the attempt table. The from state is part of the match, so a
-- concurrent move makes this return no row.
-- name: MoveAttempt :one
UPDATE task_attempts
SET state = sqlc.arg(to_state), capacity_held = sqlc.arg(capacity_held), updated_at = now(),
    -- Entering draining requests the stop in this statement, before anything is asked of kagent.
    stop_state = CASE WHEN sqlc.arg(to_state) = 'draining' THEN 'requested' ELSE stop_state END,
    stop_requested_at = CASE WHEN sqlc.arg(to_state) = 'draining' THEN coalesce(stop_requested_at, now()) ELSE stop_requested_at END,
    evidence_refs = CASE WHEN sqlc.narg(evidence_ref)::text IS NULL THEN evidence_refs
                         ELSE array_append(evidence_refs, sqlc.narg(evidence_ref)::text) END
WHERE id = sqlc.arg(id) AND state = sqlc.arg(from_state)
RETURNING *;

-- name: ListUnsettledAttempts :many
-- Attempts that still hold a runtime although their task has ended, and attempts stuck draining or
-- fenced: the settle sweep finishes them. The idle gate keeps it from racing a handler that is
-- still working on the attempt.
SELECT a.* FROM task_attempts a
JOIN tasks t ON t.id = a.task_id
WHERE (a.state IN ('draining', 'fenced')
       OR (a.state IN ('creating', 'active') AND t.status IN ('completed', 'failed', 'cancelled')))
  AND a.updated_at < now() - make_interval(secs => sqlc.arg(idle_seconds)::float8)
  AND (a.resolve_after IS NULL OR a.resolve_after <= now())
ORDER BY a.updated_at, a.id
LIMIT $1;

-- name: ListActiveAttemptsForLiveness :many
-- The current attempt of every task that still thinks it is running: the liveness sweep checks
-- each one's kagent session and bounds how long it may go without activity or in total. A task
-- already blocked, however that happened, drops out on its own; this sweep never reopens one.
-- A standing supervisor at rest (waiting/idle) is listed too: the sweep wakes it when a turn starts.
SELECT sqlc.embed(a), t.standing FROM task_attempts a
JOIN tasks t ON t.id = a.task_id
WHERE a.state = 'active' AND t.current_attempt_id = a.id
  AND (t.status = 'running' OR (t.standing AND t.status = 'waiting' AND t.reason = 'idle'))
ORDER BY a.updated_at, a.id
LIMIT $1;

-- name: TouchAttemptLiveness :exec
-- Bumps updated_at alone, so a liveness look that finds nothing to do still rotates the attempt
-- behind others in ListActiveAttemptsForLiveness's order, instead of it being picked every pass.
UPDATE task_attempts SET updated_at = now() WHERE id = $1;

-- name: MarkAttemptLivenessReadFailed :exec
-- A liveness read of the attempt's kagent session failed: remember since when reads have been failing
-- (the first failure of a run), and rotate the attempt behind the others like a look that found nothing.
UPDATE task_attempts SET liveness_failing_since = COALESCE(liveness_failing_since, $2), updated_at = now() WHERE id = $1;

-- name: ClearAttemptLivenessFailure :exec
-- A liveness read succeeded, so reads are no longer failing.
UPDATE task_attempts SET liveness_failing_since = NULL WHERE id = $1 AND liveness_failing_since IS NOT NULL;

-- name: RecordAttemptProgress :exec
-- Stores the fingerprint of the attempt's kagent task the liveness sweep just saw change, and when.
-- It writes nothing else, so it never contends with a settle or a report on the attempt's state.
UPDATE task_attempts SET progress_marker = $2, progress_at = $3 WHERE id = $1;

-- name: RestartAttemptStallClock :exec
-- A progress report is proof of life: the stall clock counts from it, against the fingerprint the sweep
-- already holds, and so does the window of failed liveness reads. Without this, a report that recovers a
-- stalled task is overridden by the next sweep, which still finds the old fingerprint, or the first
-- failed read, older than the stall timeout. The stall clock is left alone for an attempt the sweep has
-- not fingerprinted yet (its clock has not started), and the failed-read window for one whose reads work.
UPDATE task_attempts
SET progress_at = CASE WHEN progress_marker IS NOT NULL THEN $2 ELSE progress_at END,
    liveness_failing_since = CASE WHEN liveness_failing_since IS NOT NULL THEN $2 END
WHERE id = $1;

-- name: ListAttemptWorkspaceCleanups :many
-- Final attempts use a separate bounded batch, so cleanup cannot starve runtime stop resolution.
-- Unchecked cleanup comes first; unresolved looks move behind other due work durably.
SELECT * FROM task_attempts
WHERE state IN ('superseded', 'failed', 'cancelled', 'completed')
  AND workspace_request_id IS NOT NULL AND brief_delivery_id IS NULL AND NOT workspace_cleanup_confirmed
  AND updated_at < now() - make_interval(secs => sqlc.arg(idle_seconds)::float8)
  AND (workspace_cleanup_after IS NULL OR workspace_cleanup_after <= now())
ORDER BY workspace_cleanup_after NULLS FIRST, updated_at, id
LIMIT $1;

-- name: SetTaskAttempt :one
UPDATE tasks
SET current_attempt_id = sqlc.narg(current_attempt_id), status = sqlc.arg(status), reason = sqlc.narg(reason),
    accepted_environment = coalesce(accepted_environment, sqlc.narg(accepted_environment)::jsonb),
    decision_attempt_id = CASE WHEN sqlc.arg(status) = 'blocked' THEN decision_attempt_id END,
    decision_report_id = CASE WHEN sqlc.arg(status) = 'blocked' THEN decision_report_id END,
    decision_action = CASE WHEN sqlc.arg(status) = 'blocked' THEN decision_action END,
    version = version + 1, updated_at = now()
WHERE id = sqlc.arg(id)
RETURNING *;

-- Capacity: attempts that still hold a slot, plus tasks not yet given an attempt.
-- name: CountParentCapacity :one
SELECT count(*) FROM tasks t
WHERE t.owner_id = $1 AND t.parent_task_id = $2
  AND (EXISTS (SELECT 1 FROM task_attempts a WHERE a.task_id = t.id AND a.capacity_held)
       OR (t.status NOT IN ('completed', 'failed', 'cancelled') AND NOT EXISTS (SELECT 1 FROM task_attempts a WHERE a.task_id = t.id)));

-- name: CountGlobalCapacity :one
SELECT count(*) FROM tasks t
WHERE t.owner_id = $1 AND t.parent_task_id IS NOT NULL
  AND (EXISTS (SELECT 1 FROM task_attempts a WHERE a.task_id = t.id AND a.capacity_held)
       OR (t.status NOT IN ('completed', 'failed', 'cancelled') AND NOT EXISTS (SELECT 1 FROM task_attempts a WHERE a.task_id = t.id)));

-- CountAllGlobalCapacity is CountGlobalCapacity summed over every owner, for the metrics endpoint.
-- name: CountAllGlobalCapacity :one
SELECT count(*) FROM tasks t
WHERE t.parent_task_id IS NOT NULL
  AND (EXISTS (SELECT 1 FROM task_attempts a WHERE a.task_id = t.id AND a.capacity_held)
       OR (t.status NOT IN ('completed', 'failed', 'cancelled') AND NOT EXISTS (SELECT 1 FROM task_attempts a WHERE a.task_id = t.id)));

-- Overflow tier. SetTaskCapacityTier records the tier of an admission in its transaction: an
-- overflow task starts waiting for runtime capacity now, a base one does not wait.
-- name: SetTaskCapacityTier :exec
UPDATE tasks
SET capacity_tier = sqlc.arg(capacity_tier)::text,
    runtime_wait_since = CASE WHEN sqlc.arg(capacity_tier)::text = 'overflow' THEN now() END
WHERE id = sqlc.arg(id);

-- RestartTaskRuntimeWait starts the wait again for an overflow task's new attempt, which needs a
-- runtime of its own.
-- name: RestartTaskRuntimeWait :exec
UPDATE tasks SET runtime_wait_since = now()
WHERE id = $1 AND capacity_tier = 'overflow' AND status NOT IN ('completed', 'failed', 'cancelled');

-- name: CountRuntimeWaiting :one
SELECT count(*) FROM tasks
WHERE runtime_wait_since IS NOT NULL AND status NOT IN ('completed', 'failed', 'cancelled');

-- ListRuntimeWaits is the runtime-wait sweep's work: each waiting task, whether kagent has
-- accepted a message for its current attempt since the wait began (a delivery with a kagent task
-- id), and whether the wait has run past the window.
-- name: ListRuntimeWaits :many
SELECT t.id, t.current_attempt_id, t.runtime_wait_since::timestamptz AS wait_since,
       EXISTS (
           SELECT 1 FROM task_attempts a JOIN deliveries d ON d.session_id = a.session_id
           WHERE a.id = t.current_attempt_id AND d.task_id IS NOT NULL AND d.created_at >= t.runtime_wait_since
       )::boolean AS accepted,
       (t.runtime_wait_since < now() - make_interval(secs => sqlc.arg(window_seconds)::float8))::boolean AS expired
FROM tasks t
WHERE t.runtime_wait_since IS NOT NULL AND t.status NOT IN ('completed', 'failed', 'cancelled')
ORDER BY t.runtime_wait_since, t.id
LIMIT sqlc.arg(row_limit);

-- ClearTaskRuntimeWait ends a wait, only if it is still the same one.
-- name: ClearTaskRuntimeWait :one
UPDATE tasks SET runtime_wait_since = NULL, updated_at = now()
WHERE id = $1 AND runtime_wait_since = $2
RETURNING *;

-- SessionAwaitsRuntimeCapacity is whether a session is the current, active attempt of a task that
-- is waiting for runtime capacity, so a send kagent refused is tried again rather than failed.
-- name: SessionAwaitsRuntimeCapacity :one
SELECT EXISTS (
    SELECT 1 FROM tasks t JOIN task_attempts a ON a.id = t.current_attempt_id
    WHERE a.session_id = $1 AND a.state = 'active' AND a.stop_state = 'none'
      AND t.runtime_wait_since IS NOT NULL AND t.status NOT IN ('completed', 'failed', 'cancelled')
)::boolean;

-- name: NoteCapacityRefusal :exec
INSERT INTO task_capacity_refusals (reason, total) VALUES ($1, 1)
ON CONFLICT (reason) DO UPDATE SET total = task_capacity_refusals.total + 1;

-- name: ListCapacityRefusals :many
SELECT reason, total FROM task_capacity_refusals ORDER BY reason;

-- Writer claims. A task claim is keyed by its attempt and leaves binding_id empty.

-- name: ClaimTaskWriter :one
INSERT INTO workspace_writer_claims (owner_id, repository, branch, generation, attempt_id, held)
VALUES ($1, $2, $3, 1, $4, true)
ON CONFLICT (owner_id, repository, branch) DO UPDATE
SET generation = workspace_writer_claims.generation + 1, attempt_id = EXCLUDED.attempt_id, binding_id = NULL,
    held = true, fence_evidence_ref = NULL, fenced_at = NULL
WHERE NOT workspace_writer_claims.held
RETURNING generation;

-- name: GetTaskWriterClaim :one
SELECT * FROM workspace_writer_claims WHERE attempt_id = $1;

-- Releases the claim by compare-and-swap on the generation: a claim already moved on is left alone.
-- name: ReleaseTaskWriter :execrows
UPDATE workspace_writer_claims
SET held = false, fence_evidence_ref = $3, fenced_at = now()
WHERE attempt_id = $1 AND generation = $2 AND held;

-- Operations driven by the reconcile loop. Every write is fenced on the claim.

-- name: GetTaskOperationByID :one
SELECT * FROM task_operations WHERE id = $1;

-- name: AdvanceTaskOperation :one
UPDATE task_operations
SET state = sqlc.arg(state), last_confirmed_step = sqlc.arg(step), reason = sqlc.narg(reason),
    attempt_id = coalesce(sqlc.narg(attempt_id), attempt_id),
    target_attempt_id = coalesce(sqlc.narg(target_attempt_id), target_attempt_id),
    checkpoint_ref = coalesce(sqlc.narg(checkpoint_ref), checkpoint_ref),
    lease_owner = NULL, lease_until = NULL, next_attempt_at = now(), updated_at = now()
WHERE id = sqlc.arg(id) AND lease_owner = sqlc.arg(lease_owner) AND attempts = sqlc.arg(attempts)
RETURNING *;

-- name: GetHandoffCheckpoint :one
-- The ref a code task's handoff read for its successor: refs/heads/<branch> when the task branch
-- was on origin, otherwise the task's base ref.
SELECT checkpoint_ref FROM task_operations
WHERE target_attempt_id = $1 AND kind IN ('retry', 'reassign') AND checkpoint_ref IS NOT NULL
ORDER BY created_at DESC, id DESC
LIMIT 1;

-- name: SetTaskOperationSource :exec
UPDATE task_operations SET source_attempt_id = $2, updated_at = now() WHERE id = $1;

-- name: CancelPendingForTask :one
SELECT EXISTS (
    SELECT 1 FROM task_operations WHERE task_id = $1 AND kind = 'cancel' AND state NOT IN ('completed', 'blocked')
);

-- name: OpenOperationsForTask :one
SELECT count(*) FROM task_operations WHERE task_id = $1 AND state NOT IN ('completed', 'blocked');

-- Event deliveries.

-- name: GetTaskEventDelivery :one
SELECT * FROM task_event_deliveries WHERE id = $1;

-- name: CountOpenEventDeliveries :one
SELECT count(*) FROM task_event_deliveries d
JOIN task_reports r ON r.id = d.report_id
WHERE r.task_id = $1 AND d.state IN ('pending', 'queued');

-- name: GetTaskReport :one
SELECT * FROM task_reports WHERE id = $1;

-- The delivery's target and message id are written together with its first claim, so a replay
-- finds the message id the ledger may already hold.
-- name: PrepareTaskEventDelivery :one
UPDATE task_event_deliveries
SET target_attempt_id = sqlc.narg(target_attempt_id), delivery_id = sqlc.arg(delivery_id),
    sends = sends + 1, updated_at = now()
WHERE id = sqlc.arg(id) AND lease_owner = sqlc.arg(lease_owner) AND attempts = sqlc.arg(attempts)
  AND delivery_id IS NULL
RETURNING *;

-- The other pending reports to the same recipient that have no message yet join the message a
-- delivery is preparing, so they are sent as one, even while another claimer holds them: that
-- claimer's own prepare then finds a message id already set and follows the shared message. A row
-- another transaction is preparing right now is skipped (SKIP LOCKED) and keeps its own message.
-- name: JoinTaskEventBatch :many
UPDATE task_event_deliveries
SET target_attempt_id = sqlc.narg(target_attempt_id), delivery_id = sqlc.arg(delivery_id),
    sends = sends + 1, updated_at = now()
WHERE id IN (
    SELECT o.id FROM task_event_deliveries o
    WHERE o.recipient_key = sqlc.arg(recipient_key) AND o.state = 'pending' AND o.delivery_id IS NULL
      AND o.id <> sqlc.arg(leader_id)
      -- A loop firing still inside its minimum interval waits for its own turn.
      AND (o.loop_firing_id IS NULL OR EXISTS (
          SELECT 1 FROM task_loop_firings f WHERE f.id = o.loop_firing_id AND f.not_before <= now()
      ))
    FOR UPDATE SKIP LOCKED
)
RETURNING *;

-- The reports, loop firings and notices one message carries, oldest first.
-- name: ListTaskEventBatch :many
SELECT d.* FROM task_event_deliveries d
LEFT JOIN task_reports r ON r.id = d.report_id
LEFT JOIN task_loop_firings f ON f.id = d.loop_firing_id
LEFT JOIN tasks n ON n.id = d.notice_task_id
LEFT JOIN task_pr_closures c ON c.id = d.pr_closure_id
WHERE d.delivery_id = $1
ORDER BY coalesce(r.created_at, f.created_at, n.created_at, c.created_at), d.id;

-- A message the ledger gave up on is recorded again under a new id.
-- name: ResendTaskEventDelivery :one
UPDATE task_event_deliveries
SET delivery_id = sqlc.arg(delivery_id), state = 'pending', sends = sends + 1, updated_at = now(),
    lease_owner = NULL, lease_until = NULL
WHERE id = sqlc.arg(id) AND lease_owner = sqlc.arg(lease_owner) AND attempts = sqlc.arg(attempts)
RETURNING *;

-- name: SetTaskEventDeliveryState :one
UPDATE task_event_deliveries
SET state = sqlc.arg(state), updated_at = now(), lease_owner = NULL, lease_until = NULL
WHERE id = sqlc.arg(id) AND lease_owner = sqlc.arg(lease_owner) AND attempts = sqlc.arg(attempts)
RETURNING *;

-- Projection (GitHub observation of the task's pull request).

-- name: ListProjectionCandidates :many
-- Code tasks that are not final and have a branch to look at, stalest first.
SELECT t.*, p.full_name AS project_full_name
FROM tasks t
JOIN projects p ON p.id = t.project_id
WHERE t.mode = 'code' AND t.status NOT IN ('completed', 'failed', 'cancelled')
  AND t.current_attempt_id IS NOT NULL
  AND (t.projected_at IS NULL OR t.projected_at < now() - make_interval(secs => sqlc.arg(stale_seconds)::float8))
ORDER BY t.projected_at NULLS FIRST, t.id
LIMIT $1;

-- name: GetAttemptCreatedPR :one
-- The newest pull request the attempt opened through Mainloop, or an attempt it continues (a retry
-- or reassign's successor works on the same branch). Each attempt's binding id is the session id
-- recorded on the creation row, so another task's attempt never matches. Owner, project and head
-- branch must also be the task's, as on main.
WITH RECURSIVE chain AS (
    SELECT id, predecessor_id, binding_id, task_id FROM task_attempts WHERE task_attempts.id = $1
    UNION ALL
    SELECT p.id, p.predecessor_id, p.binding_id, p.task_id
    FROM task_attempts p JOIN chain ON p.id = chain.predecessor_id
)
SELECT c.pr_number
FROM pr_creations c
JOIN chain a ON a.binding_id = c.session_id
JOIN tasks t ON t.id = a.task_id
WHERE c.state = 'created' AND c.pr_number > 0
  AND c.owner_id = t.owner_id AND c.project_id = t.project_id AND c.head = t.checkout_branch
ORDER BY c.created_at DESC, c.id DESC
LIMIT 1;

-- name: SetTaskProjection :one
UPDATE tasks
SET pr_number = $2, pr_url = $3, pr_head_sha = $4, pr_state = $5, ci_state = $6, ci_head_sha = $7,
    pr_repository = sqlc.narg(pr_repository), pr_description = sqlc.narg(pr_description),
    projected_at = sqlc.narg(observed_at), version = version + 1, updated_at = now()
WHERE id = $1
RETURNING *;

-- Refreshes the observation time without a new version or event.
-- name: TouchTaskProjection :exec
UPDATE tasks SET projected_at = sqlc.narg(observed_at), pr_description = sqlc.narg(pr_description) WHERE id = $1;

-- name: ReserveAttemptWorkspaceCreate :one
-- The caller holds the task lock, so a drain cannot race the reservation. A stale claim cannot
-- start another call. No transaction stays open across the workspace service call.
UPDATE task_attempts a
SET workspace_creates_inflight = workspace_creates_inflight + 1, updated_at = now()
WHERE a.id = sqlc.arg(id) AND a.state = 'creating' AND a.workspace_request_id IS NOT NULL
  AND EXISTS (SELECT 1 FROM task_operations o WHERE o.id = sqlc.arg(operation_id)
              AND o.target_attempt_id = a.id AND o.state = 'target_creating'
              AND o.lease_owner = sqlc.arg(lease_owner) AND o.attempts = sqlc.arg(attempts))
RETURNING a.*;

-- name: FinishAttemptWorkspaceCreate :exec
UPDATE task_attempts
SET workspace_creates_inflight = workspace_creates_inflight - 1,
    workspace_cleanup_after = NULL, updated_at = now()
WHERE id = $1 AND workspace_creates_inflight > 0;

-- name: DeferAttemptWorkspaceCleanup :exec
-- Every unresolved look, including an observation/delete error, advances the retry schedule.
-- Five seconds doubles to a five-minute cap; elapsed time never releases a create reservation.
UPDATE task_attempts
SET workspace_cleanup_attempts = workspace_cleanup_attempts + 1,
    workspace_cleanup_after = now() + make_interval(
        secs => least(300, 5 * power(2, least(workspace_cleanup_attempts, 6)))::float8)
WHERE id = $1 AND state NOT IN ('creating', 'active') AND workspace_request_id IS NOT NULL
  AND brief_delivery_id IS NULL AND NOT workspace_cleanup_confirmed;

-- name: ConfirmAttemptWorkspaceCleanup :exec
-- Absence is conclusive only after the attempt stopped accepting creates and every reserved call
-- returned. Ending the task's create operation alone does not rule out a late commit.
UPDATE task_attempts a SET workspace_cleanup_confirmed = true, updated_at = now()
WHERE a.id = $1 AND a.state NOT IN ('creating', 'active') AND a.workspace_request_id IS NOT NULL
  AND a.workspace_creates_inflight = 0 AND a.brief_delivery_id IS NULL
  AND NOT a.workspace_cleanup_confirmed
  AND NOT EXISTS (SELECT 1 FROM workspaces w WHERE w.request_id = a.workspace_request_id);

-- name: SetBindingRole :one
UPDATE agent_bindings SET role = $2, updated_at = now() WHERE session_id = $1 RETURNING *;

-- Internal lookups for the reconcile handlers, which know a row id and not the caller.

-- name: GetTaskByID :one
SELECT * FROM tasks WHERE id = $1;

-- name: GetTaskByIDForUpdate :one
SELECT * FROM tasks WHERE id = $1 FOR UPDATE;

-- Child tasks in id order, locked. Settling a supervisor takes its task, then these, then its
-- attempt: tasks before attempts everywhere.
-- name: ListChildTasksForUpdate :many
SELECT * FROM tasks WHERE parent_task_id = $1 ORDER BY id FOR UPDATE;

-- name: SetAttemptWriterGeneration :exec
UPDATE task_attempts SET writer_generation = $2, updated_at = now() WHERE id = $1 AND writer_generation IS NULL;

-- name: AppendAttemptEvidence :exec
UPDATE task_attempts
SET evidence_refs = CASE WHEN cardinality(evidence_refs) >= 64 OR $2::text = ANY (evidence_refs)
                         THEN evidence_refs ELSE array_append(evidence_refs, $2::text) END,
    updated_at = now()
WHERE id = $1;

-- A child's report also holds the parent's current attempt, so the parent cannot be drained
-- between the check and the commit. Returns no row when the parent has no current attempt.
-- name: LockParentCurrentAttemptShared :one
SELECT a.id, a.state, t.status AS task_status, t.standing
FROM tasks t JOIN task_attempts a ON a.id = t.current_attempt_id
WHERE t.id = $1
FOR SHARE OF a;

-- name: GetBindingKagentSession :one
SELECT kagent_session_id FROM agent_bindings WHERE session_id = $1;

-- name: WorkspaceExists :one
SELECT EXISTS (SELECT 1 FROM workspaces WHERE id = $1);

-- name: GetProjectFullName :one
SELECT full_name FROM projects WHERE id = $1;

-- name: ListOpenOperationsForSource :many
SELECT * FROM task_operations WHERE source_attempt_id = $1 AND state NOT IN ('completed', 'blocked');

-- name: GetWorkspaceEnvironment :one
SELECT environment FROM workspaces WHERE id = $1;

-- Coordination tasks whose supervisor reported completion and that wait for reconciliation.
-- name: ListReconcilingCoordinationTasks :many
SELECT id FROM tasks
WHERE mode = 'coordination' AND status = 'waiting' AND reason = 'reconciliation'
ORDER BY updated_at, id
LIMIT $1;

-- name: ListMergedPublicationTasks :many
-- Code tasks waiting for their publication whose own pull request is observed merged and that the
-- merge service settled: a merged candidate for that exact repository, PR number and head, proposed
-- by one of the task's own attempt sessions. A merge by anyone else is only observed. The newest
-- proposal is the one the task points at. With task_id it re-reads one task, under its lock.
SELECT DISTINCT ON (t.id) t.id, p.id AS proposal_id
FROM tasks t
JOIN task_attempts a ON a.task_id = t.id AND a.binding_id IS NOT NULL
JOIN merge_proposals p ON p.session_id = a.binding_id AND p.owner_id = t.owner_id
JOIN merge_candidates c ON c.id = p.candidate_id
WHERE t.mode = 'code' AND t.status = 'waiting' AND t.reason = 'publication'
  AND t.pr_state = 'merged' AND t.pr_number IS NOT NULL AND t.pr_head_sha IS NOT NULL
  AND c.state = 'merged' AND c.owner_id = t.owner_id AND c.project_id = t.project_id
  AND c.pr_number = t.pr_number AND c.head_sha = t.pr_head_sha AND lower(c.repository) = t.pr_repository
  AND (sqlc.narg(task_id)::text IS NULL OR t.id = sqlc.narg(task_id))
ORDER BY t.id, p.created_at DESC, p.id DESC
LIMIT $1;

-- name: CompleteTaskMerged :one
-- Completes a task the merge service merged. Only the completion sweep calls it.
UPDATE tasks
SET status = 'completed', reason = NULL, decision_attempt_id = NULL, decision_report_id = NULL,
    decision_action = NULL, merge_proposal_id = $3, version = version + 1, updated_at = now()
WHERE id = $1 AND version = $2
RETURNING *;

-- name: DeferAttemptResolve :one
-- An unconfirmed stop that kagent still did not settle: count the look and wait before the next.
UPDATE task_attempts
SET resolve_attempts = resolve_attempts + 1, resolve_after = now() + make_interval(secs => sqlc.arg(delay_seconds)::float8),
    updated_at = now()
WHERE id = sqlc.arg(id)
RETURNING resolve_attempts;

-- name: GetAttemptStopAge :one
-- How long the attempt's stop has been requested, by the database clock. An attempt that entered
-- draining before stop_requested_at existed counts from its last update.
SELECT extract(epoch FROM now() - coalesce(stop_requested_at, updated_at))::float8 AS age_seconds
FROM task_attempts WHERE id = $1;

-- name: MarkAttemptNativeDeleted :exec
-- The resolver had kagent delete the attempt's native session to end its stop.
UPDATE task_attempts SET native_deleted_at = coalesce(native_deleted_at, now()), updated_at = now()
WHERE session_id = $1;

-- name: ListUnresolvedStops :many
-- Attempts whose requested stop is still unconfirmed after the resolver gave up looking: the
-- runtime may still be running and the attempt still holds its capacity. Final tasks included, as
-- they get no owner card; the orchestration health page shows these.
SELECT a.id AS attempt_id, a.task_id, a.session_id, a.state, a.resolve_attempts, a.native_deleted_at,
       coalesce(a.stop_requested_at, a.updated_at)::timestamptz AS stop_requested_at,
       t.status AS task_status
FROM task_attempts a
JOIN tasks t ON t.id = a.task_id
WHERE a.state = 'draining' AND a.stop_state = 'unresolved' AND t.owner_id = $1
ORDER BY coalesce(a.stop_requested_at, a.updated_at), a.id;

-- name: ListFailedBriefAttempts :many
-- Active attempts whose latest brief the sessions ledger ended failed (a cancelled one is the owner
-- steering the child), and that have not been given up on yet: the brief watcher sends them again.
SELECT a.* FROM task_attempts a
JOIN tasks t ON t.id = a.task_id
JOIN deliveries d ON d.id = a.brief_delivery_id
WHERE a.state = 'active' AND t.status NOT IN ('completed', 'failed', 'cancelled')
  AND d.state = 'failed'
  AND NOT ('brief-delivery-failed' = ANY (a.evidence_refs))
ORDER BY a.updated_at, a.id
LIMIT $1;

-- name: GetAttemptDeliveryOutcomeVersion :one
-- Read before native observation, outside a transaction. Once stop is requested, admission is
-- closed and the retained delivery outcomes only advance this total.
SELECT coalesce(sum(d.outcome_version), 0)::bigint AS outcome_version
FROM deliveries d
JOIN task_attempts a ON a.session_id = d.session_id
WHERE a.id = $1;

-- name: ConfirmAttemptStop :one
-- The observer saw nothing running for the attempt's session. This is the only way an attempt's
-- stop_state becomes confirmed; fence checks it. A send admitted before stop may still be in its
-- native call or have an unknown outcome. Those deliveries must reconcile before confirmation.
-- Any outcome committed after the observation began invalidates it, including delivered: an
-- accepted task may still be working. The next observation must see all native tasks final.
-- The version comparison and unresolved-delivery gate use the same UPDATE snapshot. No row means
-- the attempt is not waiting, a delivery has not resolved, or the observation is stale.
UPDATE task_attempts
SET stop_state = 'confirmed', updated_at = now()
WHERE task_attempts.id = sqlc.arg(id) AND task_attempts.state = 'draining'
  AND task_attempts.stop_state IN ('requested', 'unresolved')
  AND NOT EXISTS (
      SELECT 1 FROM deliveries d WHERE d.session_id = task_attempts.session_id
      AND d.state IN ('sending', 'uncertain')
  )
  AND (SELECT coalesce(sum(d.outcome_version), 0)::bigint FROM deliveries d
       WHERE d.session_id = task_attempts.session_id) = sqlc.arg(outcome_version)::bigint
RETURNING *;

-- name: MarkAttemptStopUnresolved :one
-- The resolver has looked the bound number of times. Returns no row when it was already marked, so
-- the caller raises the block once.
UPDATE task_attempts
SET stop_state = 'unresolved', updated_at = now()
WHERE id = $1 AND state = 'draining' AND stop_state = 'requested'
RETURNING *;

-- name: ListSessionNativeContexts :many
-- Every kagent session (A2A context) a Mainloop session has sent a message to, from all of its
-- deliveries.
SELECT DISTINCT kagent_session_id::text AS kagent_session_id FROM deliveries
WHERE session_id = $1 AND kagent_session_id IS NOT NULL AND kagent_session_id <> ''
ORDER BY kagent_session_id;

-- name: ListSessionPossiblyLandingDeliveries :many
-- Deliveries that were sent to kagent and that no task is recorded for, and that the ledger has not
-- resolved (still sending or uncertain) or that a cancel closed: the message may still land and start
-- a task, so the session counts as possibly running while they are inside the hold.
SELECT id, state, kagent_session_id, updated_at FROM deliveries
WHERE session_id = $1 AND kagent_session_id IS NOT NULL AND kagent_session_id <> ''
  AND (task_id IS NULL OR task_id = '')
  AND state IN ('sending', 'uncertain', 'cancelled')
ORDER BY created_at, id;

-- name: PinAttemptInstructionsVersion :one
-- Pins the project instructions version an attempt's brief carries, once: a pinned attempt keeps
-- its version, so every send of its brief renders the same text.
UPDATE task_attempts SET instructions_version = coalesce(instructions_version, sqlc.arg(version)::integer)
WHERE id = sqlc.arg(id)
RETURNING instructions_version;

-- Holds (docs/specs/tasks.md#holds).

-- name: CountOpenTaskAttention :one
-- Open attention items about a task: naming it, or the session of one of its attempts.
SELECT count(*) FROM attention_items a
WHERE a.state = 'open'
  AND (a.task_id = sqlc.arg(task_id)
       OR a.session_id IN (SELECT ta.session_id FROM task_attempts ta WHERE ta.task_id = sqlc.arg(task_id)));

-- name: SetTaskHold :one
UPDATE tasks SET held_until = sqlc.narg(held_until), held_reason = sqlc.narg(held_reason), updated_at = now()
WHERE id = $1
RETURNING *;

-- name: ListExpiredHolds :many
SELECT * FROM tasks
WHERE held_until IS NOT NULL AND held_until <= $1
ORDER BY held_until, id
LIMIT $2;

-- name: ReleaseExpiredHold :execrows
-- Clears a hold that has run out, only if it is still the same hold.
UPDATE tasks SET held_until = NULL, held_reason = NULL, updated_at = now()
WHERE id = $1 AND held_until = $2;

-- name: PinAttemptMemorySeq :one
-- Pins the project memory an attempt's brief carries, once, at the project's current memory
-- sequence: one statement reads the sequence, so every entry at or below it is already committed.
UPDATE task_attempts SET memory_seq = coalesce(memory_seq, (
    SELECT coalesce(max(greatest(m.activated_seq, coalesce(m.ended_seq, 0))), 0)::bigint
    FROM project_memory_entries m WHERE m.project_id = sqlc.arg(project_id)))
WHERE task_attempts.id = sqlc.arg(id) RETURNING memory_seq;

-- name: ReopenAttempt :one
-- A follow-up reopens a completed attempt on its own native session. Only an attempt whose stop was
-- confirmed and that was settled as completed reopens; the stop fence, liveness clocks and capacity
-- start again as for a new attempt. The caller holds the task lock and the session's send lock.
UPDATE task_attempts
SET state = 'active', capacity_held = true, stop_state = 'none', stop_requested_at = NULL,
    resolve_attempts = 0, resolve_after = NULL, progress_marker = NULL, progress_at = NULL,
    liveness_failing_since = NULL, reopened_at = now(), updated_at = now(),
    evidence_refs = CASE WHEN cardinality(evidence_refs) < 64 THEN array_append(evidence_refs, sqlc.arg(evidence_ref)::text)
                         ELSE evidence_refs END
WHERE id = sqlc.arg(id) AND state = 'completed' AND stop_state = 'confirmed'
  AND superseded_at IS NULL AND archived_at IS NULL AND native_deleted_at IS NULL
RETURNING *;

-- name: ReopenTask :one
-- A follow-up moves a completed task back to running. Only the follow-up path calls it; the task
-- state machine never leaves a final status otherwise.
UPDATE tasks
SET status = 'running', reason = NULL, decision_attempt_id = NULL, decision_report_id = NULL,
    decision_action = NULL, version = version + 1, updated_at = now()
WHERE id = $1 AND version = $2 AND status = 'completed'
RETURNING *;

-- name: ReopenTaskSession :execrows
-- The session of a reopened attempt takes messages again. An archived session never reopens: its
-- kagent Session is deleted.
UPDATE sessions SET status = 'active', completed_at = NULL
WHERE id = $1 AND status = 'completed' AND archived_at IS NULL;

-- name: CountSessionPendingDeliveries :one
-- Messages of a session that are waiting or in flight. A task does not complete while its session
-- still has one: a follow-up queued behind the agent's last turn must run, not be cancelled by the
-- stop that follows completion.
SELECT count(*) FROM deliveries
WHERE session_id = $1 AND state IN ('queued', 'recorded', 'sending', 'delivered', 'uncertain');

-- name: RestartAttemptRuntime :exec
-- The owner's follow-up to a task blocked on its runtime bound starts the bound again.
UPDATE task_attempts SET reopened_at = now(), updated_at = now() WHERE id = $1;

-- name: SupersedeAttempt :one
-- A retry or reassign links the attempt it replaces to the successor, in the transaction that makes
-- the successor. A fenced attempt (stopped for the handoff) becomes superseded; one that had already
-- ended keeps its final state. Either way a follow-up never reopens it again.
UPDATE task_attempts
SET successor_id = sqlc.arg(successor_id), superseded_at = now(), updated_at = now(),
    state = CASE WHEN state = 'fenced' THEN 'superseded' ELSE state END
WHERE id = sqlc.arg(id) AND successor_id IS NULL
  AND state IN ('fenced', 'failed', 'cancelled', 'completed')
RETURNING *;

-- name: CountTaskHandoffs :one
-- Retries and reassigns that made a successor attempt.
SELECT count(*) FROM task_attempts WHERE task_id = $1 AND predecessor_id IS NOT NULL;

-- name: SetTaskProfile :one
-- A reassign moves the task to its new provider. The model and effort were checked against the old
-- provider, so they go back to the new provider's defaults. The caller bumps the version in the same
-- transaction.
UPDATE tasks
SET assigned_profile_id = $2, selection_source = 'explicit', model = NULL, effort = NULL, updated_at = now()
WHERE id = $1
RETURNING *;

-- name: ReopenFailedTask :one
-- A retry or reassign of a failed task reopens it, waiting on the handoff. Only that path calls it;
-- the task state machine never leaves a final status otherwise.
UPDATE tasks
SET status = 'waiting', reason = 'handoff', decision_attempt_id = NULL, decision_report_id = NULL,
    decision_action = NULL, version = version + 1, updated_at = now()
WHERE id = $1 AND version = $2 AND status = 'failed'
RETURNING *;

-- name: CountTaskHandoffsSince :one
-- Successor attempts of a task made since a time: a standing supervisor's restarts per hour.
SELECT count(*) FROM task_attempts WHERE task_id = $1 AND predecessor_id IS NOT NULL AND created_at > $2;

-- The latest report of any attempt of a task: what survives a standing supervisor's restart.
-- name: LatestTaskReport :one
SELECT * FROM task_reports WHERE task_id = $1 ORDER BY created_at DESC, id DESC LIMIT 1;

-- Messages the owner, main or Mainloop sent a session after a time, newest first, leaving one out
-- (an attempt's own brief).
-- name: ListSessionMessagesSince :many
SELECT * FROM session_messages
WHERE session_id = sqlc.arg(session_id) AND role = 'user' AND created_at > sqlc.arg(since)
  AND id IS DISTINCT FROM sqlc.narg(skip_id)::text
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg(max_rows);

-- The operation that made an attempt (a create or a handoff).
-- name: GetOperationForTarget :one
SELECT * FROM task_operations WHERE target_attempt_id = $1 ORDER BY created_at DESC, id DESC LIMIT 1;

-- name: LatestAttemptReport :one
SELECT * FROM task_reports WHERE attempt_id = $1 ORDER BY created_at DESC, id DESC LIMIT 1;

-- name: CountProjectCapacity :one
-- The project's worker tasks (child tasks) that hold a slot, counted as CountGlobalCapacity is.
SELECT count(*) FROM tasks t
WHERE t.owner_id = $1 AND t.project_id = $2 AND t.parent_task_id IS NOT NULL
  AND (EXISTS (SELECT 1 FROM task_attempts a WHERE a.task_id = t.id AND a.capacity_held)
       OR (t.status NOT IN ('completed', 'failed', 'cancelled') AND NOT EXISTS (SELECT 1 FROM task_attempts a WHERE a.task_id = t.id)));

-- name: GetProjectMaxWorkers :one
SELECT max_workers FROM projects WHERE id = $1 AND user_id = $2;

-- name: LockProjectMaxWorkers :one
-- FOR NO KEY UPDATE, not FOR UPDATE: it changes no key, so a task inserted in the project (whose
-- foreign key takes FOR KEY SHARE on this row) never waits for it, and cannot deadlock with it.
SELECT max_workers FROM projects WHERE id = $1 AND user_id = $2 FOR NO KEY UPDATE;

-- name: SetProjectMaxWorkers :exec
UPDATE projects SET max_workers = sqlc.narg(max_workers) WHERE id = sqlc.arg(id);

-- name: InsertWorkerLimitAudit :exec
INSERT INTO project_worker_limit_audit (project_id, owner_id, changed_by, session_id, old_max_workers, new_max_workers)
VALUES (sqlc.arg(project_id), sqlc.arg(owner_id), sqlc.arg(changed_by), sqlc.narg(session_id), sqlc.narg(old_max_workers), sqlc.narg(new_max_workers));

-- name: GetProjectSupervisorSettings :one
-- The project's own provider, model and effort for its standing supervisor; NULL is the default.
SELECT supervisor_profile_id, supervisor_model, supervisor_effort FROM projects WHERE id = $1 AND user_id = $2;

-- name: LockProjectSupervisorSettings :one
-- FOR NO KEY UPDATE: a delegate holds its parent (the standing supervisor) and then inserts the
-- child, whose foreign key locks this row FOR KEY SHARE; the settings change locks this row and
-- then the supervisor's. FOR UPDATE here made those two deadlock.
SELECT supervisor_profile_id, supervisor_model, supervisor_effort FROM projects WHERE id = $1 AND user_id = $2 FOR NO KEY UPDATE;

-- name: SetProjectSupervisorSettings :exec
UPDATE projects
SET supervisor_profile_id = sqlc.narg(supervisor_profile_id), supervisor_model = sqlc.narg(supervisor_model),
    supervisor_effort = sqlc.narg(supervisor_effort)
WHERE id = sqlc.arg(id);

-- name: InsertSupervisorSettingsAudit :exec
INSERT INTO project_supervisor_settings_audit (
    project_id, owner_id, changed_by, session_id, old_profile_id, new_profile_id, old_model, new_model,
    old_effort, new_effort, operation_id
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11);

-- name: SetTaskModelEffort :one
-- A standing supervisor's model and effort follow its project's settings: its next attempt starts
-- on them. The caller bumps the version in the same transaction.
UPDATE tasks SET model = sqlc.narg(model), effort = sqlc.narg(effort), updated_at = now()
WHERE id = sqlc.arg(id)
RETURNING *;

-- Code tasks waiting on a pull request that was closed without merging: nothing can merge it, so
-- someone decides (cancel, a new pull request, or already replaced). The closure sweep reads them.
-- name: ListClosedPublicationTasks :many
SELECT id FROM tasks
WHERE mode = 'code' AND status = 'waiting' AND reason = 'publication'
  AND pr_state = 'closed' AND pr_number IS NOT NULL
ORDER BY updated_at, id
LIMIT $1;

-- name: GetPRClosure :one
SELECT * FROM task_pr_closures WHERE task_id = $1 AND pr_number = $2;

-- name: GetPRClosureByID :one
SELECT * FROM task_pr_closures WHERE id = $1;

-- name: InsertPRClosure :one
INSERT INTO task_pr_closures (id, owner_id, task_id, pr_number, state, superseded_by)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (task_id, pr_number) DO UPDATE SET updated_at = task_pr_closures.updated_at
RETURNING *;

-- name: SetPRClosureState :one
UPDATE task_pr_closures SET state = $2, superseded_by = $3, updated_at = now()
WHERE id = $1
RETURNING *;

-- Pull requests of the other tasks in a task's tree, in its repository and newer than the closed
-- one, that are open or merged: the candidates for having replaced it.
-- name: ListReplacementCandidates :many
SELECT id, pr_number, pr_url, pr_state, pr_description FROM tasks
WHERE root_task_id = $1 AND id <> $2 AND owner_id = $3 AND pr_repository = $4
  AND pr_number > $5 AND pr_state IN ('open', 'merged') AND status NOT IN ('failed', 'cancelled')
ORDER BY pr_number, id;

-- Whether the delivery that tells the supervisor of a closed pull request was given up on (its
-- recipient has ended): nobody above the task is left to decide.
-- name: PRClosureDeliveryCancelled :one
SELECT EXISTS (SELECT 1 FROM task_event_deliveries WHERE pr_closure_id = $1 AND state = 'cancelled');
