-- +goose Up
-- The push gate and the git read transport are gone (ROADMAP.md, re-scope onto kagent): agents
-- clone and push straight to GitHub with the App installation token infra's egress injects, and
-- the default branch's ruleset guards main. Their tables, triggers and the workspaces' frozen
-- reference columns go with them. Git credentials are no longer issued: live ones are revoked
-- and the cleanup loop deletes their per-Session mainloop-git-* Secrets (docs/specs/agent-git.md).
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
-- Live Git credentials are revoked, so the credential cleanup loop deletes their Secrets.
UPDATE credentials
SET state = 'revoked', revoked_at = now(), updated_at = now(), next_attempt_at = now()
WHERE kind IN ('git_read', 'git_push') AND state IN ('planned', 'published');
-- Dev-loop targets stop syncing into, and probing, the git container that no longer exists.
UPDATE devloop_targets SET
    sync_paths = COALESCE((SELECT jsonb_agg(e ORDER BY i) FROM jsonb_array_elements(sync_paths) WITH ORDINALITY AS x (e, i)
        WHERE e->>'container' <> 'git'), '[]'::jsonb),
    health_cmd = replace(health_cmd, ' && curl -fsS --max-time 3 -o /dev/null http://127.0.0.1:8003/health', ''),
    smoke_cmd = replace(smoke_cmd, ' --git-url http://127.0.0.1:8003 --git-push-url http://127.0.0.1:8004', '')
WHERE sync_paths @> '[{"container": "git"}]'::jsonb
   OR health_cmd LIKE '%127.0.0.1:8003%' OR smoke_cmd LIKE '%--git-url%';
