-- +goose Up
-- Whether the project's default branch has a ruleset that requires a pull request and at least one
-- status check (docs/specs/agent-git.md). NULL until the metadata refresh has read the rules.
-- Without one, the project gets one attention item and agents get read-only Git.
ALTER TABLE projects ADD COLUMN default_branch_guarded boolean;
