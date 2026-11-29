package environments

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// DevcontainerPath is where a repository declares its development environment: the Dev Containers
// specification's own file, so a repository does not need a Mainloop-only format. Mainloop reads
// it from the default branch when a project is onboarded (docs/specs/environments.md).
const DevcontainerPath = ".devcontainer/devcontainer.json"

// Declaration is what a repository's devcontainer.json says about its Mainloop environment.
type Declaration struct {
	// Image is the digest-pinned image reference the environment uses; empty when the file names no
	// image Mainloop can use. customizations.mainloop.image wins over the top-level image.
	Image string
	// Architecture is amd64 or arm64; amd64 when the file does not say.
	Architecture string
	// VerificationMode is customizations.mainloop.verification_mode, when set.
	VerificationMode string
	// Notes say what in the file Mainloop did not use and why, for the owner's card.
	Notes []string
}

// verificationModes are the checks modes a declaration may name (api.VerificationMode).
var verificationModes = []string{"auto", "ci", "hybrid", "local"}

// ParseDevcontainer reads a devcontainer.json (JSON with comments and trailing commas). The image
// must be a digest reference on an allowlisted registry: a tag is mutable, so it is noted and not
// used. build, features and postCreateCommand describe a build Mainloop does not run, so they are
// noted too; the repository's CI builds the image and names its digest in customizations.mainloop.
func ParseDevcontainer(data []byte, allowlist []string) (Declaration, error) {
	var f struct {
		Image          string          `json:"image"`
		Build          json.RawMessage `json:"build"`
		Features       json.RawMessage `json:"features"`
		PostCreate     json.RawMessage `json:"postCreateCommand"`
		Customizations struct {
			Mainloop struct {
				Image            string `json:"image"`
				Architecture     string `json:"architecture"`
				VerificationMode string `json:"verification_mode"`
			} `json:"mainloop"`
		} `json:"customizations"`
	}
	if err := json.Unmarshal(stripJSONC(data), &f); err != nil {
		return Declaration{}, fmt.Errorf("%s is not valid JSON: %w", DevcontainerPath, err)
	}
	d := Declaration{Architecture: "amd64"}
	m := f.Customizations.Mainloop
	if a := strings.TrimSpace(m.Architecture); a != "" {
		if a != "amd64" && a != "arm64" {
			return Declaration{}, fmt.Errorf("customizations.mainloop.architecture must be amd64 or arm64")
		}
		d.Architecture = a
	}
	if v := strings.TrimSpace(m.VerificationMode); v != "" {
		if !slices.Contains(verificationModes, v) {
			return Declaration{}, fmt.Errorf("customizations.mainloop.verification_mode must be one of %s", strings.Join(verificationModes, ", "))
		}
		d.VerificationMode = v
	}
	for _, c := range []struct{ field, image string }{{"customizations.mainloop.image", m.Image}, {"image", f.Image}} {
		image := strings.TrimSpace(c.image)
		if image == "" || d.Image != "" {
			continue
		}
		if _, err := ParseReference(image, allowlist); err != nil {
			d.Notes = append(d.Notes, fmt.Sprintf("%s %q is not used: %s", c.field, image, err.Error()))
			continue
		}
		d.Image = image
	}
	declared := map[string]bool{"build": len(f.Build) > 0, "features": len(f.Features) > 0, "postCreateCommand": len(f.PostCreate) > 0}
	var unused []string
	for _, k := range []string{"build", "features", "postCreateCommand"} {
		if declared[k] {
			unused = append(unused, k)
		}
	}
	if len(unused) > 0 {
		d.Notes = append(d.Notes, strings.Join(unused, ", ")+" declare a build Mainloop does not run; the repository's CI builds the image and sets customizations.mainloop.image to its digest")
	}
	return d, nil
}

// stripJSONC removes // and /* */ comments and trailing commas, outside strings, so a
// devcontainer.json parses as JSON.
func stripJSONC(in []byte) []byte {
	out := make([]byte, 0, len(in))
	for i := 0; i < len(in); i++ {
		c := in[i]
		switch {
		case c == '"':
			j := i + 1
			for j < len(in) && in[j] != '"' {
				if in[j] == '\\' {
					j++
				}
				j++
			}
			end := min(j+1, len(in))
			out = append(out, in[i:end]...)
			i = end - 1
		case c == '/' && i+1 < len(in) && in[i+1] == '/':
			for i < len(in) && in[i] != '\n' {
				i++
			}
			out = append(out, '\n')
		case c == '/' && i+1 < len(in) && in[i+1] == '*':
			i += 2
			for i+1 < len(in) && !(in[i] == '*' && in[i+1] == '/') {
				i++
			}
			i++
		case c == ',':
			j := i + 1
			for j < len(in) && (in[j] == ' ' || in[j] == '\t' || in[j] == '\n' || in[j] == '\r') {
				j++
			}
			if j < len(in) && (in[j] == '}' || in[j] == ']') {
				continue
			}
			out = append(out, c)
		default:
			out = append(out, c)
		}
	}
	return out
}
