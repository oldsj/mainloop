package preview

import (
	"context"
	"errors"
	"net/url"
	"strconv"
	"time"

	"github.com/gorilla/websocket"
)

const (
	// keepPing is how often the keeper pings the runner; a runner that answers nothing for
	// keepDead has gone, and the keeper attaches again.
	keepPing = 25 * time.Second
	keepDead = 75 * time.Second
	// keepRetryMin and keepRetryMax bound the wait before the keeper attaches again.
	keepRetryMin = 2 * time.Second
	keepRetryMax = time.Minute
	// keepSteady is how long an attach has to last before the next failure counts as a first one.
	keepSteady = time.Minute
)

// WarmTargets names the session whose runtime is kept awake. ok is false when there is nothing to
// keep warm now (the setting is off, or the session has no kagent Session yet).
type WarmTargets interface {
	WarmSession(ctx context.Context) (sessionID string, ok bool, err error)
}

// Keep holds one attached client on the runner of the session targets names, for as long as ctx
// lives, so kagent never suspends its actor: the runner counts every open client as activity, and
// kagent suspends the actor only once none has been active for the idle period. It reads and
// discards the runner's frames and sends nothing but pings, so it is a viewer that never types, not
// a second owner of the session; messages, stops and answers still go through Mainloop's API.
//
// When the runtime is down (suspended, restarted, replaced), the attach wakes it through the router,
// the same way the owner's Wake now did, and holds again once it is up. Nothing is replayed.
func (l *Live) Keep(ctx context.Context, warm WarmTargets) {
	wait := keepRetryMin
	for ctx.Err() == nil {
		held, err := l.keepOnce(ctx, warm)
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			l.Log.WarnContext(ctx, "always-warm keeper not attached", "error", err, "retry_in", wait.String())
		default:
			l.Log.InfoContext(ctx, "always-warm keeper detached", "held", held.Round(time.Second).String())
		}
		if held >= keepSteady {
			wait = keepRetryMin
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = min(wait*2, keepRetryMax)
	}
}

// keepOnce makes one attach and holds it until it drops, returning how long it held.
func (l *Live) keepOnce(ctx context.Context, warm WarmTargets) (time.Duration, error) {
	sid, ok, err := warm.WarmSession(ctx)
	if err != nil {
		return 0, err
	}
	if !ok {
		// Nothing to keep warm yet: look again soon, without noise.
		select {
		case <-ctx.Done():
		case <-time.After(10 * time.Second):
		}
		return 0, nil
	}
	t, err := l.Targets.LiveTarget(ctx, sid, true)
	if err != nil {
		return 0, err
	}
	ctx = context.WithValue(ctx, liveKey{}, t)
	if err := l.bootstrap(ctx, t); err != nil {
		return 0, err
	}
	q := url.Values{"t": {l.token(t.KagentSessionID)}}
	u := url.URL{Scheme: "ws", Host: liveHost + ":" + strconv.Itoa(RunnerPort), Path: "/ws", RawQuery: q.Encode()}
	up, resp, err := l.runner.DialContext(ctx, u.String(), nil)
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		if resp != nil && resp.StatusCode == 403 {
			// The runner holds a different token (a new /data): bootstrap again next time.
			l.forget(t.Actor)
		}
		return 0, err
	}
	defer func() { _ = up.Close() }()
	start := time.Now()
	l.Log.InfoContext(ctx, "always-warm keeper attached", "session", sid, "actor", t.Actor)

	_ = up.SetReadDeadline(time.Now().Add(keepDead))
	up.SetPongHandler(func(string) error { return up.SetReadDeadline(time.Now().Add(keepDead)) })
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		tick := time.NewTicker(keepPing)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ctx.Done():
				_ = up.Close()
				return
			case <-tick.C:
				if err := up.WriteControl(websocket.PingMessage, nil, time.Now().Add(liveWriteTimeout)); err != nil {
					_ = up.Close()
					return
				}
			}
		}
	}()
	for {
		// Frames are read and dropped; any frame also shows the runner is alive.
		if _, _, err := up.ReadMessage(); err != nil {
			var ce *websocket.CloseError
			if ctx.Err() != nil || errors.As(err, &ce) {
				return time.Since(start), nil
			}
			return time.Since(start), err
		}
		_ = up.SetReadDeadline(time.Now().Add(keepDead))
	}
}
