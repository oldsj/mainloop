package sessions_test

import (
	"context"
	"strings"
	"testing"

	"github.com/oldsj/mainloop/server/internal/db/dbstate"
)

// A task's kagent Session carries the task's context. When kagent no longer has it, the next
// message fails with that said, and no new, empty Session is made for it.
func TestATaskWhoseSessionIsGoneIsNotGivenANewOne(t *testing.T) {
	e := newEnv(t)
	e.withProviders()
	e.run()
	sid := e.taskSession()
	old := e.bindingKsid(sid)
	if _, err := e.other().DeleteSession(context.Background(), old); err != nil {
		t.Fatal(err)
	}
	creates := len(e.srv.CreateRequests())

	d := e.waitState(e.sendTo(sid, "and the staging cluster?"), dbstate.DeliveryFailed)
	if d.Detail == nil || !strings.Contains(*d.Detail, "context is lost; retry the task") {
		t.Fatalf("delivery detail = %v", d.Detail)
	}
	if got := e.bindingKsid(sid); got != old || len(e.srv.CreateRequests()) != creates {
		t.Fatalf("the task got a new Session: %q (was %q), creates %d (was %d)", got, old, len(e.srv.CreateRequests()), creates)
	}
}
