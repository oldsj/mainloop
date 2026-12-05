-- +goose Up
-- A project picks a kagent Harness (docs/specs/harness.md) instead of a registered development
-- environment. The environment registry, its versions, grants and project selections are removed,
-- and so is every pinned environment on workspaces, attempts and tasks: the image now comes from the
-- Harness of the Agent a workspace runs on, which the attempt already records. IF EXISTS because
-- mainloop-dev ran this change once under an earlier number, and it was 01250 until production had
-- applied 01320 first (goose refuses a missing migration below the database version).
DROP TABLE IF EXISTS project_environment_selections;
DROP TABLE IF EXISTS environment_grants;
ALTER TABLE IF EXISTS dev_environments DROP CONSTRAINT IF EXISTS dev_environments_default_version_fk;
DROP TABLE IF EXISTS environment_versions;
DROP FUNCTION IF EXISTS reject_environment_version_mutation();
DROP TABLE IF EXISTS dev_environments;

ALTER TABLE workspaces DROP COLUMN IF EXISTS environment;
ALTER TABLE tasks DROP COLUMN IF EXISTS accepted_environment;

-- The routing trigger names the attempt's environment, so it is replaced before the column goes.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION task_attempt_routing_immutable() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF ROW(OLD.task_id, OLD.number, OLD.profile_id, OLD.native_provider, OLD.configuration_revision, OLD.agent_namespace, OLD.agent_name, OLD.role, OLD.depth, coalesce(OLD.initial_ref, NEW.initial_ref), OLD.workspace_request_id, OLD.model, OLD.effort)
        IS DISTINCT FROM ROW(NEW.task_id, NEW.number, NEW.profile_id, NEW.native_provider, NEW.configuration_revision, NEW.agent_namespace, NEW.agent_name, NEW.role, NEW.depth, NEW.initial_ref, NEW.workspace_request_id, NEW.model, NEW.effort) THEN
        RAISE EXCEPTION 'attempt routing is immutable';
    END IF;
    RETURN NEW;
END $$;
-- +goose StatementEnd
ALTER TABLE task_attempts DROP COLUMN IF EXISTS environment;

-- The Harness a project's code workspaces run on: one of the operator's WORKSPACE_HARNESSES. No
-- row means the provider profile's own workspace Agent.
CREATE TABLE IF NOT EXISTS project_harnesses (
    project_id text PRIMARY KEY REFERENCES projects (id),
    harness text NOT NULL CHECK (harness ~ '^[a-z0-9]([-a-z0-9]*[a-z0-9])?$' AND length(harness) <= 63)
);

-- +goose Down
-- Removed for good: Mainloop is greenfield and keeps no path back to the environment registry.
DROP TABLE IF EXISTS project_harnesses;
