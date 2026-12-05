package workspaces

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/oldsj/mainloop/server/internal/api"
	"github.com/oldsj/mainloop/server/internal/github"
)

const testSHA = "0123456789abcdef0123456789abcdef01234567"

type fakeRefs struct {
	sha string
	err error
	got []string
}

func (f *fakeRefs) CommitSHA(_ context.Context, _ github.Repo, ref string) (string, error) {
	f.got = append(f.got, ref)
	return f.sha, f.err
}

// testEnvironment is the pinned environment a workspace row carries when its project has a selection.
const testEnvironment = `{"environment_id":"env","version_id":"v","image":"example.test/dev@sha256:abc","platform":"linux/amd64","policy_identity":"policy"}`

// selectEnvironment gives the harness project a validated environment, as the owner's selection does.
func selectEnvironment(h *harness) {
	h.t.Helper()
	h.exec(`INSERT INTO dev_environments (id, owner_id, name, source_kind) VALUES ('env', $1, 'dev', 'prebuilt_image')`, owner)
	h.exec(`INSERT INTO environment_versions (id, environment_id, registry, repository, index_digest, platform_manifest_digest, config_digest, declared_user, architecture,
	        validation_status, validator_version, provenance_kind)
	    VALUES ('v', 'env', 'example.test', 'dev', 'sha256:` + strings.Repeat("a", 64) + `', 'sha256:` + strings.Repeat("b", 64) + `', 'sha256:` + strings.Repeat("c", 64) + `',
	        '65532:65532', 'arm64', 'static_validated', 'oci-static-v2', 'operator')`)
	h.exec(`INSERT INTO project_environment_selections (project_id, environment_id, version_id, follow_default, revision)
	    SELECT id, 'env', 'v', false, 1 FROM projects`)
}

func TestCreateWithAnEnvironmentPinsTheCheckoutToACommit(t *testing.T) {
	h := newHarness(t, nil)
	refs := &fakeRefs{sha: testSHA}
	h.svc.Refs = refs
	// The project exists once a workspace has been made for it.
	if _, err := h.create(api.CreateWorkspaceRequest{Branch: ptr("first")}); err != nil {
		t.Fatal(err)
	}
	h.withGitProxies()
	selectEnvironment(h)

	w, err := h.create(api.CreateWorkspaceRequest{Branch: ptr("second")})
	if err != nil {
		t.Fatal(err)
	}
	r := h.row(w.WorkspaceId)
	if r.Ref != testSHA || len(refs.got) == 0 {
		t.Fatalf("ref = %q, asked for %v", r.Ref, refs.got)
	}

	refs.err, refs.sha = github.ErrNotFound, ""
	_, err = h.create(api.CreateWorkspaceRequest{Branch: ptr("third"), Ref: ptr("gone")})
	var inv *InvalidError
	if !errors.As(err, &inv) || !strings.Contains(inv.Error(), "checkout_ref_unavailable") {
		t.Fatalf("err = %v", err)
	}
}

func TestCreateRetryReusesTheStoredCommitAndAnOutageIsRetryable(t *testing.T) {
	h := newHarness(t, nil)
	refs := &fakeRefs{sha: testSHA}
	h.svc.Refs = refs
	if _, err := h.create(api.CreateWorkspaceRequest{Branch: ptr("first")}); err != nil {
		t.Fatal(err)
	}
	h.withGitProxies()
	selectEnvironment(h)
	id := newID()
	w, err := h.svc.CreateWithRequestID(bg, id, api.CreateWorkspaceRequest{Repo: ptr("oldsj/mainloop"), Branch: ptr("second")})
	if err != nil {
		t.Fatal(err)
	}
	asked := len(refs.got)
	// The remote ref has moved and GitHub is down, but a repeat of the same request finds the
	// workspace without planning again.
	refs.sha, refs.err = "", errors.New("github is down")
	again, err := h.svc.CreateWithRequestID(bg, id, api.CreateWorkspaceRequest{Repo: ptr("oldsj/mainloop"), Branch: ptr("second")})
	if err != nil || again.WorkspaceId != w.WorkspaceId || len(refs.got) != asked || h.row(w.WorkspaceId).Ref != testSHA {
		t.Fatalf("repeat: %v, workspace %s vs %s, asks %d vs %d", err, again.WorkspaceId, w.WorkspaceId, len(refs.got), asked)
	}
	// An outage on a new create is not a refusal of the ref.
	_, err = h.create(api.CreateWorkspaceRequest{Branch: ptr("third")})
	var inv *InvalidError
	if err == nil || errors.As(err, &inv) {
		t.Fatalf("outage err = %v", err)
	}
}

func TestCreateWithAnEnvironmentRefusesAnUnpinnableRef(t *testing.T) {
	h := newHarness(t, nil)
	if _, err := h.create(api.CreateWorkspaceRequest{Branch: ptr("first")}); err != nil {
		t.Fatal(err)
	}
	h.withGitProxies()
	selectEnvironment(h)
	n := h.workspaceCount()
	_, err := h.create(api.CreateWorkspaceRequest{Branch: ptr("second")})
	var inv *InvalidError
	if !errors.As(err, &inv) || !strings.Contains(inv.Error(), "checkout_ref_unavailable") || h.workspaceCount() != n {
		t.Fatalf("err = %v, workspaces %d -> %d", err, n, h.workspaceCount())
	}
	// An explicit commit needs no resolver.
	if _, err = h.create(api.CreateWorkspaceRequest{Branch: ptr("third"), Ref: ptr(testSHA)}); err != nil {
		t.Fatal(err)
	}
}
