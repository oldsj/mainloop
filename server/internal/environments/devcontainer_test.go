package environments

import (
	"strings"
	"testing"
)

const digest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestParseDevcontainerReadsTheMainloopImageFirst(t *testing.T) {
	data := []byte(`{
	  // the toolchain the repository's CI builds
	  "name": "piano", /* block */
	  "image": "ghcr.io/o/base@` + digest + `",
	  "customizations": {"mainloop": {"image": "ghcr.io/o/piano-env@` + digest + `", "architecture": "arm64", "verification_mode": "hybrid",},},
	}`)
	d, err := ParseDevcontainer(data, []string{"ghcr.io"})
	if err != nil {
		t.Fatal(err)
	}
	if d.Image != "ghcr.io/o/piano-env@"+digest || d.Architecture != "arm64" || d.VerificationMode != "hybrid" || len(d.Notes) != 0 {
		t.Fatalf("declaration = %+v", d)
	}
}

func TestParseDevcontainerFallsBackToTheTopLevelDigestImage(t *testing.T) {
	d, err := ParseDevcontainer([]byte(`{"image": "ghcr.io/o/env@`+digest+`"}`), []string{"ghcr.io"})
	if err != nil || d.Image != "ghcr.io/o/env@"+digest || d.Architecture != "amd64" {
		t.Fatalf("declaration = %+v, %v", d, err)
	}
}

func TestParseDevcontainerNotesWhatItDoesNotUse(t *testing.T) {
	// A tag, a registry off the allowlist and a build are noted, and no image is chosen.
	data := []byte(`{"image": "ghcr.io/o/env:latest", "features": {"ghcr.io/devcontainers/features/go:1": {}}, "postCreateCommand": "make setup",
	  "customizations": {"mainloop": {"image": "docker.io/o/env@` + digest + `"}}}`)
	d, err := ParseDevcontainer(data, []string{"ghcr.io"})
	if err != nil {
		t.Fatal(err)
	}
	if d.Image != "" {
		t.Fatalf("image = %q, want none", d.Image)
	}
	notes := strings.Join(d.Notes, "\n")
	for _, want := range []string{"is not allowlisted", "mutable tag", "features, postCreateCommand declare a build"} {
		if !strings.Contains(notes, want) {
			t.Errorf("notes lack %q:\n%s", want, notes)
		}
	}
}

func TestParseDevcontainerRefusesWhatItCannotRead(t *testing.T) {
	for name, in := range map[string]string{
		"not json":     `{"image": `,
		"bad arch":     `{"customizations":{"mainloop":{"architecture":"riscv"}}}`,
		"bad checking": `{"customizations":{"mainloop":{"verification_mode":"never"}}}`,
	} {
		if _, err := ParseDevcontainer([]byte(in), []string{"ghcr.io"}); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	// A // inside a string is not a comment.
	d, err := ParseDevcontainer([]byte(`{"name": "a//b", "image": "ghcr.io/o/env@`+digest+`"}`), []string{"ghcr.io"})
	if err != nil || d.Image == "" {
		t.Fatalf("declaration = %+v, %v", d, err)
	}
}
