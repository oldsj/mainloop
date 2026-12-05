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
-- Dev-loop targets stop syncing into, and probing, the git container that no longer exists.
UPDATE devloop_targets SET
    sync_paths = COALESCE((SELECT jsonb_agg(e ORDER BY i) FROM jsonb_array_elements(sync_paths) WITH ORDINALITY AS x (e, i)
        WHERE e->>'container' <> 'git'), '[]'::jsonb),
    health_cmd = replace(health_cmd, ' && curl -fsS --max-time 3 -o /dev/null http://127.0.0.1:8003/health', ''),
    smoke_cmd = replace(smoke_cmd, ' --git-url http://127.0.0.1:8003 --git-push-url http://127.0.0.1:8004', '')
WHERE sync_paths @> '[{"container": "git"}]'::jsonb
   OR health_cmd LIKE '%127.0.0.1:8003%' OR smoke_cmd LIKE '%--git-url%';
