package kagent

import (
	"errors"
	"fmt"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	api "github.com/oldsj/mainloop/server/third_party/kagentproto/kagent/api/v1"
)

// errAmbiguousWire marks a reply whose raw wire repeats a field that must appear once. Protobuf
// decoding would merge the copies into one message nobody sent, so the check runs on the wire
// before decoding. Like any malformed reply it does not establish what the call did.
var errAmbiguousWire = errors.New("ambiguous kagent reply")

// strictProto is the binary protobuf codec for Session replies. It refuses a reply that repeats a
// singular Session field, as the Python client does (kagent_client.py, _decode_session_fields).
type strictProto struct{}

func (strictProto) Name() string { return "proto" }

func (strictProto) Marshal(msg any) ([]byte, error) {
	m, ok := msg.(proto.Message)
	if !ok {
		return nil, fmt.Errorf("kagent: %T is not a protobuf message", msg)
	}
	return proto.Marshal(m)
}

func (strictProto) Unmarshal(data []byte, msg any) error {
	m, ok := msg.(proto.Message)
	if !ok {
		return fmt.Errorf("kagent: %T is not a protobuf message", msg)
	}
	if err := checkReplyWire(data, m.ProtoReflect().Descriptor()); err != nil {
		return err
	}
	return proto.Unmarshal(data, m)
}

var sessionName = (&api.Session{}).ProtoReflect().Descriptor().FullName()

// checkReplyWire looks for the Sessions a reply carries at its top level. A singular Session field
// that appears twice is refused, because protobuf would merge the copies into a message nobody
// sent; a repeated field (ListSessions.sessions) may appear any number of times. A message it
// cannot walk is left to the protobuf decoder to reject.
func checkReplyWire(data []byte, md protoreflect.MessageDescriptor) error {
	seen := map[protowire.Number]int{}
	return eachField(data, func(num protowire.Number, _ []byte) error {
		fd := md.Fields().ByNumber(num)
		if fd == nil || fd.Message() == nil || fd.Message().FullName() != sessionName {
			return nil
		}
		if seen[num]++; seen[num] > 1 && !fd.IsList() {
			return fmt.Errorf("%w: field %s of %s appears twice", errAmbiguousWire, fd.Name(), md.Name())
		}
		return nil
	})
}

// eachField calls fn for every field of a message with its length-delimited payload (nil for other
// wire types). A malformed message ends the walk without error: decoding it fails separately.
func eachField(data []byte, fn func(protowire.Number, []byte) error) error {
	for len(data) > 0 {
		num, typ, n := protowire.ConsumeTag(data)
		if n < 0 {
			return nil
		}
		data = data[n:]
		m := protowire.ConsumeFieldValue(num, typ, data)
		if m < 0 {
			return nil
		}
		var payload []byte
		if typ == protowire.BytesType {
			payload, _ = protowire.ConsumeBytes(data)
			if payload == nil {
				payload = []byte{}
			}
		}
		if err := fn(num, payload); err != nil {
			return err
		}
		data = data[m:]
	}
	return nil
}

// withStrictSessions makes a session client decode its replies with strictProto.
func withStrictSessions() connect.ClientOption { return connect.WithCodec(strictProto{}) }
