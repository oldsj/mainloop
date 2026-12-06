package main

import (
	"io"
	"log/slog"
	"testing"

	"github.com/oldsj/mainloop/server/internal/config"
	"github.com/oldsj/mainloop/server/internal/kagent"
	"github.com/oldsj/mainloop/server/internal/providers"
)

func testConfig(t *testing.T, extra map[string]string) *config.Config {
	t.Helper()
	env := map[string]string{"AGENT_TOKEN_KEY": "test-agent-token-key-0123456789ab"}
	for k, v := range extra {
		env[k] = v
	}
	cfg, err := config.Parse(env)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func TestTheMCPProcessCanSendButRunsNoLoops(t *testing.T) {
	cfg := testConfig(t, nil)
	reg, err := providers.NewRegistry(cfg.Kagent)
	if err != nil {
		t.Fatal(err)
	}
	kc, err := kagent.New(kagent.FromSettings(cfg.Kagent))
	if err != nil {
		t.Fatal(err)
	}
	svc := newMCPTasks(cfg, nil, reg, kc, quiet)
	// Follow-ups and supervisor sends need a sender and the liveness reader; the loops need
	// a workspace runtime, which only serve-api has.
	if svc.Sessions == nil || svc.Liveness == nil {
		t.Fatalf("sessions = %v, liveness = %v", svc.Sessions, svc.Liveness)
	}
	if svc.Workspaces != nil {
		t.Fatal("the MCP process has a workspace runtime and would run the task loops")
	}
}
