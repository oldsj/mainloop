package preview

import (
	"context"
	"errors"
	"regexp"

	"github.com/oldsj/mainloop/server/internal/kagent"

	kagentapi "github.com/oldsj/mainloop/server/third_party/kagentproto/kagent/api/v1"
)

// SessionObserver reads a kagent Session; *kagent.Client satisfies it.
type SessionObserver interface {
	ObserveSession(ctx context.Context, id string) (*kagentapi.Session, error)
}

// errNoActor is a kagent Session with no running actor yet (waking, or between generations).
var errNoActor = errors.New("kagent session has no running actor")

// actorOf reads the running actor of a kagent Session.
func (p *Proxy) actorOf(ctx context.Context, kagentSessionID string) (string, error) {
	ks, err := p.Sessions.ObserveSession(ctx, kagentSessionID)
	if err != nil {
		return "", err
	}
	actor, ok := actorName(ks, p.atespace)
	if !ok {
		return "", errNoActor
	}
	return actor, nil
}

var actorSafe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}/[A-Za-z0-9][A-Za-z0-9._-]{0,252}$`)

// validActor reports whether actor is safe to put in the router's CONNECT request head.
func validActor(actor string) bool { return actorSafe.MatchString(actor) }

// actorName is the router's "<atespace>/<actor>" name of the Session's Actor. It comes from the
// runtime association when kagent reports one, current or not; otherwise from the Session's A2A
// authority, which kagent records when it creates the Actor; and failing both from kagent's stable
// name "session-<id>" in defaultAtespace (the atespace Sessions run in). The caller's connection
// through the Substrate router wakes a sleeping Actor. ok is false for a Session that cannot have an
// Actor (not READY) or a name that is not safe for the CONNECT request head.
func actorName(ks *kagentapi.Session, defaultAtespace string) (string, bool) {
	if ks.GetState() != kagentapi.RuntimeState_RUNTIME_STATE_READY {
		return "", false
	}
	atespace, name := defaultAtespace, kagent.ActorName(ks.GetId())
	if ra := ks.GetRuntimeAssociation(); ra.GetAtespace() != "" && ra.GetActorName() != "" {
		atespace, name = ra.GetAtespace(), ra.GetActorName()
	} else if a, n, ok := kagent.ActorOf(ks); ok {
		atespace, name = a, n
	}
	if atespace == "" || ks.GetId() == "" {
		return "", false
	}
	actor := atespace + "/" + name
	return actor, validActor(actor)
}
