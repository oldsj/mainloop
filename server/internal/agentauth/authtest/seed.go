// Package authtest seeds agents for tests of the MCP server and its callers, with Actor JWTs signed
// by a test key.
package authtest

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/oldsj/mainloop/server/internal/db/dbq"
	"github.com/oldsj/mainloop/server/internal/db/dbstate"
)

// Env is the database agents are seeded into.
type Env struct {
	Pool *pgxpool.Pool
}

// NewEnv seeds into pool.
func NewEnv(pool *pgxpool.Pool) *Env {
	return &Env{Pool: pool}
}

// Agent describes an agent to seed.
type Agent struct {
	Role   dbstate.BindingRole
	Grant  dbstate.MCPGrantKind
	Status dbstate.SessionStatus // default active
	User   string                // default "owner"
	// Archived archives the session after seeding.
	Archived bool
	// Parent is the parent session id of a task agent.
	Parent string
	// AgentNamespace and AgentName pin the binding's kagent Agent.
	AgentNamespace, AgentName string
}

// Seeded is a seeded agent with its bearer.
type Seeded struct {
	SessionID string
	UserID    string
	// KagentSessionID is the binding's kagent Session, the one Token's Actor runs.
	KagentSessionID string
	// Token is a valid Actor JWT for the binding's kagent Session.
	Token string
}

// Seed creates a session and a binding with a kagent Session, and signs an Actor JWT for it.
func (e *Env) Seed(t testing.TB, a Agent) Seeded {
	t.Helper()
	ctx := context.Background()
	if a.Status == "" {
		a.Status = dbstate.SessionActive
	}
	if a.User == "" {
		a.User = "owner"
	}
	q := dbq.New(e.Pool)
	id := uuid.NewString()
	if _, err := q.CreateSession(ctx, dbq.CreateSessionParams{
		ID: id, UserID: a.User, Title: "t", Description: "d", Prompt: "p", BaseBranch: "main",
	}); err != nil {
		t.Fatalf("seed session: %v", err)
	}
	var parent *string
	if a.Parent != "" {
		parent = &a.Parent
	}
	if _, err := q.CreateAgentBinding(ctx, dbq.CreateAgentBindingParams{
		SessionID: id, Kind: "claude", Role: a.Role, MCPGrantKind: a.Grant, ParentSessionID: parent,
	}); err != nil {
		t.Fatalf("seed binding: %v", err)
	}
	ksid := uuid.NewString()
	if _, err := e.Pool.Exec(ctx, `UPDATE agent_bindings SET kagent_session_id = $2 WHERE session_id = $1`, id, ksid); err != nil {
		t.Fatalf("seed kagent session: %v", err)
	}
	if a.AgentName != "" {
		if _, err := e.Pool.Exec(ctx, `UPDATE agent_bindings SET kagent_agent_namespace = $2, kagent_agent_name = $3 WHERE session_id = $1`,
			id, a.AgentNamespace, a.AgentName); err != nil {
			t.Fatalf("seed agent: %v", err)
		}
	}
	out := Seeded{SessionID: id, UserID: a.User, KagentSessionID: ksid, Token: ActorToken(ksid)}
	if _, err := e.Pool.Exec(ctx, `UPDATE sessions SET status = $2 WHERE id = $1`, id, string(a.Status)); err != nil {
		t.Fatalf("seed status: %v", err)
	}
	if a.Archived {
		if _, err := q.ArchiveSession(ctx, id); err != nil {
			t.Fatalf("seed archive: %v", err)
		}
	}
	return out
}
