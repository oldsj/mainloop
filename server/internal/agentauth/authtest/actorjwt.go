package authtest

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v4"

	"github.com/oldsj/mainloop/server/internal/agentauth"
)

// Issuer and Audience are what the test verifier requires of an Actor JWT.
const (
	Issuer   = "https://kagent.test"
	Audience = "mainloop-mcp"
	// KeyID names the test signing key in the JWKS.
	KeyID = "test-key"
)

var (
	keyOnce sync.Once
	signKey ed25519.PrivateKey
	jwks    *httptest.Server
)

// signer is the test Ed25519 key and a JWKS server that publishes it. The server lives for the
// whole test binary.
func signer() (ed25519.PrivateKey, string) {
	keyOnce.Do(func() {
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			panic(err)
		}
		signKey = priv
		body, _ := json.Marshal(map[string]any{"keys": []map[string]string{{
			"kty": "OKP", "crv": "Ed25519", "kid": KeyID, "use": "sig", "alg": "EdDSA",
			"x": base64.RawURLEncoding.EncodeToString(pub),
		}}})
		jwks = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(body)
		}))
	})
	return signKey, jwks.URL
}

// JWKSURL is the URL of the test key set.
func JWKSURL() string {
	_, u := signer()
	return u
}

// Verifier is an Actor JWT verifier that trusts the test key.
func Verifier() *agentauth.ActorJWT {
	v, err := agentauth.NewActorJWT(Issuer, JWKSURL(), Audience, "")
	if err != nil {
		panic(err)
	}
	return v
}

// Atespace is the Substrate atespace of the test Actors.
const Atespace = "kagent"

// Claims are the claims of a valid Actor JWT for the Actor of kagent Session ksid, shaped as
// Substrate mints them (go.ate.dev/substrate cmd/ateapi/internal/controlapi/actor.go).
func Claims(ksid string) jwt.MapClaims {
	now := time.Now()
	name := agentauth.ActorPrefix + ksid
	return jwt.MapClaims{
		"iss": Issuer, "aud": []string{Audience, "kagent-agent-info"}, "sub": "actor/" + Atespace + "/" + name,
		"iat": now.Unix(), "nbf": now.Add(-5 * time.Minute).Unix(), "exp": now.Add(15 * time.Minute).Unix(),
		"jti":                "test",
		agentauth.ActorClaim: map[string]any{"atespace": Atespace, "actorName": name, "actorUID": "uid-" + ksid},
	}
}

// Sign signs claims with the test key.
func Sign(claims jwt.MapClaims) string {
	key, _ := signer()
	t := jwt.NewWithClaims(jwt.SigningMethodEdDSA, claims)
	t.Header["kid"] = KeyID
	s, err := t.SignedString(key)
	if err != nil {
		panic(err)
	}
	return s
}

// ActorToken is a valid Actor JWT for the Actor of kagent Session ksid.
func ActorToken(ksid string) string { return Sign(Claims(ksid)) }
