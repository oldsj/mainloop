package attention_test

import (
	"context"
	"testing"

	"github.com/oldsj/mainloop/server/internal/api"
)

// A project whose default branch has no ruleset guarding it gets one owner_decision item, and only
// while it is unguarded: not before the rules were read, not once a ruleset guards it, and not for
// another owner's project. A project that loses its guard again reopens the same item.
func TestUnguardedDefaultBranchOpensOneItemPerProject(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.exec(t, `INSERT INTO projects (id, user_id, owner, name, full_name, html_url, default_branch, default_branch_guarded) VALUES
		('p1', $1, 'o', 'r', 'o/r', 'https://x.example/o/r', 'main', NULL),
		('p2', $1, 'o', 'g', 'o/g', 'https://x.example/o/g', 'main', true),
		('p3', 'someone-else', 'o', 'x', 'o/x', 'https://x.example/o/x', 'main', false)`, owner)
	sweep := func() api.AttentionSnapshot {
		t.Helper()
		if err := e.svc.SyncTasks(ctx); err != nil {
			t.Fatal(err)
		}
		snap, err := e.svc.Snapshot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return snap
	}
	if snap := sweep(); len(snap.Items) != 0 {
		t.Fatalf("unread rules, a guarded branch and another owner's project open nothing: %+v", snap.Items)
	}

	e.exec(t, `UPDATE projects SET default_branch_guarded = false WHERE id = 'p1'`)
	snap := sweep()
	if len(snap.Items) != 1 || snap.Count != 1 {
		t.Fatalf("items = %+v", snap.Items)
	}
	got := snap.Items[0]
	if got.Id != "ruleset:p1" || got.Kind != api.AttentionItemKindOwnerDecision || got.Title != "o/r" || got.Href != "/projects/p1" ||
		got.TaskId != nil || got.Needed != "Add a ruleset to main that requires a pull request and status checks. Until then agents have read-only Git." {
		t.Fatalf("item = %+v", got)
	}
	for range 2 {
		sweep()
	}
	var rows int
	if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM attention_items WHERE source_kind = 'git_ruleset'`).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("git_ruleset rows = %d, %v; want one", rows, err)
	}

	e.exec(t, `UPDATE projects SET default_branch_guarded = true WHERE id = 'p1'`)
	if snap := sweep(); len(snap.Items) != 0 {
		t.Fatalf("a guarded branch resolves the item: %+v", snap.Items)
	}
	e.exec(t, `UPDATE projects SET default_branch_guarded = false WHERE id = 'p1'`)
	if snap := sweep(); len(snap.Items) != 1 || snap.Items[0].Id != "ruleset:p1" {
		t.Fatalf("losing the guard reopens the item: %+v", snap.Items)
	}
	e.exec(t, `DELETE FROM projects WHERE id = 'p1'`)
	if snap := sweep(); len(snap.Items) != 0 {
		t.Fatalf("a deleted project resolves the item: %+v", snap.Items)
	}
}
