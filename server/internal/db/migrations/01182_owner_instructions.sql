-- +goose Up
-- The owner's standing instructions for every agent in every project
-- (docs/specs/owner-instructions.md), as project instructions are for one project. Every change is
-- a new row; the highest version is current, and no row means none were ever set (version 0). Rows
-- are never updated, so a brief rendered from a version can be read back.
CREATE TABLE IF NOT EXISTS owner_instruction_versions (
    user_id text NOT NULL,
    version integer NOT NULL CHECK (version > 0),
    text text NOT NULL CHECK (octet_length(text) <= 8192),
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, version)
);

-- The owner instructions version an attempt's brief carries, pinned before its first brief is sent
-- so a resend renders the same text. No row: not pinned yet. 0: none were set.
CREATE TABLE IF NOT EXISTS owner_instruction_pins (
    attempt_id text PRIMARY KEY REFERENCES task_attempts (id) ON DELETE CASCADE,
    version integer NOT NULL CHECK (version >= 0)
);

-- +goose Down
DROP TABLE IF EXISTS owner_instruction_pins;
DROP TABLE IF EXISTS owner_instruction_versions;
