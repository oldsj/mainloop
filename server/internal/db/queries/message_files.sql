-- Files attached to chat messages: see migration 01100_message_files.sql.

-- A file, new. A replay of a share_file call is found by id before this runs.
-- name: InsertMessageFile :exec
INSERT INTO message_files (id, session_id, message_id, direction, name, media_type, data, size_bytes)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8);

-- Drops this session's uploads that no message claimed within the day.
-- name: DeleteStaleUnclaimedFiles :exec
DELETE FROM message_files
WHERE session_id = $1 AND message_id IS NULL AND created_at < now() - interval '1 day';

-- What a session holds in unclaimed uploads, counted before another is stored.
-- name: UnclaimedFileUsage :one
SELECT count(*)::int AS files, coalesce(sum(size_bytes), 0)::bigint AS bytes
FROM message_files WHERE session_id = $1 AND message_id IS NULL;

-- What a session's agent has shared so far, counted before another is stored.
-- name: SharedFileUsage :one
SELECT count(*)::int AS files, coalesce(sum(size_bytes), 0)::bigint AS bytes
FROM message_files WHERE session_id = $1 AND direction = 'to_owner';

-- Claims the given uploads for the message, idempotently: a retry of the same message id matches
-- rows it already claimed. The caller compares the returned ids against what it asked for; fewer
-- means some id was unknown, belonged to another session, or was claimed by a different message.
-- name: AttachMessageFiles :many
UPDATE message_files
SET message_id = sqlc.arg(message_id)::text
WHERE id = ANY(sqlc.arg(ids)::text[]) AND session_id = sqlc.arg(session_id) AND direction = 'to_agent'
  AND (message_id IS NULL OR message_id = sqlc.arg(message_id)::text)
RETURNING id;

-- The files of one message, oldest first, built into the outbound turn alongside its text.
-- name: ListMessageFilesByMessage :many
SELECT id, name, media_type, data FROM message_files
WHERE message_id = sqlc.arg(message_id)::text
ORDER BY created_at, id;

-- The files of every message in a conversation, without their bytes, grouped by the caller.
-- name: ListMessageFilesBySession :many
SELECT id, message_id, name, media_type, size_bytes, direction FROM message_files
WHERE session_id = sqlc.arg(session_id) AND message_id IS NOT NULL
ORDER BY created_at, id;

-- One file of a session, with its bytes. An unclaimed upload is not served back.
-- name: GetMessageFile :one
SELECT id, session_id, message_id, direction, name, media_type, size_bytes, data FROM message_files
WHERE id = sqlc.arg(id) AND session_id = sqlc.arg(session_id) AND message_id IS NOT NULL;

-- One file by id, without its bytes, to recognise a replayed share.
-- name: GetMessageFileMeta :one
SELECT id, session_id, message_id, direction, name, media_type, size_bytes FROM message_files WHERE id = $1;
