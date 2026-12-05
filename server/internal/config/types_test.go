package config_test

import (
	"strings"
	"testing"

	"github.com/oldsj/mainloop/server/internal/config"
)

// MAINLOOP_LOCKED_AUTO_AGENTS lists Agents as name or namespace/name; anything else, or a repeat,
// stops the process instead of widening the declaration.
func TestLockedAutoAgents(t *testing.T) {
	base := map[string]string{"AGENT_TOKEN_KEY": "k", "FRONTEND_DOMAIN": "mainloop.test", "MAINLOOP_API_HOSTS": "api.test"}
	with := func(v string) map[string]string {
		m := map[string]string{"MAINLOOP_LOCKED_AUTO_AGENTS": v}
		for k, x := range base {
			m[k] = x
		}
		return m
	}
	cfg, err := config.Parse(with(" claude-main-dev, kagent/claude-supervisor-dev ,"))
	if err != nil {
		t.Fatal(err)
	}
	want := config.AgentRefs{{Name: "claude-main-dev"}, {Namespace: "kagent", Name: "claude-supervisor-dev"}}
	if len(cfg.Kagent.LockedAutoAgents) != 2 || cfg.Kagent.LockedAutoAgents[0] != want[0] || cfg.Kagent.LockedAutoAgents[1] != want[1] {
		t.Fatalf("agents = %+v", cfg.Kagent.LockedAutoAgents)
	}
	if cfg, err := config.Parse(base); err != nil || len(cfg.Kagent.LockedAutoAgents) != 0 {
		t.Fatalf("default = %+v, %v", cfg.Kagent.LockedAutoAgents, err)
	}
	for _, bad := range []string{"Claude", "a/b/c", "/x", "ns/", "a,a", "kagent/a,kagent/a", "has space"} {
		if _, err := config.Parse(with(bad)); err == nil || !strings.Contains(err.Error(), "MAINLOOP_LOCKED_AUTO_AGENTS") {
			t.Errorf("%q: err = %v", bad, err)
		}
	}
}

// WORKSPACE_HARNESSES names, per Harness and provider, the Agent a workspace runs on; an overflow
// slot takes the agent-overflow Agent only where the Harness declares one.
func TestWorkspaceHarnesses(t *testing.T) {
	cfg, err := config.Parse(map[string]string{"AGENT_TOKEN_KEY": "k", "WORKSPACE_HARNESSES": `[
		{"name": "mainloop-dev", "agents": {
			"claude": {"agent": {"namespace": "kagent", "name": "claude-workspace-mainloop-dev"},
			           "agent-overflow": {"namespace": "kagent", "name": "claude-workspace-mainloop-dev-overflow"}},
			"codex": {"agent": {"namespace": "kagent", "name": "codex-workspace-mainloop-dev"}}}},
		{"name": "opencozy-next-env", "agents": {
			"claude": {"agent": {"namespace": "kagent", "name": "claude-workspace-opencozy-next-env"}}}}]`})
	if err != nil {
		t.Fatal(err)
	}
	hs := cfg.Kagent.WorkspaceHarnesses
	if got := hs.Names(); len(got) != 2 || got[0] != "mainloop-dev" || got[1] != "opencozy-next-env" {
		t.Fatalf("names = %v", got)
	}
	h, ok := hs.Find("mainloop-dev")
	if !ok {
		t.Fatal("mainloop-dev not found")
	}
	for _, c := range []struct {
		profile  string
		overflow bool
		want     string
	}{
		{"claude", false, "claude-workspace-mainloop-dev"},
		{"claude", true, "claude-workspace-mainloop-dev-overflow"},
		{"codex", false, "codex-workspace-mainloop-dev"},
		{"codex", true, "codex-workspace-mainloop-dev"},
	} {
		ref, err := h.Agent(c.profile, c.overflow)
		if err != nil || ref.Namespace != "kagent" || ref.Name != c.want {
			t.Errorf("%s overflow=%v: %+v, %v", c.profile, c.overflow, ref, err)
		}
	}
	other, _ := hs.Find("opencozy-next-env")
	if _, err := other.Agent("codex", false); err == nil || !strings.Contains(err.Error(), "no Agent for provider") {
		t.Errorf("missing provider: %v", err)
	}
	if _, ok := hs.Find("nope"); ok {
		t.Error("found an undeclared harness")
	}
}
