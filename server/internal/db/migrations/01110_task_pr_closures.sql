-- +goose Up
-- What became of a code task's pull request that was closed without merging: the task waits on
-- publication for ever, and who decides is not always the owner (docs/specs/tasks.md). One row per
-- task and pull request number, so a task sent on to a new pull request that is closed later is a
-- new row. The state says who decides: 'supervisor' (the task's delegating parent was told, in a
-- delivery below, and escalates through its own report if the owner must decide), 'owner' (nobody
-- above the task is left to ask, so the attention sweep opens the owner item) or 'superseded' (a
-- replacement pull request was found, and the task completed linked to it).
CREATE TABLE task_pr_closures (
    id text PRIMARY KEY,
    owner_id text NOT NULL,
    task_id text NOT NULL REFERENCES tasks (id) ON DELETE CASCADE,
    pr_number integer NOT NULL CHECK (pr_number >= 1),
    state text NOT NULL CHECK (state IN ('supervisor', 'owner', 'superseded')),
    -- The replacement pull request's number, in the same repository.
    superseded_by integer CHECK (superseded_by >= 1),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (task_id, pr_number),
    CONSTRAINT task_pr_closures_superseded CHECK ((state = 'superseded') = (superseded_by IS NOT NULL))
);

-- The supervisor's notice is a fourth kind of event delivery, sent in the same batch as its
-- children's reports, loop firings and task notices.
ALTER TABLE task_event_deliveries
    ADD COLUMN pr_closure_id text UNIQUE REFERENCES task_pr_closures (id) ON DELETE CASCADE,
    DROP CONSTRAINT task_event_deliveries_one_item,
    ADD CONSTRAINT task_event_deliveries_one_item CHECK (
        num_nonnulls(report_id, loop_firing_id, notice_task_id, pr_closure_id) = 1
    );

-- +goose Down
DELETE FROM task_event_deliveries WHERE pr_closure_id IS NOT NULL;
ALTER TABLE task_event_deliveries
    DROP CONSTRAINT task_event_deliveries_one_item,
    DROP COLUMN pr_closure_id,
    ADD CONSTRAINT task_event_deliveries_one_item CHECK (
        num_nonnulls(report_id, loop_firing_id, notice_task_id) = 1
    );
DROP TABLE task_pr_closures;
