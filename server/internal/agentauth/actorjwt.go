package agentauth

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v4"
)

// ActorPrefix starts the name of the kagent Actor that runs a Session: "session-<kagent Session id>".
const ActorPrefix = "session-"

// ActorClaim is the claim in which Substrate names the Actor a token was minted for:
// {"atespace", "actorName", "actorUID"}. The token's sub is "actor/<atespace>/<actorName>".
const ActorClaim = "actor.ate.dev"

// actorMethods are the signing algorithms an Actor JWT may use: RSA, ECDSA and Ed25519. "none" and
// the HMAC family are never accepted, so a token cannot choose a shared-secret check.
var actorMethods = []string{"RS256", "RS384", "RS512", "PS256", "PS384", "PS512", "ES256", "ES384", "ES512", "EdDSA"}

const (
	// jwksTTL is how long a fetched key set is used before it is fetched again.
	jwksTTL = 5 * time.Minute
	// jwksMinRefresh is the least time between two fetches, so tokens naming an unknown key id
	// cannot make every request fetch the key set.
	jwksMinRefresh = 15 * time.Second
	// jwksMaxBytes bounds the key set response.
	jwksMaxBytes = 1 << 20
	// clockSkew is the leeway on exp, nbf and iat between kagent's clock and this one.
	clockSkew = 30 * time.Second
)

// ActorJWT verifies the Actor JWT Substrate's egress gateway injects into an agent's MCP requests:
// the signature against the issuer's JWKS, the issuer, the audience and the expiry, and returns the
// kagent Session id the Actor named in [ActorClaim] runs.
type ActorJWT struct {
	Issuer   string
	Audience string
	JWKSURL  string
	// CAFile, when set, holds extra PEM roots for the JWKS endpoint's TLS (Substrate's servicedns
	// trust bundle). It is read on each fetch, so a rotated bundle is picked up.
	CAFile string
	// HTTP fetches the key set; nil builds a client that trusts the system roots and CAFile.
	HTTP *http.Client
	// Now is the clock; nil means time.Now.
	Now func() time.Time

	mu      sync.Mutex
	keys    map[string]crypto.PublicKey // by kid; "" holds keys without one
	fetched time.Time
	tried   time.Time
}

// NewActorJWT builds the verifier. Issuer and the JWKS URL are required; an empty audience is
// "mainloop-mcp". caFile, when set, must hold at least one PEM certificate.
func NewActorJWT(issuer, jwksURL, audience, caFile string) (*ActorJWT, error) {
	if strings.TrimSpace(issuer) == "" {
		return nil, errors.New("agentauth: MCP_ACTOR_JWT_ISSUER is required")
	}
	if strings.TrimSpace(jwksURL) == "" {
		return nil, errors.New("agentauth: MCP_ACTOR_JWT_JWKS_URL is required")
	}
	if audience == "" {
		audience = "mainloop-mcp"
	}
	if caFile != "" {
		if _, err := rootsWith(caFile); err != nil {
			return nil, err
		}
	}
	return &ActorJWT{Issuer: issuer, JWKSURL: jwksURL, Audience: audience, CAFile: caFile}, nil
}

// rootsWith is the system roots plus the PEM certificates in caFile.
func rootsWith(caFile string) (*x509.CertPool, error) {
	pem, err := os.ReadFile(caFile) //nolint:gosec // the operator-configured MCP_ACTOR_JWT_CA_FILE
	if err != nil {
		return nil, fmt.Errorf("agentauth: read MCP_ACTOR_JWT_CA_FILE: %w", err)
	}
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("agentauth: MCP_ACTOR_JWT_CA_FILE %s holds no PEM certificate", caFile)
	}
	return pool, nil
}

// client is the HTTP client for one key set fetch.
func (v *ActorJWT) client() (*http.Client, error) {
	if v.HTTP != nil {
		return v.HTTP, nil
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if v.CAFile != "" {
		roots, err := rootsWith(v.CAFile)
		if err != nil {
			return nil, err
		}
		transport.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
	}
	return &http.Client{Transport: transport, Timeout: 10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, nil
}

// errInvalidToken is a token or key that fails a check. The reason is not told to the caller:
// [ActorJWT.KagentSession] turns it into [ErrUnauthorized].
var errInvalidToken = errors.New("agentauth: invalid actor token")

// KagentSession verifies token and returns the kagent Session id its Actor runs. A token that fails
// any check is [ErrUnauthorized]; only a key set that cannot be fetched is another error.
func (v *ActorJWT) KagentSession(ctx context.Context, token string) (string, error) {
	claims := jwt.MapClaims{}
	var keyErr error
	parser := jwt.NewParser(jwt.WithValidMethods(actorMethods), jwt.WithoutClaimsValidation())
	_, err := parser.ParseWithClaims(token, claims, func(t *jwt.Token) (any, error) {
		kid, _ := t.Header["kid"].(string)
		key, err := v.key(ctx, kid, t.Method.Alg())
		if err != nil {
			keyErr = err
		}
		return key, err
	})
	if keyErr != nil && !errors.Is(keyErr, errInvalidToken) {
		return "", keyErr
	}
	if err != nil {
		return "", ErrUnauthorized
	}
	if err := v.checkClaims(claims); err != nil {
		return "", ErrUnauthorized
	}
	id, ok := strings.CutPrefix(actorName(claims), ActorPrefix)
	if !ok || id == "" {
		return "", ErrUnauthorized
	}
	return id, nil
}

// actorName is the Actor a Substrate Actor token names, or "" when the token names none: the
// [ActorClaim] must carry the atespace and name, and sub must agree with them. Substrate's
// worker-for-actor tokens use another claim and subject, so they name no Actor here.
func actorName(c jwt.MapClaims) string {
	actor, _ := c[ActorClaim].(map[string]any)
	atespace, _ := actor["atespace"].(string)
	name, _ := actor["actorName"].(string)
	if atespace == "" || name == "" {
		return ""
	}
	if sub, _ := c["sub"].(string); sub != "actor/"+atespace+"/"+name {
		return ""
	}
	return name
}

func (v *ActorJWT) now() time.Time {
	if v.Now != nil {
		return v.Now()
	}
	return time.Now()
}

// checkClaims requires the issuer, the audience and an unexpired exp; nbf and iat, when present,
// must not be in the future.
func (v *ActorJWT) checkClaims(c jwt.MapClaims) error {
	now := v.now()
	if iss, _ := c["iss"].(string); iss != v.Issuer {
		return errInvalidToken
	}
	if !audienceHas(c["aud"], v.Audience) {
		return errInvalidToken
	}
	exp, ok := numericDate(c["exp"])
	if !ok || !now.Before(exp.Add(clockSkew)) {
		return errInvalidToken
	}
	for _, name := range []string{"nbf", "iat"} {
		if raw, present := c[name]; present {
			t, ok := numericDate(raw)
			if !ok || t.After(now.Add(clockSkew)) {
				return errInvalidToken
			}
		}
	}
	return nil
}

func audienceHas(aud any, want string) bool {
	switch a := aud.(type) {
	case string:
		return a == want
	case []any:
		for _, x := range a {
			if s, _ := x.(string); s == want {
				return true
			}
		}
	}
	return false
}

func numericDate(v any) (time.Time, bool) {
	switch n := v.(type) {
	case float64:
		return time.Unix(int64(n), 0), true
	case json.Number:
		f, err := n.Float64()
		return time.Unix(int64(f), 0), err == nil
	}
	return time.Time{}, false
}

// key returns the verification key for kid. An unknown kid fetches the key set again, at most once
// per jwksMinRefresh. A token without a kid matches the set's only key.
func (v *ActorJWT) key(ctx context.Context, kid, alg string) (crypto.PublicKey, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	now := v.now()
	if v.keys == nil || now.Sub(v.fetched) > jwksTTL {
		if err := v.refresh(ctx, now); err != nil && v.keys == nil {
			return nil, err
		}
	}
	k, ok := v.lookup(kid)
	if !ok && now.Sub(v.tried) >= jwksMinRefresh {
		if err := v.refresh(ctx, now); err != nil {
			return nil, err
		}
		k, ok = v.lookup(kid)
	}
	if !ok || !keyFits(k, alg) {
		return nil, errInvalidToken
	}
	return k, nil
}

func (v *ActorJWT) lookup(kid string) (crypto.PublicKey, bool) {
	if kid != "" {
		k, ok := v.keys[kid]
		return k, ok
	}
	if len(v.keys) != 1 {
		return nil, false
	}
	for _, k := range v.keys {
		return k, true
	}
	return nil, false
}

// keyFits reports whether a key of this type verifies alg, so a token cannot pair an algorithm
// with a key of another family.
func keyFits(k crypto.PublicKey, alg string) bool {
	switch k.(type) {
	case *rsa.PublicKey:
		return strings.HasPrefix(alg, "RS") || strings.HasPrefix(alg, "PS")
	case *ecdsa.PublicKey:
		return strings.HasPrefix(alg, "ES")
	case ed25519.PublicKey:
		return alg == "EdDSA"
	}
	return false
}

func (v *ActorJWT) refresh(ctx context.Context, now time.Time) error {
	v.tried = now
	keys, err := v.fetch(ctx)
	if err != nil {
		return err
	}
	v.keys, v.fetched = keys, now
	return nil
}

type jwk struct {
	Kty string `json:"kty"`
	Kid string `json:"kid"`
	Use string `json:"use"`
	Crv string `json:"crv"`
	N   string `json:"n"`
	E   string `json:"e"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

func (v *ActorJWT) fetch(ctx context.Context) (map[string]crypto.PublicKey, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, v.JWKSURL, nil)
	if err != nil {
		return nil, fmt.Errorf("agentauth: JWKS request: %w", err)
	}
	client, err := v.client()
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("agentauth: fetch JWKS: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("agentauth: fetch JWKS: status %d", resp.StatusCode)
	}
	var set struct {
		Keys []jwk `json:"keys"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, jwksMaxBytes)).Decode(&set); err != nil {
		return nil, fmt.Errorf("agentauth: decode JWKS: %w", err)
	}
	return parseJWKS(set.Keys), nil
}

// parseJWKS keeps the signing keys of a key set that it can read: RSA, ECDSA on P-256, P-384
// and P-521, and Ed25519. Others are skipped.
func parseJWKS(keys []jwk) map[string]crypto.PublicKey {
	out := map[string]crypto.PublicKey{}
	for _, k := range keys {
		if k.Use != "" && k.Use != "sig" {
			continue
		}
		if pk, err := k.public(); err == nil {
			out[k.Kid] = pk
		}
	}
	return out
}

func (k jwk) public() (crypto.PublicKey, error) {
	switch k.Kty {
	case "RSA":
		n, err := b64int(k.N)
		if err != nil {
			return nil, err
		}
		e, err := b64int(k.E)
		if err != nil || !e.IsInt64() || e.Int64() < 3 || e.Int64() > 1<<31-1 {
			return nil, errors.New("bad RSA exponent")
		}
		return &rsa.PublicKey{N: n, E: int(e.Int64())}, nil
	case "EC":
		var curve elliptic.Curve
		switch k.Crv {
		case "P-256":
			curve = elliptic.P256()
		case "P-384":
			curve = elliptic.P384()
		case "P-521":
			curve = elliptic.P521()
		default:
			return nil, errors.New("unsupported curve")
		}
		size := (curve.Params().BitSize + 7) / 8
		x, errX := base64.RawURLEncoding.DecodeString(k.X)
		y, errY := base64.RawURLEncoding.DecodeString(k.Y)
		if errX != nil || errY != nil || len(x) != size || len(y) != size {
			return nil, errors.New("bad EC coordinates")
		}
		// The uncompressed point; parsing it rejects a point off the curve.
		return ecdsa.ParseUncompressedPublicKey(curve, append(append([]byte{4}, x...), y...))
	case "OKP":
		if k.Crv != "Ed25519" {
			return nil, errors.New("unsupported curve")
		}
		x, err := base64.RawURLEncoding.DecodeString(k.X)
		if err != nil || len(x) != ed25519.PublicKeySize {
			return nil, errors.New("bad Ed25519 key")
		}
		return ed25519.PublicKey(x), nil
	}
	return nil, errors.New("unsupported key type")
}

func b64int(s string) (*big.Int, error) {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil || len(b) == 0 {
		return nil, errors.New("bad base64url integer")
	}
	return new(big.Int).SetBytes(b), nil
}
