-- name: GetProjectHarness :one
SELECT harness FROM project_harnesses WHERE project_id = $1;

-- name: SetProjectHarness :exec
INSERT INTO project_harnesses (project_id, harness) VALUES ($1, $2)
ON CONFLICT (project_id) DO UPDATE SET harness = excluded.harness;

-- name: ClearProjectHarness :exec
DELETE FROM project_harnesses WHERE project_id = $1;

-- name: GetProjectOwner :one
SELECT user_id FROM projects WHERE id = $1;
