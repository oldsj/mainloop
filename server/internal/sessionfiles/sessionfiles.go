// Package sessionfiles holds the rules and storage of chat files: a file the owner attaches to a
// message for the agent, and a file the agent shares with the owner through share_file.
// Both live in message_files; images pasted into the main chat stay in message_images.
package sessionfiles

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/oldsj/mainloop/server/internal/api"
	"github.com/oldsj/mainloop/server/internal/db"
	"github.com/oldsj/mainloop/server/internal/db/dbq"
	"github.com/oldsj/mainloop/server/internal/events"
)

// Limits. MaxBytes is the decoded size of one file; the JSON body that carries it, base64 and
// envelope included, is capped separately (see UploadBodyBytes).
const (
	MaxBytes = 10 << 20
	// MaxPerMessage bounds how many files one message carries.
	MaxPerMessage = 5
	// MaxUnclaimed and MaxUnclaimedBytes bound a session's uploads that no message has claimed yet.
	MaxUnclaimed      = 10
	MaxUnclaimedBytes = 50 << 20
	// MaxShareBytes bounds one share_file call: the agent writes the content into the tool call, so a
	// larger file costs more of its context than is useful.
	MaxShareBytes = 1 << 20
	// MaxShared and MaxSharedBytes bound what one session's agent has shared in all.
	MaxShared      = 50
	MaxSharedBytes = 100 << 20
	// MaxNameRunes bounds a file name.
	MaxNameRunes = 200
	// InlineTextBytes is the largest text file put into the message text itself. A larger text file
	// and any PDF are sent as an A2A file part.
	InlineTextBytes = 64 << 10
	// UploadBodyBytes is the request body cap of the upload route: MaxBytes as base64 (4/3) plus the
	// JSON envelope.
	UploadBodyBytes = MaxBytes/3*4 + 4096
)

// The directions of a file, as stored and as the contract's MessageFile.direction.
const (
	ToAgent = "to_agent"
	ToOwner = "to_owner"
)

// Errors the callers map to the contract's statuses.
var (
	// ErrInvalid is a file or request the rules refuse.
	ErrInvalid = errors.New("invalid")
	// ErrNotFound is a session that is not the owner's.
	ErrNotFound = errors.New("not found")
	// ErrConflict is a replayed request id that names different content.
	ErrConflict = errors.New("conflict")
)

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

var mediaTypes = map[string]bool{
	"application/pdf": true, "text/plain": true, "text/csv": true, "text/markdown": true, "application/json": true,
}

// AllowedMediaType reports whether mediaType is one a chat file may have.
func AllowedMediaType(mediaType string) bool { return mediaTypes[mediaType] }

// IsText reports whether a file of this type is text the agent can read as it is.
func IsText(mediaType string) bool { return mediaType != "application/pdf" && mediaTypes[mediaType] }

// CleanName trims a file name and refuses one that is empty, too long, a path, or holds control
// characters. A name is shown and sent to the agent as is, so it must not look like a path or
// carry a line break.
func CleanName(name string) (string, error) {
	name = strings.TrimSpace(name)
	switch {
	case name == "" || name == "." || name == "..":
		return "", invalid("the file needs a name")
	case utf8.RuneCountInString(name) > MaxNameRunes:
		return "", invalid("the file name is too long")
	case !utf8.ValidString(name):
		return "", invalid("the file name is not valid text")
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f || r == '/' || r == '\\' {
			return "", invalid("the file name must not hold a path separator or control character")
		}
	}
	return name, nil
}

// Check validates one file's name, type and size and returns the cleaned name. max is the
// largest size allowed, MaxBytes for an upload.
func Check(name, mediaType string, size, max int) (string, error) {
	name, err := CleanName(name)
	if err != nil {
		return "", err
	}
	switch {
	case !AllowedMediaType(mediaType):
		return "", invalid("unsupported file type: use PDF, plain text, CSV, Markdown or JSON")
	case size == 0:
		return "", invalid("the file is empty")
	case size > max:
		return "", invalid("the file is too large (at most %d MiB)", max>>20)
	}
	return name, nil
}

// Ref is a stored file, without its bytes.
type Ref struct {
	ID        string
	Name      string
	MediaType string
	SizeBytes int
}

// Upload stores an owner's file for a later send to claim. The session must be the owner's.
func Upload(ctx context.Context, pool *pgxpool.Pool, ownerID, sessionID, name, mediaType string, data []byte) (Ref, error) {
	name, err := Check(name, mediaType, len(data), MaxBytes)
	if err != nil {
		return Ref{}, err
	}
	ref := Ref{ID: uuid.NewString(), Name: name, MediaType: mediaType, SizeBytes: len(data)}
	err = db.InTx(ctx, pool, func(tx pgx.Tx) error {
		if err := ownedSession(ctx, dbq.New(tx), ownerID, sessionID); err != nil {
			return err
		}
		// Uploads to one session are serialised, so the usage count below is the one this insert adds to.
		if err := db.XactLock(ctx, tx, "mainloop:upload-file:"+sessionID); err != nil {
			return err
		}
		q := dbq.New(tx)
		if err := q.DeleteStaleUnclaimedFiles(ctx, sessionID); err != nil {
			return err
		}
		use, err := q.UnclaimedFileUsage(ctx, sessionID)
		if err != nil {
			return err
		}
		if use.Files >= MaxUnclaimed || use.Bytes+int64(len(data)) > MaxUnclaimedBytes {
			return invalid("too many files are waiting to be sent; send a message with them, or wait a day")
		}
		return q.InsertMessageFile(ctx, dbq.InsertMessageFileParams{
			ID: ref.ID, SessionID: sessionID, Direction: ToAgent, Name: name, MediaType: mediaType,
			Data: data, SizeBytes: int32(len(data)), //nolint:gosec // bounded by MaxBytes above
		})
	})
	if err != nil {
		return Ref{}, err
	}
	return ref, nil
}

func ownedSession(ctx context.Context, q *dbq.Queries, ownerID, sessionID string) error {
	s, err := q.GetSession(ctx, sessionID)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && s.UserID != ownerID) {
		return ErrNotFound
	}
	return err
}

// Shared is the outcome of one share_file call.
type Shared struct {
	Ref
	MessageID string
	// Replayed is true when the request id had already stored this file.
	Replayed bool
}

// shareNS derives the ids of a share from its session and request id, so a retry finds what it
// stored before.
var shareNS = uuid.MustParse("5b0c7e1e-3f1c-4f58-9a4e-2a9a6c1d7b10")

// Share stores a file an agent shares with its owner, with the assistant message that shows it, and
// publishes a session:message event so an open page re-reads. It is idempotent per request id: a
// retry with the same content returns the first result, and one with other content is ErrConflict.
func Share(ctx context.Context, pool *pgxpool.Pool, ownerID, sessionID, requestID, name, mediaType string, data []byte) (Shared, error) {
	name, err := Check(name, mediaType, len(data), MaxShareBytes)
	if err != nil {
		return Shared{}, err
	}
	fileID := uuid.NewSHA1(shareNS, []byte(sessionID+"/"+requestID+"/file")).String()
	messageID := uuid.NewSHA1(shareNS, []byte(sessionID+"/"+requestID+"/message")).String()
	out := Shared{
		Ref:       Ref{ID: fileID, Name: name, MediaType: mediaType, SizeBytes: len(data)},
		MessageID: messageID,
	}
	err = events.InTxPublish(ctx, pool, func(tx pgx.Tx) ([]events.Draft, error) {
		q := dbq.New(tx)
		if err := ownedSession(ctx, q, ownerID, sessionID); err != nil {
			return nil, err
		}
		if err := db.XactLock(ctx, tx, "mainloop:share-file:"+sessionID); err != nil {
			return nil, err
		}
		prior, err := q.GetMessageFileMeta(ctx, fileID)
		switch {
		case err == nil:
			if prior.Name != name || prior.MediaType != mediaType || int(prior.SizeBytes) != len(data) {
				return nil, fmt.Errorf("%w: request_id was already used for another file", ErrConflict)
			}
			out.Replayed = true
			return nil, nil
		case !errors.Is(err, pgx.ErrNoRows):
			return nil, err
		}
		use, err := q.SharedFileUsage(ctx, sessionID)
		if err != nil {
			return nil, err
		}
		if use.Files >= MaxShared || use.Bytes+int64(len(data)) > MaxSharedBytes {
			return nil, invalid("this session has shared as many files as it may")
		}
		if _, err := q.InsertSessionMessage(ctx, dbq.InsertSessionMessageParams{
			ID: messageID, SessionID: sessionID, Role: string(api.MessageRoleAssistant), Content: "Shared a file.",
		}); err != nil {
			return nil, fmt.Errorf("record shared file message: %w", err)
		}
		if err := q.InsertMessageFile(ctx, dbq.InsertMessageFileParams{
			ID: fileID, SessionID: sessionID, MessageID: &messageID, Direction: ToOwner, Name: name,
			MediaType: mediaType, Data: data, SizeBytes: int32(len(data)), //nolint:gosec // bounded by MaxShareBytes above
		}); err != nil {
			return nil, err
		}
		return []events.Draft{{
			UserID: ownerID, Type: events.TypeSessionMessage,
			Payload: api.EventSessionMessage{
				SessionId: sessionID, MessageId: messageID, Role: api.EventSessionMessageRoleAssistant,
			},
		}}, nil
	})
	if err != nil {
		return Shared{}, err
	}
	return out, nil
}
