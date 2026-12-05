package mcpserver_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/oldsj/mainloop/server/internal/agentauth/authtest"
	"github.com/oldsj/mainloop/server/internal/db/dbstate"
	"github.com/oldsj/mainloop/server/internal/devloop"
	"github.com/oldsj/mainloop/server/internal/mcpserver"
)

// TestDevLoopToolsAreHiddenWithTheFlagOff proves the behavior that fails without the change: an
// operator who has not set MAINLOOP_DEVLOOP_ENABLED=true gets no devloop tools in discovery, and
// a call to one answers that the tool does not exist, never reaching the handler.
func TestDevLoopToolsAreHiddenWithTheFlagOff(t *testing.T) {
	h := buildHarness(t, true, true, func(srv *mcpserver.Server, pool *pgxpool.Pool) {
		srv.DevLease = &devloop.LeaseService{Pool: pool}
		srv.DevOps = &devloop.OperationsService{Pool: pool}
		// Policy.DevLoop left false: the flag is off.
	})
	a := seedDevloopAgent(t, h)

	names := h.list(t, ordinary, a.Token)
	for _, tool := range []string{"dev_lease_acquire", "dev_lease_release", "dev_sync", "dev_status"} {
		if slices.Contains(names, tool) {
			t.Errorf("tools/list with the flag off includes %s", tool)
		}
	}

	_, r := h.call(ordinary, a.Token, "dev_lease_acquire", map[string]any{})
	if r.Error == nil {
		t.Fatalf("dev_lease_acquire with the flag off = %+v, want a tool-not-found error", r)
	}
}

// TestDevLoopToolsRefuseAnotherProject proves the behavior that fails without the change: a task
// agent bound to a project with no staging target configured is refused even though the flag is on
// and its role and grant would otherwise qualify.
func TestDevLoopToolsRefuseAnotherProject(t *testing.T) {
	h := newDevloopHarness(t)
	ctx := context.Background()
	if _, err := h.env.Pool.Exec(ctx, `INSERT INTO projects (id, user_id, owner, name, full_name, html_url, default_branch)
		VALUES ('other-p', 'owner', 'someone', 'else', 'someone/else', 'https://x', 'main') ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	a := h.env.Seed(t, authtest.Agent{Role: dbstate.RoleAgent, Grant: dbstate.GrantWorkspace})
	if _, err := h.env.Pool.Exec(ctx, `UPDATE sessions SET project_id = 'other-p' WHERE id = $1`, a.SessionID); err != nil {
		t.Fatal(err)
	}

	// Still listed (the flag is on; the staging target is a handler-level check), but every call is refused.
	if names := h.list(t, ordinary, a.Token); !slices.Contains(names, "dev_lease_acquire") {
		t.Fatalf("tools/list = %v, want dev_lease_acquire listed (visibility does not vary by project)", names)
	}
	_, r := h.call(ordinary, a.Token, "dev_lease_acquire", map[string]any{})
	if !r.Result.IsError || r.text() != "[forbidden] this project has no staging target configured" {
		t.Fatalf("dev_lease_acquire for another project = error %v, %q, want the forbidden refusal", r.Result.IsError, r.text())
	}

	// A session with no project at all is refused the same way.
	b := h.env.Seed(t, authtest.Agent{Role: dbstate.RoleAgent, Grant: dbstate.GrantWorkspace})
	_, r2 := h.call(ordinary, b.Token, "dev_sync", map[string]any{"commit_sha": prTip})
	if !r2.Result.IsError || r2.text() != "[forbidden] this session has no project" {
		t.Fatalf("dev_sync with no project = error %v, %q, want the no-project refusal", r2.Result.IsError, r2.text())
	}
}

// TestDevSyncRequiresTheLease proves the behavior that fails without the change: dev_sync from a
// session that never acquired the lease is refused before any operation row is written.
func TestDevSyncRequiresTheLease(t *testing.T) {
	h := newDevloopHarness(t)
	a := seedDevloopAgent(t, h)

	_, r := h.call(ordinary, a.Token, "dev_sync", map[string]any{"commit_sha": prTip})
	if !r.Result.IsError || r.text() != "[lease_required] acquire the staging-target lease with dev_lease_acquire first" {
		t.Fatalf("dev_sync without the lease = error %v, %q, want the lease_required refusal", r.Result.IsError, r.text())
	}
	var n int
	if err := h.env.Pool.QueryRow(context.Background(), `SELECT count(*) FROM devloop_operations`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("devloop_operations rows = %d, %v, want none", n, err)
	}
}

// TestDevSyncDescriptionTellsAgentsWhenToUseItAndWhatItProves proves the description an agent reads
// puts dev_sync before open_pull_request and says success means healthy and smoke-passing.
func TestDevSyncDescriptionTellsAgentsWhenToUseItAndWhatItProves(t *testing.T) {
	c, err := mcpserver.BuildContract()
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range c.Tools {
		if tool.Name != "dev_sync" {
			continue
		}
		if !strings.HasPrefix(tool.Description, "Use after pushing and before open_pull_request.") {
			t.Errorf("dev_sync description = %q, want it to start with when to use it", tool.Description)
		}
		if !strings.Contains(tool.Description, "Succeeds only when the target is healthy and the smoke passes") {
			t.Errorf("dev_sync description = %q, want it to say what success proves", tool.Description)
		}
		return
	}
	t.Fatal("dev_sync is not in the contract")
}

func newDevloopHarness(t *testing.T) *harness {
	t.Helper()
	return buildHarness(t, true, true, func(srv *mcpserver.Server, pool *pgxpool.Pool) {
		srv.Policy.DevLoop = true
		srv.DevLease = &devloop.LeaseService{Pool: pool}
		srv.DevOps = &devloop.OperationsService{Pool: pool}
		srv.DevTargets = &devloop.TargetService{Pool: pool}
	})
}

// seedDevloopAgent seeds a workspace agent bound to a project with a staging target configured
// (the devloop tools' handler-level check, replacing the old hardcoded oldsj/mainloop check).
func seedDevloopAgent(t *testing.T, h *harness) authtest.Seeded {
	t.Helper()
	ctx := context.Background()
	if _, err := h.env.Pool.Exec(ctx, `INSERT INTO projects (id, user_id, owner, name, full_name, html_url, default_branch)
		VALUES ('devloop-p', 'owner', 'oldsj', 'mainloop', 'oldsj/mainloop', 'https://x', 'main') ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	if _, err := (&devloop.TargetService{Pool: h.env.Pool}).Set(ctx, "devloop-p", devloop.Target{
		Kind: devloop.TargetNamespace, Namespace: "mainloop-dev",
		Workload: "app=mainloop-backend", CommandContainer: "backend",
		SyncPaths: []devloop.SyncPath{{Selector: "app=mainloop-backend", Container: "backend", Prefix: "server", Dest: "/src"}},
	}); err != nil {
		t.Fatal(err)
	}
	a := h.env.Seed(t, authtest.Agent{Role: dbstate.RoleAgent, Grant: dbstate.GrantWorkspace})
	if _, err := h.env.Pool.Exec(ctx, `UPDATE sessions SET project_id = 'devloop-p' WHERE id = $1`, a.SessionID); err != nil {
		t.Fatal(err)
	}
	return a
}
