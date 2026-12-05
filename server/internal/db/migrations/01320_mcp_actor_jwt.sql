-- +goose Up
-- Agents reach MCP with the kagent Actor JWT (docs/specs/credentials.md), so Mainloop no longer
-- issues MCP credentials. The live ones are revoked, so the cleanup loop deletes their Secrets. The
-- binding's credential identity named only MCP Secrets.
UPDATE credentials
SET state = 'revoked', revoked_at = now(), updated_at = now(), next_attempt_at = now()
WHERE kind = 'mcp' AND state IN ('planned', 'published');
ALTER TABLE agent_bindings DROP COLUMN IF EXISTS credential_identity;

-- +goose Down
ALTER TABLE agent_bindings ADD COLUMN IF NOT EXISTS credential_identity text;
