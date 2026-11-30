package preview

import (
	"context"
	"sync"
	"testing"
	"time"
)

type fakeWarm struct {
	id string
	ok bool
}

func (f fakeWarm) WarmSession(context.Context) (string, bool, error) { return f.id, f.ok, nil }

func TestKeepWakesASleepingSessionAndHoldsOneClientOnIt(t *testing.T) {
	runner := &fakeRunner{}
	_, l := newTestLive(t, runner, nil)
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); l.Keep(ctx, fakeWarm{id: "sleeping", ok: true}) }()

	// The "sleeping" session only resolves with wake: the keeper's attach is that wake.
	deadline := time.Now().Add(5 * time.Second)
	for {
		runner.mu.Lock()
		q := runner.wsQuery
		runner.mu.Unlock()
		if q != "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the keeper never attached to the runner")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// It is a viewer: it sends no frame to the runner.
	time.Sleep(50 * time.Millisecond)
	if got := runner.received(); len(got) != 0 {
		t.Fatalf("the keeper sent frames to the runner: %v", got)
	}
	cancel()
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Keep did not return when its context ended")
	}
}
