package ownerinstructions

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/oldsj/mainloop/server/internal/api"
	"github.com/oldsj/mainloop/server/internal/apierr"
)

// InstructionsAPI serves /owner/instructions: the owner's own, read and written by the owner only.
type InstructionsAPI struct {
	Pool    *pgxpool.Pool
	OwnerID string
}

func (a *InstructionsAPI) svc() *Service { return &Service{Pool: a.Pool, OwnerID: a.OwnerID} }

func toAPI(in Instructions) api.OwnerInstructions {
	return api.OwnerInstructions{Version: in.Version, Text: in.Text, MaxBytes: MaxBytes, UpdatedAt: in.UpdatedAt}
}

// GetOwnerInstructions implements api.StrictServerInterface.
func (a *InstructionsAPI) GetOwnerInstructions(ctx context.Context, _ api.GetOwnerInstructionsRequestObject) (api.GetOwnerInstructionsResponseObject, error) {
	in, err := a.svc().Instructions(ctx)
	if err != nil {
		return nil, err
	}
	return api.GetOwnerInstructions200JSONResponse(toAPI(in)), nil
}

// UpdateOwnerInstructions implements api.StrictServerInterface: versioned like project
// instructions, so a save made from a stale read is refused rather than lost.
func (a *InstructionsAPI) UpdateOwnerInstructions(ctx context.Context, r api.UpdateOwnerInstructionsRequestObject) (api.UpdateOwnerInstructionsResponseObject, error) {
	if r.Body.ExpectedVersion < 0 {
		return nil, apierr.Invalid("expected_version must not be negative")
	}
	in, err := a.svc().Set(ctx, r.Body.Text, r.Body.ExpectedVersion)
	switch {
	case errors.Is(err, ErrVersionConflict):
		return nil, apierr.Conflict("Owner instructions changed since they were read")
	case errors.Is(err, ErrTooLarge):
		return nil, apierr.Invalid("Owner instructions are longer than 8192 bytes")
	case errors.Is(err, ErrInvalidText):
		return nil, apierr.Invalid("Owner instructions must be UTF-8 text without NUL")
	case errors.Is(err, ErrSecret):
		return nil, apierr.Invalid("Owner instructions look like they hold a secret; every agent reads them, so leave credentials out")
	case err != nil:
		return nil, err
	}
	return api.UpdateOwnerInstructions200JSONResponse(toAPI(in)), nil
}
