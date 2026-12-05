-- Owner instructions (docs/specs/owner-instructions.md): the owner's standing instructions for
-- every agent, versioned as project instructions are.

-- name: GetCurrentOwnerInstructions :one
-- The owner's current instructions: the highest version. No row means none were ever set.
SELECT * FROM owner_instruction_versions
WHERE user_id = $1
ORDER BY version DESC
LIMIT 1;

-- name: GetOwnerInstructionVersion :one
SELECT * FROM owner_instruction_versions WHERE user_id = $1 AND version = $2;

-- name: InsertOwnerInstructionVersion :one
-- Callers hold the owner's instructions lock (db.XactLock); the primary key refuses a second
-- writer of the same version.
INSERT INTO owner_instruction_versions (user_id, version, text)
VALUES ($1, $2, $3)
RETURNING *;

-- name: PinAttemptOwnerInstructions :one
-- Pins the owner instructions version an attempt's brief carries, once: a pinned attempt keeps its
-- version, so every send of its brief renders the same text.
INSERT INTO owner_instruction_pins (attempt_id, version)
VALUES (sqlc.arg(attempt_id), sqlc.arg(version))
ON CONFLICT (attempt_id) DO UPDATE SET version = owner_instruction_pins.version
RETURNING version;
