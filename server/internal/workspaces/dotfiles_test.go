package workspaces

import (
	"testing"

	"github.com/oldsj/mainloop/server/internal/api"
	"github.com/oldsj/mainloop/server/internal/dotfiles/dotfilestest"
	"github.com/oldsj/mainloop/server/internal/kagent"
	"github.com/oldsj/mainloop/server/internal/kagent/kagenttest"
)

func TestAWorkspacePinsItsDotfilesBeforeItsCreate(t *testing.T) {
	h := newHarness(t, nil)
	pins := &dotfilestest.Pinner{Pool: h.svc.Pool, Creates: func() int { return len(h.fake.CreateRequests()) }}
	h.svc.Dotfiles = pins
	w := h.running()

	reqs := h.fake.CreateRequests()
	calls := pins.Calls()
	if len(reqs) != 1 || len(calls) == 0 {
		t.Fatalf("creates = %d, pins = %v", len(reqs), calls)
	}
	for _, c := range calls {
		if c.Session != w.WorkspaceId || c.Request != reqs[0].GetRequestId() {
			t.Errorf("pinned %+v, want workspace %s and request %s", c, w.WorkspaceId, reqs[0].GetRequestId())
		}
	}
	if calls[0].CreatesBefore != 0 {
		t.Errorf("the first pin ran after %d creates, want before any", calls[0].CreatesBefore)
	}
	if calls[0].MCPOrigin != "" || reqs[0].GetDotfiles() != nil {
		t.Errorf("a create without a credential pinned with origin %q and sent %v", calls[0].MCPOrigin, reqs[0].GetDotfiles())
	}
}

// A workspace create carries no MCP credential to authorize the bundle download, so even a ready pin
// sends no dotfiles; a delete that replays the create to find a Session it never saw sends the same,
// read back from the pin (the workspace's purge then removes it).
func TestAWorkspaceCreateAndItsReplaySendNoDotfiles(t *testing.T) {
	h := newHarness(t, slow)
	h.withCredentials()
	h.svc.Dotfiles = &dotfilestest.Pinner{Pool: h.svc.Pool, Ready: true}
	h.run()
	h.fake.FailNext(kagent.ProcCreateSession, kagenttest.Fault{Drop: true})
	w, err := h.create(api.CreateWorkspaceRequest{})
	if err != nil {
		t.Fatal(err)
	}
	h.svc.Config.Workspaces.OperationWait = 5e9
	if err := h.svc.Delete(bg, w.WorkspaceId); err != nil {
		t.Fatal(err)
	}
	// The first create was dropped before kagent saw it; what reached kagent is the replay.
	reqs := h.fake.CreateRequests()
	if len(reqs) == 0 {
		t.Fatal("the delete did not replay the create")
	}
	for _, r := range reqs {
		if r.GetDotfiles() != nil {
			t.Fatalf("a create sent %v, want none", r.GetDotfiles())
		}
	}
}
