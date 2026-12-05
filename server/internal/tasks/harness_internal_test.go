package tasks

import (
	"strings"
	"testing"

	"github.com/oldsj/mainloop/server/internal/config"
	"github.com/oldsj/mainloop/server/internal/db/dbstate"
)

// A code attempt in a project with a Harness runs on the Harness's Agent for its provider, its
// overflow Agent on an overflow slot; coordination attempts and projects without a Harness keep
// the profile's own Agents, and a Harness that cannot serve the provider fails instead of falling
// back.
func TestAgentOfFollowsTheProjectHarness(t *testing.T) {
	ref := func(name string) config.AgentRef { return config.AgentRef{Namespace: "kagent", Name: name} }
	prof := config.ProviderProfile{ID: "claude", Agents: map[string]config.AgentRef{
		"agent": ref("claude-workspace"), config.AgentOverflowRole: ref("claude-workspace-overflow"),
		"supervisor": ref("claude-workspace"), "child": ref("claude-subscription"),
	}}
	harnesses := config.WorkspaceHarnesses{
		{Name: "mainloop-dev", Agents: map[string]map[string]config.AgentRef{"claude": {
			"agent": ref("claude-workspace-mainloop-dev"), config.AgentOverflowRole: ref("claude-workspace-mainloop-dev-overflow"),
		}}},
		{Name: "codex-only", Agents: map[string]map[string]config.AgentRef{"codex": {"agent": ref("codex-workspace-x")}}},
	}
	child := attemptShape{role: dbstate.AttemptChild, depth: 2}
	for name, c := range map[string]struct {
		shape   attemptShape
		mode    dbstate.TaskMode
		tier    string
		harness string
		want    string
	}{
		"code, no harness":           {child, dbstate.TaskModeCode, "", "", "claude-workspace"},
		"code, overflow, no harness": {child, dbstate.TaskModeCode, tierOverflow, "", "claude-workspace-overflow"},
		"code, harness":              {child, dbstate.TaskModeCode, "", "mainloop-dev", "claude-workspace-mainloop-dev"},
		"code, overflow, harness":    {child, dbstate.TaskModeCode, tierOverflow, "mainloop-dev", "claude-workspace-mainloop-dev-overflow"},
		"coordination child":         {child, dbstate.TaskModeCoordination, "", "mainloop-dev", "claude-subscription"},
	} {
		got, err := agentOf(prof, c.shape, c.mode, c.tier, harnesses, c.harness)
		if err != nil || got != ref(c.want) {
			t.Errorf("%s: %+v, %v; want %s", name, got, err, c.want)
		}
	}
	for harness, want := range map[string]string{"codex-only": "no Agent for provider", "gone": "not declared"} {
		if _, err := agentOf(prof, child, dbstate.TaskModeCode, "", harnesses, harness); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", harness, err, want)
		}
	}
}
