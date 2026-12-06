// Package agentauth identifies the agents that call Mainloop's MCP server, by the kagent Actor
// JWT, and holds the per-actor tool table.
package agentauth

import (
	"errors"
	"strings"
)

// ErrNoBearer means the Authorization header carries no usable bearer token.
var ErrNoBearer = errors.New("agentauth: no bearer token")

// AuthorizationBearer extracts the token from an Authorization header value. The scheme is
// matched case-insensitively; a blank token is refused.
func AuthorizationBearer(header string) (string, error) {
	scheme, token, ok := strings.Cut(strings.TrimSpace(header), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return "", ErrNoBearer
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return "", ErrNoBearer
	}
	return token, nil
}
