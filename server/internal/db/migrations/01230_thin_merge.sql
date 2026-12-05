-- +goose Up
-- Merging is a thin check: auto merges the exact head once it is green, approval goes through the
-- kagent approval card of merge_pull_request_with_approval (docs/specs/pull-requests.md). The merge
-- ledger (candidates, proposals, request keys, results), the HITL proposal bindings and the
-- proposal attention items go away with it.

DROP VIEW IF EXISTS attention_visible;

DELETE FROM attention_items WHERE source_kind = 'merge_proposal' OR reason_code = 'merge_approval';
ALTER TABLE attention_items DROP CONSTRAINT IF EXISTS attention_items_reason_code_check;
ALTER TABLE attention_items ADD CONSTRAINT attention_items_reason_code_check
    CHECK (reason_code IN ('reconciliation', 'runtime_stop_unresolved', 'session_lost', 'stalled', 'runtime_limit'));

ALTER TABLE tasks DROP COLUMN IF EXISTS merge_proposal_id;

DROP TABLE IF EXISTS hitl_merge_tools;
DROP TABLE IF EXISTS merge_results;
DROP TABLE IF EXISTS merge_request_keys;
DROP TABLE IF EXISTS merge_proposals;
DROP TABLE IF EXISTS merge_candidates;
DROP FUNCTION IF EXISTS merge_ledger_immutable();

-- The one visibility rule (G9b), without the proposal clauses: the open attention items the owner
-- should see now. The snapshot, its count, the unread count and a session's needs_owner all read
-- this view, so they cannot disagree. An open item is hidden when
--   * its session is archived or finished;
--   * a HITL request already has a live answer (recorded, sending, accepted or uncertain), so
--     an answered request does not prompt again while the answer travels;
--   * its session belongs to a task attempt that is not the task's current, unfinished attempt
--     (replaced, ended, archived or its native session deleted), or its task is final.
-- The task join is read-only. A HITL item's task_id is kagent's A2A task, so only a queue or
-- task-decision item uses its own task_id.
CREATE VIEW attention_visible AS
SELECT a.id, a.owner_id, a.source_kind, a.session_id, a.read_at
FROM attention_items a
LEFT JOIN sessions s ON s.id = a.session_id
LEFT JOIN task_attempts ta ON ta.session_id = a.session_id
LEFT JOIN tasks t ON t.id = CASE
    WHEN ta.id IS NOT NULL THEN ta.task_id
    WHEN a.source_kind <> 'hitl_request' THEN a.task_id
END
WHERE a.state = 'open'
  AND (a.source_kind <> 'task_reconciliation' OR EXISTS (
      SELECT 1 FROM task_reconciliation_needs n WHERE n.task_id = a.task_id AND n.owner_id = a.owner_id))
  AND (a.session_id IS NULL OR (s.archived_at IS NULL AND s.status NOT IN ('completed', 'failed', 'cancelled', 'superseded')))
  AND (a.source_kind <> 'hitl_request' OR NOT EXISTS (
      SELECT 1 FROM hitl_responses r
      WHERE r.request_id = a.source_id AND r.state IN ('recorded', 'sending', 'accepted', 'uncertain')))
  AND (a.source_kind = 'task_reconciliation' OR t.id IS NULL OR t.status NOT IN ('completed', 'failed', 'cancelled'))
  AND (ta.id IS NULL OR (
      ta.archived_at IS NULL AND ta.native_deleted_at IS NULL
      AND ta.state IN ('creating', 'active', 'draining') AND t.current_attempt_id = ta.id));

-- +goose Down
-- Irreversible: the merge ledger and its proposal attention are removed, not archived.
