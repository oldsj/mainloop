package mcpserver

import (
	"strings"
	"testing"

	"github.com/oldsj/mainloop/server/internal/tasks"
)

func TestTaskFailureTellsTheAgentTheOwnerIsAskedForAMissingEnvironment(t *testing.T) {
	msg, ok := asToolError(taskFailure(&tasks.Error{Status: 409, Reason: tasks.ReasonEnvironmentRequired}))
	if !ok || !strings.HasPrefix(msg, "[409] project_environment_required") || !strings.Contains(msg, "asked the owner in Needs you to pick one") || !strings.Contains(msg, "do not report it as blocked") {
		t.Fatalf("message = %q", msg)
	}
}
