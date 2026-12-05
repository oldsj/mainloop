package agentauth_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v4"

	"github.com/oldsj/mainloop/server/internal/agentauth"
)

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// The verifier reads RSA and ECDSA keys from the key set as well as Ed25519 (which authtest
// uses), picks the key by kid, and refuses a token whose algorithm does not fit the key.
func TestActorJWTAcceptsRSAAndECDSAKeys(t *testing.T) {
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ecPub, err := ecKey.PublicKey.ECDH()
	if err != nil {
		t.Fatal(err)
	}
	raw := ecPub.Bytes() // 0x04 || X || Y
	set, _ := json.Marshal(map[string]any{"keys": []map[string]string{
		{"kty": "RSA", "kid": "r1", "n": b64(rsaKey.N.Bytes()), "e": b64(big.NewInt(int64(rsaKey.E)).Bytes())},
		{"kty": "EC", "kid": "e1", "crv": "P-256", "x": b64(raw[1:33]), "y": b64(raw[33:])},
		{"kty": "RSA", "kid": "enc", "use": "enc", "n": b64(rsaKey.N.Bytes()), "e": "AQAB"},
	}})
	var fetches atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fetches.Add(1)
		_, _ = w.Write(set)
	}))
	defer srv.Close()
	v, err := agentauth.NewActorJWT("https://kagent.test", srv.URL, "", "")
	if err != nil {
		t.Fatal(err)
	}
	sign := func(m jwt.SigningMethod, kid string, key any) string {
		tok := jwt.NewWithClaims(m, jwt.MapClaims{
			"iss": "https://kagent.test", "aud": "mainloop-mcp", "sub": "actor/kagent/session-k1",
			"actor.ate.dev": map[string]string{"atespace": "kagent", "actorName": "session-k1", "actorUID": "u1"},
			"exp":           time.Now().Add(time.Minute).Unix(),
		})
		tok.Header["kid"] = kid
		s, err := tok.SignedString(key)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	ctx := context.Background()
	for name, tok := range map[string]string{
		"RS256": sign(jwt.SigningMethodRS256, "r1", rsaKey),
		"PS256": sign(jwt.SigningMethodPS256, "r1", rsaKey),
		"ES256": sign(jwt.SigningMethodES256, "e1", ecKey),
	} {
		if id, err := v.KagentSession(ctx, tok); err != nil || id != "k1" {
			t.Errorf("%s: KagentSession = %q, %v", name, id, err)
		}
	}
	for name, tok := range map[string]string{
		"RSA token naming the EC key": sign(jwt.SigningMethodRS256, "e1", rsaKey),
		"an encryption key":           sign(jwt.SigningMethodRS256, "enc", rsaKey),
		"no kid with two keys":        sign(jwt.SigningMethodRS256, "", rsaKey),
	} {
		if _, err := v.KagentSession(ctx, tok); !errors.Is(err, agentauth.ErrUnauthorized) {
			t.Errorf("%s: err = %v, want ErrUnauthorized", name, err)
		}
	}
	// Unknown key ids refetch the set at most once per interval.
	before := fetches.Load()
	for range 5 {
		_, _ = v.KagentSession(ctx, sign(jwt.SigningMethodRS256, "unknown", rsaKey))
	}
	if n := fetches.Load() - before; n > 1 {
		t.Errorf("%d key set fetches for unknown key ids, want at most 1", n)
	}
}

func TestActorJWTNeedsIssuerAndKeySet(t *testing.T) {
	if _, err := agentauth.NewActorJWT("", "https://kagent.test/jwks", "", ""); err == nil {
		t.Error("no issuer: want an error")
	}
	if _, err := agentauth.NewActorJWT("https://kagent.test", "", "", ""); err == nil {
		t.Error("no JWKS URL: want an error")
	}
	if _, err := agentauth.NewActorJWT("https://kagent.test", "https://kagent.test/jwks", "", filepath.Join(t.TempDir(), "missing.pem")); err == nil {
		t.Error("missing CA file: want an error")
	}
	empty := filepath.Join(t.TempDir(), "empty.pem")
	if err := os.WriteFile(empty, []byte("not a certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := agentauth.NewActorJWT("https://kagent.test", "https://kagent.test/jwks", "", empty); err == nil {
		t.Error("CA file without a certificate: want an error")
	}
}

// The key set is fetched over TLS that trusts the CA file, as serve-mcp trusts Substrate's
// servicedns bundle for https://idp.ate-system.svc.
func TestActorJWTTrustsTheCAFile(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := key.PublicKey.ECDH()
	if err != nil {
		t.Fatal(err)
	}
	raw := pub.Bytes()
	set, _ := json.Marshal(map[string]any{"keys": []map[string]string{
		{"kty": "EC", "kid": "e1", "crv": "P-256", "x": b64(raw[1:33]), "y": b64(raw[33:])},
	}})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(set) }))
	defer srv.Close()
	tok := jwt.NewWithClaims(jwt.SigningMethodES256, jwt.MapClaims{
		"iss": "https://kagent.test", "aud": "mainloop-mcp", "sub": "actor/kagent/session-k1",
		"actor.ate.dev": map[string]string{"atespace": "kagent", "actorName": "session-k1", "actorUID": "u1"},
		"exp":           time.Now().Add(time.Minute).Unix(),
	})
	tok.Header["kid"] = "e1"
	signed, err := tok.SignedString(key)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	untrusting, err := agentauth.NewActorJWT("https://kagent.test", srv.URL, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := untrusting.KagentSession(ctx, signed); err == nil || errors.Is(err, agentauth.ErrUnauthorized) {
		t.Errorf("without the CA: err = %v, want a TLS fetch error", err)
	}

	caFile := filepath.Join(t.TempDir(), "trust-bundle.pem")
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	if err := os.WriteFile(caFile, cert, 0o600); err != nil {
		t.Fatal(err)
	}
	trusting, err := agentauth.NewActorJWT("https://kagent.test", srv.URL, "", caFile)
	if err != nil {
		t.Fatal(err)
	}
	if id, err := trusting.KagentSession(ctx, signed); err != nil || id != "k1" {
		t.Errorf("with the CA: KagentSession = %q, %v", id, err)
	}
}

// A key set that cannot be fetched is an error, not a refusal, so the caller answers 500.
func TestActorJWTKeySetUnavailable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	v, err := agentauth.NewActorJWT("https://kagent.test", srv.URL, "", "")
	if err != nil {
		t.Fatal(err)
	}
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	tok, _ := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{"exp": time.Now().Add(time.Minute).Unix()}).SignedString(key)
	if _, err := v.KagentSession(context.Background(), tok); err == nil || errors.Is(err, agentauth.ErrUnauthorized) {
		t.Errorf("err = %v, want a fetch error", err)
	}
}
