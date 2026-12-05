package kagent_test

import (
	"encoding/binary"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"github.com/oldsj/mainloop/server/internal/kagent"
	api "github.com/oldsj/mainloop/server/third_party/kagentproto/kagent/api/v1"
)

// rawSessionServer answers every call with the given Session bytes inside a SessionResponse,
// framed as gRPC-web, so a test controls the wire a decoded message would hide.
func rawSessionServer(t *testing.T, session []byte) *kagent.Client {
	t.Helper()
	return rawReplyServer(t, protowire.AppendBytes(protowire.AppendTag(nil, 1, protowire.BytesType), session))
}

// rawReplyServer answers every call with the given response bytes, framed as gRPC-web.
func rawReplyServer(t *testing.T, body []byte) *kagent.Client {
	t.Helper()
	frame := append([]byte{0, 0, 0, 0, 0}, body...)
	binary.BigEndian.PutUint32(frame[1:5], uint32(len(body)))
	trailer := []byte("grpc-status: 0\r\n")
	tf := append([]byte{0x80, 0, 0, 0, 0}, trailer...)
	binary.BigEndian.PutUint32(tf[1:5], uint32(len(trailer)))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/grpc-web+proto")
		_, _ = w.Write(append(frame, tf...))
	}))
	t.Cleanup(srv.Close)
	c, err := kagent.New(kagent.Config{GatewayURL: srv.URL, UserID: "u"})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func marshal(t *testing.T, m proto.Message) []byte {
	t.Helper()
	b, err := proto.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func field(num protowire.Number, b []byte) []byte {
	return protowire.AppendBytes(protowire.AppendTag(nil, num, protowire.BytesType), b)
}

// ObserveSession shows a Session whose context is unstated; GetSession, which acts are built on,
// still refuses it, and neither accepts a context naming something else.
func TestObserveSessionAcceptsAnUnstatedContextAndGetSessionDoesNot(t *testing.T) {
	unstated := marshal(t, &api.Session{Id: "s-1"})
	foreign := marshal(t, &api.Session{Id: "s-1", ContextId: "other"})
	wrongID := marshal(t, &api.Session{Id: "other", ContextId: "other"})

	s, err := rawSessionServer(t, unstated).ObserveSession(ctx, "s-1")
	if err != nil || s.GetId() != "s-1" || s.GetContextId() != "" {
		t.Fatalf("observe unstated = %v, %v", s, err)
	}
	var unknown *kagent.OutcomeUnknown
	if _, err := rawSessionServer(t, unstated).GetSession(ctx, "s-1"); !errors.As(err, &unknown) {
		t.Errorf("GetSession accepted an unstated context: %v", err)
	}
	for name, raw := range map[string][]byte{"foreign context": foreign, "other session": wrongID} {
		if _, err := rawSessionServer(t, raw).ObserveSession(ctx, "s-1"); !errors.As(err, &unknown) {
			t.Errorf("ObserveSession accepted %s: %v", name, err)
		}
	}
}

// A reply that repeats the singular GetSessionResponse.session is ambiguous, as protobuf would merge
// the copies; the repeated ListSessionsResponse.sessions may carry any number.
func TestARepeatedSingularSessionEnvelopeIsRefusedAndAListIsNot(t *testing.T) {
	one := field(1, marshal(t, &api.Session{Id: "s-1", ContextId: "s-1"}))
	two := field(1, marshal(t, &api.Session{Id: "s-2", ContextId: "s-2"}))
	var unknown *kagent.OutcomeUnknown
	if _, err := rawReplyServer(t, append(append([]byte{}, one...), one...)).GetSession(ctx, "s-1"); !errors.As(err, &unknown) {
		t.Fatalf("GetSession of a doubled envelope: %v, want *OutcomeUnknown", err)
	}
	if _, err := rawReplyServer(t, append(append([]byte{}, one...), one...)).ObserveSession(ctx, "s-1"); !errors.As(err, &unknown) {
		t.Fatalf("ObserveSession of a doubled envelope: %v, want *OutcomeUnknown", err)
	}
	if s, err := rawReplyServer(t, one).GetSession(ctx, "s-1"); err != nil || s.GetId() != "s-1" {
		t.Fatalf("single envelope: %v, %v", s, err)
	}
	list, err := rawReplyServer(t, append(append([]byte{}, one...), two...)).ListSessions(ctx)
	if err != nil || len(list) != 2 {
		t.Fatalf("list: %v, %v", list, err)
	}
}
