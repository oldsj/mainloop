-- +goose Up
-- Agent dotfiles delivery is removed (docs/specs/agent-dotfiles.md): owner instructions render into
-- the brief, and skills and subagents ship as an Agent Plugins bundle on kagent's AgentTemplates.
DROP TABLE IF EXISTS session_dotfiles_refreshes;
DROP TABLE IF EXISTS session_dotfiles;
DROP TABLE IF EXISTS dotfiles_exports;
DROP TABLE IF EXISTS dotfiles_bundles;
DROP TABLE IF EXISTS project_dotfiles_sources;
DROP TABLE IF EXISTS owner_dotfiles_sources;
ALTER TABLE owner_memory_entries DROP COLUMN IF EXISTS in_dotfiles_commit;

-- +goose Down
-- None: the removed delivery's code is gone with its tables.
