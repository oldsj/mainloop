package environments

import (
	"fmt"

	"github.com/oldsj/mainloop/server/internal/api"
	"github.com/oldsj/mainloop/server/internal/attention"
)

// NeededItemPrefix starts the id of the Needs-you item that asks the owner to pick a project's
// environment; the rest is the project id.
const NeededItemPrefix = "project_environment_"

// NeededItem is the one Needs-you item that asks for a project's environment: a code task cannot
// start without one (project_environment_required), so every path that finds the project without
// one asks here instead of leaving the failure with whichever agent hit it. Opening it again
// changes nothing while it is open or after it was answered. detail says what Mainloop tried.
func NeededItem(projectID, fullName, detail string) attention.NewQueueItem {
	needed := fmt.Sprintf("Pick an environment for %s", fullName)
	content := needed + ". Code tasks in it are refused until it has one.\n"
	if detail != "" {
		content += "\n" + detail + "\n"
	}
	content += fmt.Sprintf("\nOpen the project (/projects/%s), Settings, Environment, and choose or register one. "+
		"A repository can declare it in %s (see the environments spec).", projectID, DevcontainerPath)
	return attention.NewQueueItem{
		ID: NeededItemPrefix + projectID, ItemType: api.QueueItemTypeQuestion, Priority: api.QueueItemPriorityHigh,
		Title: needed, Needed: needed, Content: content,
		Options: []string{"Done, I picked one", "Not now"},
		Context: map[string]any{"project_id": projectID, "repository": fullName},
	}
}
