-- +goose Up
-- Mainloop creates kagent Sessions with the Agent only (docs/specs/workspaces.md): the agent clones
-- the repository and checks out its branch on its first turn. Workspace preparation and its receipts
-- are gone, and the workspace service command is no longer sent. The runtime association was only
-- ever read from kagent, never stored, so nothing else is dropped.
DROP TABLE IF EXISTS workspace_preparations;
ALTER TABLE workspaces DROP COLUMN IF EXISTS service_command;

-- +goose Down
-- None: the removed preparation's code is gone with its table.
