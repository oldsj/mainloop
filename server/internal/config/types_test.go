package config_test

import (
	"strings"
	"testing"

	"github.com/oldsj/mainloop/server/internal/config"
)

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
