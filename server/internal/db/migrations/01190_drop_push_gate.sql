-- +goose Up
-- The push gate and the git read transport are gone (ROADMAP.md, re-scope onto kagent): agents
-- clone and push straight to GitHub with the App installation token infra's egress injects, and
-- the default branch's ruleset guards main. Their tables, triggers and the workspaces' frozen
-- reference columns go with them. Git credentials have no Secret any more: a live one's rows go
-- too, and the per-Session mainloop-git-* Secrets left in kagent are deleted by label
-- (docs/specs/agent-git.md).
DROP TRIGGER IF EXISTS pushgate_writer_fence ON workspace_writer_claims;
DROP FUNCTION IF EXISTS pushgate_writer_fence();
DROP TABLE IF EXISTS workspace_push_reservations;
DROP FUNCTION IF EXISTS workspace_push_reservation_identity();
DROP TABLE IF EXISTS git_push_admissions;
DROP TABLE IF EXISTS git_publications;
DROP FUNCTION IF EXISTS pushgate_publication_identity();
DROP TABLE IF EXISTS git_push_grants;
DROP FUNCTION IF EXISTS pushgate_grant_identity();
DROP TABLE IF EXISTS git_enrollments;
DROP TABLE IF EXISTS git_branch_policies;
ALTER TABLE workspaces
    DROP COLUMN IF EXISTS git_read_decided, DROP COLUMN IF EXISTS git_read_credential,
    DROP COLUMN IF EXISTS git_push_decided, DROP COLUMN IF EXISTS git_push_credential;
DELETE FROM credentials WHERE kind <> 'mcp';
ALTER TABLE credentials DROP CONSTRAINT IF EXISTS credentials_kind_check;
ALTER TABLE credentials ADD CONSTRAINT credentials_kind_check CHECK (kind = 'mcp');
