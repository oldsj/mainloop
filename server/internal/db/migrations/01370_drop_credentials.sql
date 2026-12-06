-- +goose Up
-- Agents reach MCP with the kagent Actor JWT and GitHub with the egress-injected installation
-- token, so Mainloop issues no per-Session credentials and keeps no credential Secrets
-- (docs/specs/credentials.md). The credentials table and its cleanup loop's rows go.
DROP TABLE IF EXISTS credentials;
-- The kagent this runs on has no fresh-conversation fork, so a fork intent no longer records one.
ALTER TABLE checkpoint_forks DROP COLUMN IF EXISTS fresh_conversation;

-- +goose Down
-- Removed for good: Mainloop is greenfield and keeps no path back to per-Session credentials.
SELECT 1;
