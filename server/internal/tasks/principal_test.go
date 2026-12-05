package tasks_test

import (
	"context"

	"github.com/google/uuid"

	"github.com/oldsj/mainloop/server/internal/db/dbstate"
	"github.com/oldsj/mainloop/server/internal/tasks"
)

// mainPrincipal is the main thread acting on tasks.
func (r *rig) mainPrincipal() tasks.Principal {
	r.t.Helper()
	m, err := r.svc.Sessions.EnsureMain(context.Background())
	if err != nil {
		r.t.Fatal(err)
	}
	p, err := r.svc.Resolve(context.Background(), tasks.Principal{OwnerID: owner, Role: dbstate.RoleMain, BindingID: m.SessionID})
	if err != nil {
		r.t.Fatal(err)
	}
	return p
}

// runningTurn gives the session a turn that kagent is running (delivered, with a task).
func (r *rig) runningTurn(sessionID string) {
	r.t.Helper()
	r.drainTurns()
	r.openTurn(sessionID, uuid.NewString())
	r.exec(`UPDATE deliveries SET state = 'delivered', task_id = gen_random_uuid() WHERE session_id = $1 AND state = 'recorded'`, sessionID)
}

// drainTurns ends every open and queued turn.
func (r *rig) drainTurns() {
	r.t.Helper()
	for range 10 {
		r.finishTurns()
		if r.count(`SELECT count(*) FROM deliveries WHERE state IN ('queued', 'recorded', 'sending', 'delivered')`) == 0 {
			return
		}
	}
	r.t.Fatal("turns did not drain")
}
