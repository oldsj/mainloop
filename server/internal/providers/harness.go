package providers

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/oldsj/mainloop/server/internal/api"
	"github.com/oldsj/mainloop/server/internal/apierr"
	"github.com/oldsj/mainloop/server/internal/config"
	"github.com/oldsj/mainloop/server/internal/db"
	"github.com/oldsj/mainloop/server/internal/db/dbq"
)

// ProjectHarness is the Harness a project's code workspaces run on, or "" for the provider
// profile's own workspace Agent.
func ProjectHarness(ctx context.Context, q *dbq.Queries, projectID string) (string, error) {
	h, err := q.GetProjectHarness(ctx, projectID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return h, err
}

// WorkspaceAgent is the Agent a code workspace of the profile runs on in a project with the given
// Harness: the Harness's Agent for the profile, or fallback (the profile's own Agent for the role)
// when the project has none. A Harness the operator no longer declares, or one with no Agent for
// the profile, is an error: a workspace never silently falls back to the standard Agent.
func WorkspaceAgent(harnesses config.WorkspaceHarnesses, harness, profile string, overflow bool, fallback config.AgentRef) (config.AgentRef, error) {
	if harness == "" {
		return fallback, nil
	}
	h, ok := harnesses.Find(harness)
	if !ok {
		return config.AgentRef{}, fmt.Errorf("the project's harness %q is not declared in WORKSPACE_HARNESSES", harness)
	}
	return h.Agent(profile, overflow)
}

// GetProjectHarness implements the contract operation.
func (a *ProvidersAPI) GetProjectHarness(ctx context.Context, req api.GetProjectHarnessRequestObject) (api.GetProjectHarnessResponseObject, error) {
	q := dbq.New(a.Pool)
	if err := a.requireOwnedProject(ctx, q, req.ProjectId); err != nil {
		if errors.Is(err, errProjectNotFound) {
			return nil, apierr.Reason(http.StatusNotFound, reasonProjectNotFound)
		}
		return nil, err
	}
	h, err := ProjectHarness(ctx, q, req.ProjectId)
	if err != nil {
		return nil, err
	}
	return api.GetProjectHarness200JSONResponse(a.harnessView(h)), nil
}

// SelectProjectHarness implements the contract operation. The name must be one the operator
// declared; null clears the selection. Workspaces already made keep the Agent they were made on.
func (a *ProvidersAPI) SelectProjectHarness(ctx context.Context, req api.SelectProjectHarnessRequestObject) (api.SelectProjectHarnessResponseObject, error) {
	name := ""
	if req.Body.Harness != nil {
		name = *req.Body.Harness
		if _, ok := a.Harnesses.Find(name); !ok {
			declared := strings.Join(a.Harnesses.Names(), ", ")
			if declared == "" {
				declared = "none"
			}
			return nil, apierr.New(http.StatusUnprocessableEntity,
				fmt.Sprintf("unknown_harness: %q is not a declared Harness (declared: %s)", name, declared))
		}
	}
	err := db.InTx(ctx, a.Pool, func(tx pgx.Tx) error {
		q := dbq.New(tx)
		if err := a.requireOwnedProject(ctx, q, req.ProjectId); err != nil {
			return err
		}
		if name == "" {
			return q.ClearProjectHarness(ctx, req.ProjectId)
		}
		return q.SetProjectHarness(ctx, dbq.SetProjectHarnessParams{ProjectID: req.ProjectId, Harness: name})
	})
	switch {
	case errors.Is(err, errProjectNotFound):
		return nil, apierr.Reason(http.StatusNotFound, reasonProjectNotFound)
	case err != nil:
		return nil, err
	}
	return api.SelectProjectHarness200JSONResponse(a.harnessView(name)), nil
}

func (a *ProvidersAPI) harnessView(name string) api.ProjectHarness {
	var h *string
	if name != "" {
		h = &name
	}
	return api.ProjectHarness{Harness: h, Harnesses: a.Harnesses.Names()}
}
