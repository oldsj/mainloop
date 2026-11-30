package sessions

import (
	"context"
	"testing"
)

func TestWarmSessionIsOffUnlessConfigured(t *testing.T) {
	// Without MAINLOOP_MAIN_ALWAYS_WARM the keeper has nothing to hold, and no database is read.
	s := &Service{}
	if _, ok, err := s.WarmSession(context.Background()); ok || err != nil {
		t.Fatalf("WarmSession = ok %v, err %v; want neither", ok, err)
	}
	if s.MainAlwaysWarm() {
		t.Fatal("always-warm is on by default")
	}
}
