-- +goose Up
-- The agent Git token can push to every project (docs/specs/agent-git.md), so Mainloop no longer
-- reads whether a default branch has a ruleset, nor asks the owner to add one.
DELETE FROM attention_items WHERE source_kind = 'git_ruleset';
ALTER TABLE projects DROP COLUMN IF EXISTS default_branch_guarded;

-- +goose Down
-- Removed for good: Mainloop is greenfield and keeps no path back to the ruleset gate.
SELECT 1;
