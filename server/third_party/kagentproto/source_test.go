package kagentproto

import (
	"os"
	"strings"
	"testing"
)

// deployedSourceRevision is the kagent revision the vendored protos are pinned to: the tip of
// oldsj/kagent mainloop-upstream that runs on production (see SOURCE). Update it, and SOURCE's
// commit, together when infra pins another revision in the deployment repository's
// k8s/apps/kagent/source-lock.yaml.
const deployedSourceRevision = "40bff918c0deda07b42630200f488d1a486be848"

// TestSourcePinnedToDeployedRevision fails if the vendored protos (and the generated clients built
// from them) drift from the kagent commit actually deployed, which SOURCE and this test must agree
// on by hand: nothing here can reach the deployment repository to check it live.
func TestSourcePinnedToDeployedRevision(t *testing.T) {
	raw, err := os.ReadFile("SOURCE")
	if err != nil {
		t.Fatal(err)
	}
	const prefix = "commit: "
	var commit string
	for _, line := range strings.Split(string(raw), "\n") {
		if after, ok := strings.CutPrefix(line, prefix); ok {
			commit = strings.TrimSpace(after)
			break
		}
	}
	if commit == "" {
		t.Fatal("SOURCE has no commit: line")
	}
	if commit != deployedSourceRevision {
		t.Fatalf("SOURCE pins commit %s, but the deployed kagent revision is %s; refresh the vendored"+
			" protos (see SOURCE) and update both", commit, deployedSourceRevision)
	}
}
