-- +goose Up
-- Agent dotfiles delivery is removed (docs/specs/agent-dotfiles.md): owner instructions render into
-- the brief, and skills and subagents ship as an Agent Plugins bundle on kagent's AgentTemplates.
DROP TABLE session_dotfiles_refreshes;
DROP TABLE session_dotfiles;
DROP TABLE dotfiles_exports;
DROP TABLE dotfiles_bundles;
DROP TABLE project_dotfiles_sources;
DROP TABLE owner_dotfiles_sources;
ALTER TABLE owner_memory_entries DROP COLUMN in_dotfiles_commit;

-- +goose Down
-- None: the removed delivery's code is gone with its tables.
