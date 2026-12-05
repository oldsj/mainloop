package projects

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"

	"github.com/jackc/pgx/v5"

	"github.com/oldsj/mainloop/server/internal/api"
	"github.com/oldsj/mainloop/server/internal/apierr"
	"github.com/oldsj/mainloop/server/internal/db/dbq"
)

// maxPreviewPorts bounds a project's preview ports.
const maxPreviewPorts = 16

var portNameRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// ValidatePorts checks preview ports are well formed and unique by name and number. Workspaces
// check their own dev.ports with it too.
func ValidatePorts(ports []api.WorkspacePort) error {
	names, numbers := map[string]bool{}, map[int]bool{}
	for _, p := range ports {
		if !portNameRE.MatchString(p.Name) || p.Number < 1 || p.Number > 65535 {
			return fmt.Errorf("workspace port %q is not valid", p.Name)
		}
		if names[p.Name] || numbers[p.Number] {
			return fmt.Errorf("workspace port names and numbers must be unique")
		}
		names[p.Name], numbers[p.Number] = true, true
	}
	return nil
}

// PreviewPorts decodes a project's stored preview ports. A row the migration's check admitted
// always decodes; an error means the column was written outside this package.
func PreviewPorts(p dbq.Project) ([]api.WorkspacePort, error) {
	ports := []api.WorkspacePort{}
	if len(p.PreviewPorts) == 0 {
		return ports, nil
	}
	if err := json.Unmarshal(p.PreviewPorts, &ports); err != nil {
		return nil, fmt.Errorf("project %s preview ports: %w", p.ID, err)
	}
	return ports, nil
}

// GetPreviewPorts returns the preview ports of the project's workspaces.
func (s *Service) GetPreviewPorts(ctx context.Context, id string) (api.ProjectPreviewPorts, error) {
	p, err := s.Get(ctx, id)
	if err != nil {
		return api.ProjectPreviewPorts{}, err
	}
	ports, err := PreviewPorts(p)
	return api.ProjectPreviewPorts{Ports: ports}, err
}

// SetPreviewPorts replaces the project's preview ports. Workspaces created afterwards copy them;
// existing ones keep theirs.
func (s *Service) SetPreviewPorts(ctx context.Context, id string, in api.ProjectPreviewPorts) (api.ProjectPreviewPorts, error) {
	ports := in.Ports
	if ports == nil {
		ports = []api.WorkspacePort{}
	}
	if len(ports) > maxPreviewPorts || ValidatePorts(ports) != nil {
		return api.ProjectPreviewPorts{}, ErrInvalidPreviewPorts
	}
	portJSON, err := json.Marshal(ports)
	if err != nil {
		return api.ProjectPreviewPorts{}, err
	}
	p, err := dbq.New(s.Pool).SetOwnedProjectPreviewPorts(ctx, dbq.SetOwnedProjectPreviewPortsParams{
		ID: id, UserID: s.OwnerID, PreviewPorts: portJSON,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return api.ProjectPreviewPorts{}, ErrNotFound
	}
	if err != nil {
		return api.ProjectPreviewPorts{}, fmt.Errorf("set preview ports: %w", err)
	}
	stored, err := PreviewPorts(p)
	return api.ProjectPreviewPorts{Ports: stored}, err
}

// GetProjectPreviewPorts implements api.StrictServerInterface.
func (a *ProjectsAPI) GetProjectPreviewPorts(ctx context.Context, r api.GetProjectPreviewPortsRequestObject) (api.GetProjectPreviewPortsResponseObject, error) {
	ports, err := a.Svc.GetPreviewPorts(ctx, r.ProjectId)
	if errors.Is(err, ErrNotFound) {
		return nil, apierr.NotFound("Project not found")
	}
	if err != nil {
		return nil, err
	}
	return api.GetProjectPreviewPorts200JSONResponse(ports), nil
}

// UpdateProjectPreviewPorts implements api.StrictServerInterface: owner-only, Mainloop-side
// configuration, never read from the project's own repository.
func (a *ProjectsAPI) UpdateProjectPreviewPorts(ctx context.Context, r api.UpdateProjectPreviewPortsRequestObject) (api.UpdateProjectPreviewPortsResponseObject, error) {
	ports, err := a.Svc.SetPreviewPorts(ctx, r.ProjectId, *r.Body)
	switch {
	case errors.Is(err, ErrNotFound):
		return nil, apierr.NotFound("Project not found")
	case errors.Is(err, ErrInvalidPreviewPorts):
		return nil, apierr.Invalid("Preview ports are at most 16, each named [a-z][a-z0-9-]{0,31} with a number from 1 to 65535, unique by name and number")
	case err != nil:
		return nil, err
	}
	return api.UpdateProjectPreviewPorts200JSONResponse(ports), nil
}
