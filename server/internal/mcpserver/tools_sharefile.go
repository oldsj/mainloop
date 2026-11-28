package mcpserver

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/oldsj/mainloop/server/internal/agentauth"
	"github.com/oldsj/mainloop/server/internal/sessionfiles"
)

// shareFileTypes are the content types share_file accepts, the same set the owner may attach.
var shareFileTypes = []any{"application/pdf", "text/plain", "text/csv", "text/markdown", "application/json"}

// shareFileTools is share_file (docs/specs/chat.md "Files"). Every live agent holds it: the owner
// sees the file in the conversation of the session that shared it.
func (s *Server) shareFileTools() []Tool {
	return []Tool{{
		Name: agentauth.ToolShareFile,
		Description: "Share a file with the owner: it shows in this session's conversation with a download " +
			"link. Give the content inline, as text for a text, CSV, Markdown or JSON file, or base64 for " +
			"any file (a PDF is always base64), at most 1 MiB. Use a plain file name with no path. Reuse " +
			"request_id when retrying; a new request_id shares a new file. A session may share at most 50 files.",
		InputSchema: objectSchema(map[string]any{
			"request_id": stringSchema(1, 100),
			"name":       stringSchema(1, sessionfiles.MaxNameRunes),
			"media_type": map[string]any{"type": "string", "enum": shareFileTypes},
			"content":    map[string]any{"type": "string", "minLength": 1, "maxLength": sessionfiles.MaxShareBytes/3*4 + 8},
			"encoding": map[string]any{
				"type": "string", "enum": []any{"utf8", "base64"}, "default": "utf8",
				"description": "How content is written: as the file's own text, or as base64.",
			},
		}, "request_id", "name", "media_type", "content"),
		Handle: s.shareFile,
	}}
}

type shareFileRequest struct {
	RequestID string `json:"request_id"`
	Name      string `json:"name"`
	MediaType string `json:"media_type"`
	Content   string `json:"content"`
	Encoding  string `json:"encoding"`
}

func (s *Server) shareFile(ctx context.Context, a agentauth.Actor, raw json.RawMessage) (Result, error) {
	var in shareFileRequest
	if err := decode(raw, &in); err != nil {
		return Result{}, err
	}
	var err error
	if in.RequestID, err = text(in.RequestID, 1, 100); err != nil {
		return Result{}, err
	}
	if in.Content == "" || len(in.Content) > sessionfiles.MaxShareBytes/3*4+8 {
		return Result{}, errValidation
	}
	var data []byte
	switch in.Encoding {
	case "", "utf8":
		data = []byte(in.Content)
	case "base64":
		if data, err = base64.StdEncoding.DecodeString(in.Content); err != nil {
			return Result{}, failure("validation", "content is not valid base64")
		}
	default:
		return Result{}, errValidation
	}
	if !slices.Contains(shareFileTypes, any(in.MediaType)) {
		return Result{}, errValidation
	}
	if s.Pool == nil {
		return Result{}, failure("unavailable", "sharing files is not available")
	}
	// The agent's binding is its session, whose conversation the owner reads.
	shared, err := sessionfiles.Share(ctx, s.Pool, a.UserID, a.BindingID, in.RequestID, in.Name, in.MediaType, data)
	switch {
	case errors.Is(err, sessionfiles.ErrInvalid), errors.Is(err, sessionfiles.ErrConflict):
		return Result{}, failure("validation", trimErr(err))
	case errors.Is(err, sessionfiles.ErrNotFound):
		return Result{}, failure("unavailable", "this session cannot share files")
	case err != nil:
		return Result{}, err
	}
	return Result{
		Text: fmt.Sprintf("Shared %s (%d bytes) with the owner. It shows in this conversation as a download.",
			shared.Name, shared.SizeBytes),
		Structured: map[string]any{
			"file_id": shared.ID, "message_id": shared.MessageID, "name": shared.Name,
			"media_type": shared.MediaType, "size_bytes": shared.SizeBytes, "replayed": shared.Replayed,
		},
	}, nil
}

// trimErr is an error's text without the sentinel that classified it.
func trimErr(err error) string {
	for _, sentinel := range []error{sessionfiles.ErrInvalid, sessionfiles.ErrConflict} {
		if errors.Is(err, sentinel) {
			return err.Error()[len(sentinel.Error())+2:]
		}
	}
	return err.Error()
}
