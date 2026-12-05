package workspaces

import (
	"testing"

	"github.com/oldsj/mainloop/server/internal/agentauth"
	"github.com/oldsj/mainloop/server/internal/agentauth/authtest"
	"github.com/oldsj/mainloop/server/internal/api"
	"github.com/oldsj/mainloop/server/internal/db/dbq"
	"github.com/oldsj/mainloop/server/internal/db/dbstate"
	"github.com/oldsj/mainloop/server/internal/kagent"
	"github.com/oldsj/mainloop/server/internal/kagent/kagenttest"
)

func (h *harness) withCredentials() *authtest.Env {
	h.t.Helper()
	a := authtest.NewEnv(h.svc.Pool)
	h.svc.Credentials = a.Creds
	return a
}

func (h *harness) credentialRows(id string) []dbq.Credential {
	h.t.Helper()
	rows, err := h.dq.ListCredentialsByBinding(bg, id)
	if err != nil {
		h.t.Fatal(err)
	}
	return rows
}

// The agent reaches MCP with its kagent Actor JWT: the create carries no MCP credential (kagent
// refuses one beside the Actor JWT), and none is issued.
func TestAWorkspaceSessionCarriesNoMCPCredential(t *testing.T) {
	h := newHarness(t, nil)
	h.withCredentials()
	w := h.running()

	reqs := h.fake.CreateRequests()
	if len(reqs) != 1 || len(reqs[0].GetCredentials()) != 0 || reqs[0].GetDotfiles() != nil {
		t.Fatalf("create requests = %v", reqs)
	}
	if rows := h.credentialRows(w.WorkspaceId); len(rows) != 0 {
		t.Errorf("credential rows = %+v", rows)
	}
	b, err := h.dq.GetAgentBinding(bg, w.WorkspaceId)
	if err != nil || b.Role != dbstate.RoleAgent || b.MCPGrantKind != dbstate.GrantWorkspace {
		t.Errorf("binding = %+v, %v", b, err)
	}
}

func TestAWorkspaceStillCreatesWithoutAKubernetesStore(t *testing.T) {
	h := newHarness(t, nil)
	h.svc.Credentials = agentauth.NewCredentials(h.svc.Pool, agentauth.Unconfigured{}, authtest.Key, "mainloop", nil)
	w := h.running()
	if reqs := h.fake.CreateRequests(); len(reqs) != 1 || len(reqs[0].GetCredentials()) != 0 {
		t.Fatalf("create requests = %v", reqs)
	}
	if rows := h.credentialRows(w.WorkspaceId); len(rows) != 0 {
		t.Errorf("credential rows = %+v", rows)
	}
}

func TestDeletingAWorkspaceRevokesItsCredentialWithThePurge(t *testing.T) {
	h := newHarness(t, nil)
	a := h.withCredentials()
	h.run()
	w := h.running()
	if _, err := a.Creds.Issue(bg, w.WorkspaceId, dbstate.CredentialGitRead); err != nil {
		t.Fatal(err)
	}
	if err := h.svc.Delete(bg, w.WorkspaceId); err != nil {
		t.Fatal(err)
	}
	if h.workspaceCount() != 0 {
		t.Fatal("rows kept")
	}
	rows := h.credentialRows(w.WorkspaceId)
	if len(rows) != 1 || rows[0].State != dbstate.CredentialRevoked {
		t.Fatalf("credential rows after the purge = %+v", rows)
	}
}

// The create that dropRejected removes had already published a credential; it goes with the rows.
func TestDropRejectedRevokesTheCredential(t *testing.T) {
	h := newHarness(t, slow)
	a := h.withCredentials()
	h.fake.FailNext(kagent.ProcCreateSession, kagenttest.Fault{Drop: true})
	stop := h.run()
	w, err := h.create(api.CreateWorkspaceRequest{})
	if err != nil {
		t.Fatal(err)
	}
	stop()
	if _, err := a.Creds.Issue(bg, w.WorkspaceId, dbstate.CredentialGitRead); err != nil {
		t.Fatal(err)
	}
	if rows := h.credentialRows(w.WorkspaceId); len(rows) != 1 || rows[0].State != dbstate.CredentialPublished {
		t.Fatalf("credential rows before the drop = %+v", rows)
	}
	h.exec(`UPDATE workspace_ops SET state = 'rejected', lease_owner = NULL, lease_until = NULL WHERE id = $1`, h.op(w.WorkspaceId, "create").ID)
	if err := h.svc.dropRejected(bg, w.WorkspaceId, h.op(w.WorkspaceId, "create")); err != nil {
		t.Fatal(err)
	}
	if h.workspaceCount() != 0 {
		t.Fatal("rows kept")
	}
	if rows := h.credentialRows(w.WorkspaceId); len(rows) != 1 || rows[0].State != dbstate.CredentialRevoked {
		t.Fatalf("credential rows after the drop = %+v", rows)
	}
}

func TestClassifyCredentialErrors(t *testing.T) {
	for name, tt := range map[string]struct {
		err  error
		perm bool
	}{
		"ended":   {agentauth.ErrBindingEnded, true},
		"pending": {agentauth.ErrCleanupPending, false},
		"revoked": {agentauth.ErrRevoked, false},
	} {
		t.Run(name, func(t *testing.T) {
			perm, reason := classify(tt.err)
			if perm != tt.perm || reason == "" {
				t.Fatalf("classify = %v, %q", perm, reason)
			}
		})
	}
}
