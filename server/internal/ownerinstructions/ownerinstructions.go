// Package ownerinstructions holds the owner's standing instructions for every agent in every
// project (docs/specs/owner-instructions.md): what an owner-level AGENTS.md would say, owner-authored
// and versioned like a project's instructions, and rendered into every task brief and the main
// session's context. A project's instructions and memory, and the owner's memory, come after them.
package ownerinstructions

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/oldsj/mainloop/server/internal/db"
	"github.com/oldsj/mainloop/server/internal/db/dbq"
	"github.com/oldsj/mainloop/server/internal/secretscan"
)

// MaxBytes bounds the owner's instructions. They go into every brief next to a brief of up to
// 16 KiB and the project's instructions, so they stay at half that, as project instructions do.
// The migration holds the same bound.
const MaxBytes = 8192

// Typed failures the API layer maps to its own answers.
var (
	ErrVersionConflict = errors.New("ownerinstructions: instructions version changed")
	ErrTooLarge        = errors.New("ownerinstructions: instructions are too large")
	ErrInvalidText     = errors.New("ownerinstructions: instructions are not valid UTF-8 text")
	ErrSecret          = errors.New("ownerinstructions: instructions look like they hold a secret")
)

// Instructions is one version of the owner's instructions. Version 0 with empty text means none
// were ever set; UpdatedAt is nil then.
type Instructions struct {
	Version   int
	Text      string
	UpdatedAt *time.Time
}

// Service reads and writes the owner's instructions.
type Service struct {
	Pool    *pgxpool.Pool
	OwnerID string
}

// Instructions reads the owner's current instructions.
func (s *Service) Instructions(ctx context.Context) (Instructions, error) {
	return Current(ctx, dbq.New(s.Pool), s.OwnerID)
}

// Set replaces the owner's instructions if expected is still the current version. Each change is
// a new version, written under the owner's instructions lock; writing the current text again
// changes nothing and keeps the version. Empty text (after trimming) clears the instructions as a
// new version. Text that looks like it holds a credential is refused, since it would reach every
// agent.
func (s *Service) Set(ctx context.Context, text string, expected int) (Instructions, error) {
	text = strings.TrimSpace(text)
	if !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
		return Instructions{}, ErrInvalidText
	}
	if len(text) > MaxBytes {
		return Instructions{}, ErrTooLarge
	}
	if len(secretscan.Scan(text)) > 0 {
		return Instructions{}, ErrSecret
	}
	var out Instructions
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := db.XactLock(ctx, tx, "mainloop:owner-instructions:"+s.OwnerID); err != nil {
			return err
		}
		q := dbq.New(tx)
		cur, err := Current(ctx, q, s.OwnerID)
		if err != nil {
			return err
		}
		if cur.Version != expected {
			return ErrVersionConflict
		}
		if cur.Text == text {
			out = cur
			return nil
		}
		row, err := q.InsertOwnerInstructionVersion(ctx, dbq.InsertOwnerInstructionVersionParams{
			UserID: s.OwnerID, Version: int32(cur.Version + 1), Text: text, //nolint:gosec // versions stay far below 2^31
		})
		if err != nil {
			return err
		}
		out = fromRow(row)
		return nil
	})
	if err != nil {
		if errors.Is(err, ErrVersionConflict) {
			return Instructions{}, err
		}
		return Instructions{}, fmt.Errorf("set owner instructions: %w", err)
	}
	return out, nil
}

// Current reads the owner's current instructions.
func Current(ctx context.Context, q *dbq.Queries, owner string) (Instructions, error) {
	row, err := q.GetCurrentOwnerInstructions(ctx, owner)
	if errors.Is(err, pgx.ErrNoRows) {
		return Instructions{}, nil
	}
	if err != nil {
		return Instructions{}, fmt.Errorf("get owner instructions: %w", err)
	}
	return fromRow(row), nil
}

// ForAttempt returns the instructions an attempt's brief carries. The first call pins the owner's
// current version on the attempt; later calls, such as a resend of the brief, read that pinned
// version, so every send of one attempt's brief carries the same text.
func ForAttempt(ctx context.Context, q *dbq.Queries, attemptID, owner string) (Instructions, error) {
	cur, err := Current(ctx, q, owner)
	if err != nil {
		return Instructions{}, err
	}
	pinned, err := q.PinAttemptOwnerInstructions(ctx, dbq.PinAttemptOwnerInstructionsParams{
		AttemptID: attemptID, Version: int32(cur.Version), //nolint:gosec // versions stay far below 2^31
	})
	if err != nil {
		return Instructions{}, fmt.Errorf("pin owner instructions version: %w", err)
	}
	if int(pinned) == cur.Version {
		return cur, nil
	}
	if pinned == 0 {
		return Instructions{}, nil
	}
	row, err := q.GetOwnerInstructionVersion(ctx, dbq.GetOwnerInstructionVersionParams{UserID: owner, Version: pinned})
	if err != nil {
		return Instructions{}, fmt.Errorf("get pinned owner instructions: %w", err)
	}
	return fromRow(row), nil
}

// Section renders the instructions as the "## Owner instructions" section of a brief or of the
// main session's context, or "" when there are none. It comes first of the owner's and project's
// sections, so everything after it is more specific and wins.
func Section(in Instructions) string {
	if in.Version == 0 || in.Text == "" {
		return ""
	}
	return fmt.Sprintf("## Owner instructions (v%d)\n"+
		"The owner's standing instructions for every agent in every project. Follow them unless the assigned work, "+
		"the project's instructions or memory, or the owner memory below say otherwise.\n\n%s\n", in.Version, in.Text)
}

func fromRow(r dbq.OwnerInstructionVersion) Instructions {
	at := r.CreatedAt
	return Instructions{Version: int(r.Version), Text: r.Text, UpdatedAt: &at}
}
