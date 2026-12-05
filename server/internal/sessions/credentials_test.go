package sessions_test

import (
	"context"
	"testing"

	"github.com/oldsj/mainloop/server/internal/agentauth/authtest"
	"github.com/oldsj/mainloop/server/internal/db/dbq"
	"github.com/oldsj/mainloop/server/internal/db/dbstate"
)

// withCredentials is the credential store over a fake cluster. The service issues nothing; a
// test issues a git credential itself to see the service revoke it.
func (e *env) withCredentials() *authtest.Env {
	e.t.Helper()
	return authtest.NewEnv(e.pool)
}

func (e *env) credentialRows(sessionID string) []dbq.Credential {
	e.t.Helper()
	rows, err := dbq.New(e.pool).ListCredentialsByBinding(context.Background(), sessionID)
	if err != nil {
		e.t.Fatal(err)
	}
	return rows
}

// grantNative makes a native session's binding a workspace agent and publishes a credential for it.
func (e *env) grantNative(a *authtest.Env, id string) dbq.Credential {
	e.t.Helper()
	ctx := context.Background()
	if _, err := dbq.New(e.pool).SetBindingGrant(ctx, dbq.SetBindingGrantParams{SessionID: id, MCPGrantKind: dbstate.GrantWorkspace}); err != nil {
		e.t.Fatal(err)
	}
	if _, err := a.Creds.Issue(ctx, id, dbstate.CredentialGitRead); err != nil {
		e.t.Fatal(err)
	}
	return e.credentialRows(id)[0]
}

// Agents reach MCP with their kagent Actor JWT, so no create carries an MCP credential, and none
// carries a dotfiles url (its download was authorized by that credential).
func TestCreatesCarryNoMCPCredentialOrDotfilesURL(t *testing.T) {
	e := newEnv(t)
	e.withProviders()
	e.withCredentials()
	e.run()
	e.waitState(e.send("hello"), dbstate.DeliveryCompleted)
	m, err := e.svc.EnsureMain(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if row := e.bindingRow(); row.MCPGrantKind != dbstate.GrantCoordination {
		t.Errorf("main grant = %q, want coordination", row.MCPGrantKind)
	}
	id := e.newSession("first")
	e.waitState(e.firstDelivery(id), dbstate.DeliveryCompleted)
	reqs := e.srv.CreateRequests()
	if len(reqs) != 2 {
		t.Fatalf("create requests = %v", reqs)
	}
	for _, r := range reqs {
		if len(r.GetCredentials()) != 0 || r.GetDotfiles() != nil {
			t.Errorf("create request carries credentials %v, dotfiles %v", r.GetCredentials(), r.GetDotfiles())
		}
	}
	for _, sid := range []string{m.SessionID, id} {
		if rows := e.credentialRows(sid); len(rows) != 0 {
			t.Errorf("credential rows of %s = %+v", sid, rows)
		}
	}
}

func TestCancelRevokesTheSessionsCredentialWithTheStatusChange(t *testing.T) {
	e := newEnv(t)
	e.withProviders()
	a := e.withCredentials()
	id := e.newSession("first")
	cred := e.grantNative(a, id)
	if _, err := e.svc.Cancel(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if got, _ := dbq.New(e.pool).GetCredential(context.Background(), cred.ID); got.State != dbstate.CredentialRevoked {
		t.Fatalf("credential is %s after Cancel", got.State)
	}
}

func TestArchiveRevokesTheSessionsCredentialWithTheArchive(t *testing.T) {
	e := newEnv(t)
	e.withProviders()
	a := e.withCredentials()
	ctx := context.Background()
	id := e.newSession("first")
	cred := e.grantNative(a, id)
	// A finished session that something else ended without revoking.
	if _, err := e.pool.Exec(ctx, `UPDATE sessions SET status='completed' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Archive(ctx, id); err != nil {
		t.Fatal(err)
	}
	if got, _ := dbq.New(e.pool).GetCredential(ctx, cred.ID); got.State != dbstate.CredentialRevoked {
		t.Fatalf("credential is %s after Archive", got.State)
	}
}

// An archive that is refused (the session is still live) leaves the credential alone.
func TestRefusedArchiveKeepsTheCredential(t *testing.T) {
	e := newEnv(t)
	e.withProviders()
	a := e.withCredentials()
	ctx := context.Background()
	id := e.newSession("first")
	cred := e.grantNative(a, id)
	if err := e.svc.Archive(ctx, id); err == nil {
		t.Fatal("archiving a live session succeeded")
	}
	if got, _ := dbq.New(e.pool).GetCredential(ctx, cred.ID); got.State != dbstate.CredentialPublished {
		t.Fatalf("credential is %s after a refused Archive", got.State)
	}
}
