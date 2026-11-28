-- +goose Up
-- Files attached to chat messages, in both directions. The owner uploads a file ahead of the message
-- that carries it (POST /sessions/{id}/files, direction to_agent, message_id NULL), and the message
-- claims it in the same transaction as its session_messages insert. An agent's share_file call writes
-- a to_owner file together with the assistant message that shows it, so a to_owner row always has a
-- message. Bytes live in the row, as message_images do: there is no object store to use. An upload
-- nothing claims is deleted the next time that session uploads, a day after it was made.
CREATE TABLE message_files (
    id text PRIMARY KEY,
    session_id text NOT NULL REFERENCES sessions (id) ON DELETE CASCADE,
    message_id text REFERENCES session_messages (id) ON DELETE CASCADE,
    direction text NOT NULL CHECK (direction IN ('to_agent', 'to_owner')),
    name text NOT NULL,
    media_type text NOT NULL,
    data bytea NOT NULL,
    size_bytes integer NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    CHECK (direction = 'to_agent' OR message_id IS NOT NULL)
);
CREATE INDEX message_files_message ON message_files (message_id);
CREATE INDEX message_files_session ON message_files (session_id, created_at);

-- +goose Down
DROP TABLE IF EXISTS message_files;
