-- +goose Up
-- Agents reach MCP with the kagent Actor JWT (docs/specs/agent-auth.md), so Mainloop no longer
-- issues MCP credentials. Live ones are revoked, so the cleanup loop deletes their Secrets; the
-- ones already cleaned up go. The binding's credential identity named only MCP Secrets.
UPDATE credentials
SET state = 'revoked', revoked_at = now(), updated_at = now(), next_attempt_at = now()
WHERE kind = 'mcp' AND state IN ('planned', 'published');
DELETE FROM credentials WHERE kind = 'mcp' AND state = 'deleted';
ALTER TABLE agent_bindings DROP COLUMN IF EXISTS credential_identity;

-- +goose Down
ALTER TABLE agent_bindings ADD COLUMN IF NOT EXISTS credential_identity text;
