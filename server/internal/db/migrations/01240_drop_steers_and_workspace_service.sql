-- +goose Up
-- Steers and the workspace service are gone (docs/specs/sessions.md, docs/specs/workspaces.md): a
-- message to a busy session queues as its next turn, and kagent no longer starts a service in a
-- workspace. A project keeps its preview ports, under their own name.
DROP TABLE IF EXISTS delivery_steers;
ALTER TABLE workspaces DROP COLUMN IF EXISTS service_command;
ALTER TABLE projects DROP COLUMN IF EXISTS workspace_service_command;
ALTER TABLE projects RENAME COLUMN workspace_service_ports TO preview_ports;

-- +goose Down
ALTER TABLE projects RENAME COLUMN preview_ports TO workspace_service_ports;
