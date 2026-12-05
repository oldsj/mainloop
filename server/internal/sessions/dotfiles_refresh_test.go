package sessions_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	"github.com/oldsj/mainloop/server/internal/api"
	"github.com/oldsj/mainloop/server/internal/db/dbq"
	"github.com/oldsj/mainloop/server/internal/db/dbstate"
	"github.com/oldsj/mainloop/server/internal/dotfiles"
	"github.com/oldsj/mainloop/server/internal/dotfiles/dotfilestest"
	"github.com/oldsj/mainloop/server/internal/kagent"
	"github.com/oldsj/mainloop/server/internal/kagent/kagenttest"
	"github.com/oldsj/mainloop/server/internal/sessions"
	kagentapi "github.com/oldsj/mainloop/server/third_party/kagentproto/kagent/api/v1"
)

// Fictional: the source's next commit and its export.
// mcpOrigin is the origin of a refresh's bundle url.
const mcpOrigin = "http://mainloop-mcp.test.svc.cluster.local"

var (
	nextBundle = []byte("fictional dotfiles bundle, next commit")
	nextCommit = strings.Repeat("e", 40)
)

// refreshEnv is a running main thread created with the pinner's dotfiles, its session id and its
// native Session's id. ready says whether the source had a bundle when it was created.
func refreshEnv(t *testing.T, ready bool) (*env, *dotfilestest.Pinner, string, string) {
	t.Helper()
	e := newEnv(t)
	e.withCredentials()
	e.svc.MCPOrigin = mcpOrigin
	pins := &dotfilestest.Pinner{Pool: e.pool, Ready: ready}
	e.svc.Dotfiles = pins
	e.run()
	e.waitState(e.send("hello"), dbstate.DeliveryCompleted)
	m, err := e.svc.EnsureMain(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	b, err := dbq.New(e.pool).GetOwnedSessionBinding(context.Background(), dbq.GetOwnedSessionBindingParams{ID: m.SessionID, UserID: owner})
	if err != nil || b.KagentSessionID == nil {
		t.Fatalf("binding = %+v, %v", b, err)
	}
	return e, pins, m.SessionID, *b.KagentSessionID
}

func (e *env) dotfilesInfo(sessionID string) api.SessionDotfilesInfo {
	e.t.Helper()
	resp, err := e.API().GetSessionDotfiles(context.Background(), api.GetSessionDotfilesRequestObject{SessionId: sessionID})
	if err != nil {
		e.t.Fatal(err)
	}
	return api.SessionDotfilesInfo(resp.(api.GetSessionDotfiles200JSONResponse))
}

func (e *env) refreshDotfiles(sessionID, requestID string) (api.SessionDotfilesRefresh, error) {
	e.t.Helper()
	resp, err := e.API().RefreshSessionDotfiles(context.Background(), api.RefreshSessionDotfilesRequestObject{
		SessionId: sessionID, Body: &api.SessionDotfilesRefreshRequest{RequestId: uuid.MustParse(requestID)},
	})
	if err != nil {
		return api.SessionDotfilesRefresh{}, err
	}
	return api.SessionDotfilesRefresh(resp.(api.RefreshSessionDotfiles200JSONResponse)), nil
}

func kagenttestFault(code connect.Code) kagenttest.Fault { return kagenttest.Fault{GRPC: &code} }

func nextDotfiles() *kagentapi.Dotfiles {
	d := dotfilestest.DigestOf(nextBundle)
	return &kagentapi.Dotfiles{
		Url: mcpOrigin + dotfiles.BundlePath + d, Digest: d,
		Repository: dotfilestest.Repository, Commit: nextCommit, Path: dotfilestest.Path,
	}
}

// A running native Session holds no credential for Mainloop's origin any more (agents reach MCP with
// the kagent Actor JWT), so kagent refuses the bundle url a refresh offers, and the refresh fails as
// not deliverable. The dotfiles delivery is being redesigned; until then no refresh applies.
func TestARefreshIsNotDeliverableWithoutAnMCPCredential(t *testing.T) {
	e, pins, id, ksid := refreshEnv(t, true)
	pins.Advance(nextBundle, nextCommit)
	r, err := e.refreshDotfiles(id, uuid.NewString())
	if err != nil || r.State != api.SessionDotfilesRefreshStateFailed || r.Reason != sessions.RefreshNotDeliverable {
		t.Fatalf("refresh = %+v, %v", r, err)
	}
	if sess, _ := e.srv.Session(ksid); sess.GetDotfiles() != nil {
		t.Fatalf("kagent holds %v", sess.GetDotfiles())
	}
}

// A refresh that cannot apply fails with its reason and leaves what the session holds alone.
func TestARefreshThatCannotApplyFailsWithItsReason(t *testing.T) {
	t.Run("no bundle", func(t *testing.T) {
		e, pins, id, _ := refreshEnv(t, true)
		pins.Ready = false
		r, err := e.refreshDotfiles(id, uuid.NewString())
		if err != nil || r.State != api.SessionDotfilesRefreshStateFailed || r.Reason != api.SessionDotfilesRefreshReasonNoBundle ||
			r.Dotfiles == nil || r.Dotfiles.Status != api.SessionDotfilesStatusNone {
			t.Fatalf("refresh = %+v, %v", r, err)
		}
		if info := e.dotfilesInfo(id); *info.Current.Commit != dotfilestest.Commit || len(e.srv.DotfileUpdates()) != 0 {
			t.Fatalf("after: %+v", info)
		}
	})
	t.Run("no credential to download it", func(t *testing.T) {
		e, pins, id, _ := refreshEnv(t, true)
		pins.Advance(nextBundle, nextCommit)
		e.svc.MCPOrigin = ""
		r, err := e.refreshDotfiles(id, uuid.NewString())
		if err != nil || r.State != api.SessionDotfilesRefreshStateFailed || r.Reason != api.SessionDotfilesRefreshReasonNotDeliverable {
			t.Fatalf("refresh = %+v, %v", r, err)
		}
	})
	t.Run("kagent refuses the url", func(t *testing.T) {
		e, pins, id, _ := refreshEnv(t, true)
		pins.Advance(nextBundle, nextCommit)
		e.svc.MCPOrigin = "http://elsewhere.test"
		r, err := e.refreshDotfiles(id, uuid.NewString())
		if err != nil || r.State != api.SessionDotfilesRefreshStateFailed || r.Reason != api.SessionDotfilesRefreshReasonNotDeliverable {
			t.Fatalf("refresh = %+v, %v", r, err)
		}
		if info := e.dotfilesInfo(id); !info.Behind || *info.Current.Commit != dotfilestest.Commit {
			t.Fatalf("after: %+v", info)
		}
	})
	t.Run("an older kagent", func(t *testing.T) {
		e, pins, id, _ := refreshEnv(t, true)
		pins.Advance(nextBundle, nextCommit)
		e.srv.FailNext(kagent.ProcUpdateSessionDotfiles, kagenttestFault(connect.CodeUnimplemented))
		r, err := e.refreshDotfiles(id, uuid.NewString())
		if err != nil || r.State != api.SessionDotfilesRefreshStateFailed || r.Reason != api.SessionDotfilesRefreshReasonUnsupported {
			t.Fatalf("refresh = %+v, %v", r, err)
		}
	})
	t.Run("the native session is gone", func(t *testing.T) {
		e, pins, id, ksid := refreshEnv(t, true)
		pins.Advance(nextBundle, nextCommit)
		if _, err := e.svc.Kagent.DeleteSession(context.Background(), ksid); err != nil {
			t.Fatal(err)
		}
		r, err := e.refreshDotfiles(id, uuid.NewString())
		if err != nil || r.State != api.SessionDotfilesRefreshStateFailed || r.Reason != api.SessionDotfilesRefreshReasonSessionGone {
			t.Fatalf("refresh = %+v, %v", r, err)
		}
	})
}

// A refresh applies only to a session with a running native Session that is not a workspace's.
func TestARefreshNeedsARunningNativeSession(t *testing.T) {
	e := newEnv(t)
	e.withCredentials()
	e.svc.Dotfiles = &dotfilestest.Pinner{Pool: e.pool, Ready: true}
	m, err := e.svc.EnsureMain(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if info := e.dotfilesInfo(m.SessionID); info.Refreshable {
		t.Fatalf("refreshable before a native session: %+v", info)
	}
	_, err = e.svc.RefreshDotfiles(context.Background(), m.SessionID, uuid.NewString())
	if !errors.Is(err, sessions.ErrConflict) {
		t.Fatalf("refresh before a native session = %v", err)
	}
	if _, err := e.svc.RefreshDotfiles(context.Background(), "no-such-session", uuid.NewString()); !errors.Is(err, sessions.ErrNotFound) {
		t.Fatalf("refresh of a missing session = %v", err)
	}
	if _, err := e.svc.RefreshDotfiles(context.Background(), m.SessionID, "not-a-uuid"); !errors.Is(err, sessions.ErrInvalid) {
		t.Fatalf("refresh with a bad request id = %v", err)
	}
}
