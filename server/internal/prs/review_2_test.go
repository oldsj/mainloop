package prs_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/oldsj/mainloop/server/internal/db/dbstate"
	"github.com/oldsj/mainloop/server/internal/github/githubtest"
	"github.com/oldsj/mainloop/server/internal/merge"
)

func TestRereviewPRPostRaceMergesOnlyTheFreshHead(t *testing.T) {
	e := newEnv(t)
	e.svc.Settle = 250 * time.Millisecond
	e.fake.Before("POST", pullsPath, func() {
		e.fake.Update("o", "n", func(r *githubtest.Repository) {
			r.Branches["feature"] = other
			r.Suites = map[string][]githubtest.CheckSuite{other: {{ID: 1, AppID: 9, Conclusion: "success"}}}
			r.Runs = map[string][]githubtest.CheckRun{other: {{ID: 1, AppID: 9, Name: "ci", Conclusion: "success"}}}
		})
	})
	e.run()
	ctx := context.Background()
	created, err := e.svc.Open(ctx, e.input("pr-race"))
	if err != nil || created.State != dbstate.PRUncertain || e.posts() != 1 || e.prs() != 1 {
		t.Fatalf("POST race: state=%s error=%v POSTs=%d PRs=%d", created.State, err, e.posts(), e.prs())
	}
	remote, found := e.fake.PullRequestOf("o", "n", 1)
	if !found || remote.HeadSHA != other {
		t.Fatalf("POST did not race the head as intended: found=%v head=%q", found, remote.HeadSHA)
	}

	// The old SHA no longer names the head: merging it is refused before any PUT. The head the
	// race left behind merges once named exactly.
	svc := merge.NewService(e.pool, e.svc.GitHub.(merge.App), quiet())
	in := merge.Input{OwnerID: owner, ProjectID: "p1", PRNumber: 1, ExpectedSHA: tip}
	_, err = svc.Merge(ctx, in, false)
	var refusal *merge.Refusal
	if !errors.As(err, &refusal) || refusal.Code != merge.CodeStaleHead || e.fake.Count("PUT", "/repos/o/n/pulls/1/merge") != 0 {
		t.Fatalf("old SHA must not grant a merge: error=%v", err)
	}
	in.ExpectedSHA = other
	merged, err := svc.Merge(ctx, in, false)
	if err != nil || merged.State != "merged" || merged.HeadSHA != other || e.fake.Count("PUT", "/repos/o/n/pulls/1/merge") != 1 {
		t.Fatalf("fresh head: state=%s head=%s error=%v", merged.State, merged.HeadSHA, err)
	}
}
