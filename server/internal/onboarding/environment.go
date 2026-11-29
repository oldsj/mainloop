package onboarding

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/oldsj/mainloop/server/internal/environments"
	"github.com/oldsj/mainloop/server/internal/github"
)

// FileReader reads one file of a repository's default branch.
type FileReader interface {
	ReadFile(ctx context.Context, repo github.Repo, path string) ([]byte, error)
}

// Where a project's environment comes from, in the order they are tried.
const (
	// EnvProposed is the image the proposer named.
	EnvProposed = "proposal"
	// EnvSelected is an environment the project already has.
	EnvSelected = "selected"
	// EnvDevcontainer is the repository's own declaration (environments.DevcontainerPath).
	EnvDevcontainer = "devcontainer"
	// EnvDefault is the operator's default image (ENVIRONMENT_DEFAULT_IMAGE).
	EnvDefault = "default"
	// EnvNone means nothing named one: the owner is asked.
	EnvNone = "none"
)

// EnvironmentChoice is the environment a project will get, and where it comes from.
type EnvironmentChoice struct {
	Source       string `json:"source"`
	Image        string `json:"image,omitempty"`
	Architecture string `json:"architecture,omitempty"`
	// VerificationMode is the checks mode the declaration asks for, when it does.
	VerificationMode string `json:"verification_mode,omitempty"`
	// Digest is the image's platform manifest digest, once the static check has passed.
	Digest string `json:"digest,omitempty"`
	// Notes say what was not used or could not be read.
	Notes []string `json:"notes,omitempty"`
}

// Resolver finds the environment a project should have when its proposal names none: the
// repository's devcontainer.json, else the operator's default image, else nothing.
type Resolver struct {
	// Files reads the repository's devcontainer.json; nil skips the repository.
	Files FileReader
	// Allowlist is the registries an image may come from.
	Allowlist []string
	// DefaultImage and DefaultArchitecture are the operator's fallback; no image means none.
	DefaultImage        string
	DefaultArchitecture string
}

// Resolve never fails: what could not be read becomes a note, and the answer is the next
// candidate, so a GitHub outage cannot stop an onboarding.
func (r Resolver) Resolve(ctx context.Context, repo github.Repo) EnvironmentChoice {
	var notes []string
	if r.Files != nil {
		data, err := r.Files.ReadFile(ctx, repo, environments.DevcontainerPath)
		switch {
		case errors.Is(err, github.ErrNotFound):
			notes = append(notes, environments.DevcontainerPath+" is not in the repository")
		case err != nil:
			notes = append(notes, fmt.Sprintf("%s could not be read: %v", environments.DevcontainerPath, err))
		default:
			d, perr := environments.ParseDevcontainer(data, r.Allowlist)
			notes = append(notes, d.Notes...)
			switch {
			case perr != nil:
				notes = append(notes, perr.Error())
			case d.Image != "":
				return EnvironmentChoice{
					Source: EnvDevcontainer, Image: d.Image, Architecture: d.Architecture,
					VerificationMode: d.VerificationMode, Notes: notes,
				}
			default:
				notes = append(notes, environments.DevcontainerPath+" names no digest-pinned image")
			}
		}
	}
	if r.DefaultImage != "" {
		arch := r.DefaultArchitecture
		if arch == "" {
			arch = "amd64"
		}
		return EnvironmentChoice{Source: EnvDefault, Image: r.DefaultImage, Architecture: arch, Notes: notes}
	}
	return EnvironmentChoice{Source: EnvNone, Notes: notes}
}

// describe is the card's line about the environment.
func (c EnvironmentChoice) describe() string {
	switch c.Source {
	case EnvSelected:
		return "Environment: unchanged (the project already has one)."
	case EnvDevcontainer, EnvDefault:
		from := "the operator's default image"
		if c.Source == EnvDevcontainer {
			from = "declared by the repository in " + environments.DevcontainerPath
		}
		line := fmt.Sprintf("Environment: %s, %s (%s", c.Image, from, c.Architecture)
		if c.Digest != "" {
			line += ", static check passed, platform manifest " + c.Digest
		}
		line += "). Approving selects it."
		return line + c.noteLines()
	case EnvNone:
		return "Environment: NONE found. The repository declares no usable image in " + environments.DevcontainerPath +
			" and there is no default, so code tasks will be refused until you pick one. " +
			"Approving imports the project and opens a Needs-you item to pick it." + c.noteLines()
	}
	return ""
}

func (c EnvironmentChoice) noteLines() string {
	if len(c.Notes) == 0 {
		return ""
	}
	return "\n  Notes: " + strings.Join(c.Notes, "; ")
}
