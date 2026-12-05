-- +goose Up
-- Privileged actions and the executor are gone (ROADMAP.md, re-scope onto kagent): ops writes are
-- approved in the infra repository's own tools. Their tables, functions and the devices' approval
-- keys go with them.
DROP TABLE executor_approval_uses;
DROP TABLE privileged_approvals;
DROP TABLE privileged_action_events;
DROP TABLE privileged_actions;
DROP FUNCTION privileged_executor_grants();
DROP FUNCTION privileged_actions_freeze();
DROP FUNCTION privileged_action_events_append_only();
DROP FUNCTION privileged_action_unfinished(text);
DROP FUNCTION privileged_action_unfrozen_allowed(text);
DROP FUNCTION privileged_action_past_approval(text);

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION owner_devices_guard() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.revoked_at IS NOT NULL AND NEW.revoked_at IS DISTINCT FROM OLD.revoked_at THEN
        RAISE EXCEPTION 'owner_devices: a revoked device stays revoked';
    END IF;
    IF NEW.id <> OLD.id OR NEW.owner_id <> OLD.owner_id OR NEW.request_key_x <> OLD.request_key_x
        OR NEW.request_key_y <> OLD.request_key_y OR NEW.key_thumbprint <> OLD.key_thumbprint
        OR NEW.registered_by <> OLD.registered_by OR NEW.created_at <> OLD.created_at
        OR NEW.registration_jti IS DISTINCT FROM OLD.registration_jti
        OR NEW.registration_auth_time <> OLD.registration_auth_time THEN
        RAISE EXCEPTION 'owner_devices: identity and key columns are immutable';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
ALTER TABLE owner_devices
    DROP COLUMN approval_key_thumbprint, DROP COLUMN approval_key_y, DROP COLUMN approval_key_x;
