package onboarding_test

import (
	"context"
	"strings"
	"testing"

	"github.com/oldsj/mainloop/server/internal/github"
	"github.com/oldsj/mainloop/server/internal/onboarding"
)

// fakeFiles serves a repository's files; a path it lacks is github.ErrNotFound.
type fakeFiles struct {
	files map[string]string
	err   error
}

func (f fakeFiles) ReadFile(_ context.Context, _ github.Repo, path string) ([]byte, error) {
	if f.err != nil {
		return nil, f.err
	}
	if body, ok := f.files[path]; ok {
		return []byte(body), nil
	}
	return nil, github.ErrNotFound
}

const devcontainerPath = ".devcontainer/devcontainer.json"

// declare gives the applier and the proposal service a repository whose devcontainer.json names
// the registry's image.
func (a *applyEnv) declare(body string, def string) {
	r := onboarding.Resolver{Files: fakeFiles{files: map[string]string{devcontainerPath: body}}, Allowlist: []string{"ghcr.io"}, DefaultImage: def}
	a.svc.Environments, a.applier.Resolver = r, r
}

func (a *applyEnv) bare() onboarding.Spec {
	return onboarding.Spec{Repository: "oldsj/piano", Why: "Piano needs onboarding."}
}

func (a *applyEnv) selected(t *testing.T, projectID string) string {
	t.Helper()
	var repo string
	err := a.db.Pool.QueryRow(context.Background(), `SELECT v.repository FROM project_environment_selections s
		JOIN environment_versions v ON v.id = s.version_id WHERE s.project_id = $1`, projectID).Scan(&repo)
	if err != nil {
		return ""
	}
	return repo
}

// Given a repository that declares its environment in devcontainer.json, when main proposes it
// with no image, then the card names the declared image, and approving selects it and applies the
// checks mode the declaration asks for.
func TestProposalWithoutAnImageUsesTheRepositorysDevcontainer(t *testing.T) {
	a := newApplyEnv(t)
	a.declare(`{
	  // built by the repository's CI
	  "image": "ghcr.io/oldsj/base:latest",
	  "customizations": {"mainloop": {"image": "`+a.image.Reference()+`", "verification_mode": "hybrid"}},
	}`, "")

	p := a.propose(t, "req-1", a.bare())

	if p.Facts.Environment == nil || p.Facts.Environment.Source != onboarding.EnvDevcontainer || p.Facts.Environment.Image != a.image.Reference() ||
		p.Facts.Environment.Digest == "" {
		t.Fatalf("facts = %+v", p.Facts.Environment)
	}
	card := a.items(t)[0].QueueItem.Content
	if !strings.Contains(card, "declared by the repository in .devcontainer/devcontainer.json") || strings.Contains(card, "NONE") {
		t.Fatalf("card = %s", card)
	}

	a.answer(t, p, onboarding.AnswerApprove)
	a.run(t)

	state, projectID, lastError := a.state(t, p.ID)
	if state != onboarding.StateApplied || projectID == nil || lastError != nil {
		t.Fatalf("state = %s project %v error %v", state, projectID, lastError)
	}
	if got := a.selected(t, *projectID); got != "oldsj/opencozy-env" {
		t.Fatalf("selected = %q", got)
	}
	if mode := a.str(t, `SELECT verification_mode FROM projects WHERE id = $1`, *projectID); mode != "hybrid" {
		t.Errorf("checks mode = %q, want the declaration's", mode)
	}
	if n := a.count(t, `SELECT count(*) FROM attention_items WHERE source_id LIKE 'project_environment_%'`); n != 0 {
		t.Errorf("a project with an environment asked the owner (%d)", n)
	}
}

// Given a repository with no usable declaration and an operator default, then the default is the
// environment, and the card says so.
func TestProposalWithoutADeclarationUsesTheOperatorDefault(t *testing.T) {
	a := newApplyEnv(t)
	a.declare(`{"image": "ghcr.io/oldsj/base:latest"}`, a.image.Reference())

	p := a.propose(t, "req-1", a.bare())

	if e := p.Facts.Environment; e == nil || e.Source != onboarding.EnvDefault || e.Image != a.image.Reference() {
		t.Fatalf("facts = %+v", e)
	}
	if card := a.items(t)[0].QueueItem.Content; !strings.Contains(card, "the operator's default image") || !strings.Contains(card, "mutable tag") {
		t.Fatalf("card = %s", card)
	}
	a.answer(t, p, onboarding.AnswerApprove)
	a.run(t)
	_, projectID, _ := a.state(t, p.ID)
	if projectID == nil || a.selected(t, *projectID) != "oldsj/opencozy-env" {
		t.Fatalf("project %v selected %q", projectID, "")
	}
}

// Given nothing names an environment, then the card says NONE, approving still imports the
// project, and the owner gets one Needs-you item to pick one: never a project whose first
// delegation fails with nobody told.
func TestProposalWithNoEnvironmentAsksTheOwner(t *testing.T) {
	a := newApplyEnv(t)
	a.declare(`{"name": "piano"}`, "")

	p := a.propose(t, "req-1", a.bare())

	if e := p.Facts.Environment; e == nil || e.Source != onboarding.EnvNone {
		t.Fatalf("facts = %+v", e)
	}
	it := a.items(t)[0]
	if !strings.Contains(it.QueueItem.Content, "Environment: NONE found") || !strings.Contains(it.Needed, "No environment was found for it.") {
		t.Fatalf("card = %s / %s", it.Needed, it.QueueItem.Content)
	}

	a.answer(t, p, onboarding.AnswerApprove)
	a.run(t)

	state, projectID, _ := a.state(t, p.ID)
	if state != onboarding.StateApplied || projectID == nil {
		t.Fatalf("state = %s project %v", state, projectID)
	}
	if a.selected(t, *projectID) != "" {
		t.Fatal("an environment was selected")
	}
	if title := a.str(t, `SELECT title FROM attention_items WHERE source_id = $1`, "project_environment_"+*projectID); title != "Pick an environment for oldsj/piano" {
		t.Fatalf("Needs-you title = %q", title)
	}
}

// A GitHub failure reading the file is a note, not a failure: the default or the owner's question
// follows.
func TestProposalSurvivesAnUnreadableDevcontainer(t *testing.T) {
	a := newApplyEnv(t)
	r := onboarding.Resolver{Files: fakeFiles{err: github.ErrUnavailable}, Allowlist: []string{"ghcr.io"}}
	a.svc.Environments, a.applier.Resolver = r, r

	p := a.propose(t, "req-1", a.bare())

	if e := p.Facts.Environment; e == nil || e.Source != onboarding.EnvNone || !strings.Contains(strings.Join(e.Notes, ";"), "could not be read") {
		t.Fatalf("facts = %+v", e)
	}
}

// A project that already has an environment keeps it: the declaration is read only for projects
// with none.
func TestAnExistingEnvironmentIsKept(t *testing.T) {
	a := newApplyEnv(t)
	first := a.propose(t, "req-1", a.spec())
	a.answer(t, first, onboarding.AnswerApprove)
	a.run(t)
	_, projectID, _ := a.state(t, first.ID)
	a.declare(`{"customizations": {"mainloop": {"image": "ghcr.io/oldsj/other@sha256:`+strings.Repeat("c", 64)+`"}}}`, "")

	again := a.bare()
	again.Repository = "oldsj/opencozy-next"
	p := a.propose(t, "req-2", again)
	if e := p.Facts.Environment; e == nil || e.Source != onboarding.EnvSelected {
		t.Fatalf("facts = %+v", e)
	}
	a.answer(t, p, onboarding.AnswerApprove)
	a.run(t)

	if got := a.selected(t, *projectID); got != "oldsj/opencozy-env" {
		t.Fatalf("selected = %q, want the existing one", got)
	}
}

func (a *applyEnv) str(t *testing.T, query string, args ...any) string {
	t.Helper()
	var s string
	if err := a.db.Pool.QueryRow(context.Background(), query, args...).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}
