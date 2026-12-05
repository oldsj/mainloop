package preview

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/oldsj/mainloop/server/internal/config"
	"github.com/oldsj/mainloop/server/internal/testdb"
	"github.com/oldsj/mainloop/server/internal/workspaces"
	kagentapi "github.com/oldsj/mainloop/server/third_party/kagentproto/kagent/api/v1"
)

const (
	owner     = "owner-1"
	baseHost  = "localhost:8001"
	origin    = "http://" + baseHost
	sessionID = "kagent-sess-1"
)

// fakeWaker records the calls and answers WakeForPreview from a script.
type fakeWaker struct {
	mu      sync.Mutex
	wakes   []string
	touches []string
	wakeErr error
}

func (f *fakeWaker) WakeForPreview(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.wakes = append(f.wakes, id)
	return f.wakeErr
}

func (f *fakeWaker) Touch(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.touches = append(f.touches, id)
	return nil
}

func (f *fakeWaker) counts() (wakes, touches int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.wakes), len(f.touches)
}

// fakeRouter is a Substrate router stand-in: it serves CONNECT over mutual TLS, records the
// target actor and bridges the tunnel to the dev server at devAddr. Like the Substrate 1.0.1
// router (observed on Kind), it answers a client whose SPIFFE ID is not on its allow-list with
// 200 to the CONNECT and then closes the tunnel.
type fakeRouter struct {
	ln      net.Listener
	devAddr atomic.Value // string
	// refuse is how many of the next CONNECTs answer 503.
	refuse  atomic.Int32
	allowed atomic.Value // string, the one SPIFFE ID admitted
	mu      sync.Mutex
	targets []string // "<actor> <connect target> <method>"
	clients []string // the SPIFFE ID of every client that completed a handshake
	wg      sync.WaitGroup

	// servicedns signs the router's serving certificate; podidentity signs client certificates.
	servicedns, podidentity *testCA
	dir                     string
}

const (
	routerServerName = "atenet-router.ate-system.svc"
	backendSPIFFEID  = "spiffe://cluster.local/ns/mainloop/sa/mainloop-backend"
)

func newFakeRouter(t *testing.T) *fakeRouter {
	t.Helper()
	r := &fakeRouter{servicedns: newTestCA(t, "servicedns"), podidentity: newTestCA(t, "podidentity"), dir: t.TempDir()}
	r.allowed.Store(backendSPIFFEID)
	certPEM, keyPEM := r.servicedns.issue(t, routerServerName, "", x509.ExtKeyUsageServerAuth)
	serving, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	inner, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r.ln = tls.NewListener(inner, &tls.Config{
		Certificates: []tls.Certificate{serving}, ClientAuth: tls.RequireAndVerifyClientCert,
		ClientCAs: r.podidentity.pool(), MinVersion: tls.VersionTLS12,
	})
	writeFile(t, r.caPath(), r.servicedns.pem)
	r.issueClient(t, backendSPIFFEID)
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		for {
			c, err := r.ln.Accept()
			if err != nil {
				return
			}
			r.wg.Add(1)
			go func() { defer r.wg.Done(); r.handle(c) }()
		}
	}()
	t.Cleanup(func() { _ = r.ln.Close(); r.wg.Wait() })
	return r
}

func (r *fakeRouter) caPath() string { return filepath.Join(r.dir, "ca", "trust-bundle.pem") }
func (r *fakeRouter) credentialPath() string {
	return filepath.Join(r.dir, "identity", "credential-bundle.pem")
}

// issueClient writes a new pod certificate for spiffeID, key and chain in one file, as the kubelet
// does on rotation.
func (r *fakeRouter) issueClient(t *testing.T, spiffeID string) {
	t.Helper()
	certPEM, keyPEM := r.podidentity.issue(t, "", spiffeID, x509.ExtKeyUsageClientAuth)
	writeFile(t, r.credentialPath(), slices.Concat(keyPEM, certPEM, r.podidentity.pem))
}

// vars are the backend's router settings for this fake.
func (r *fakeRouter) vars() map[string]string {
	return map[string]string{
		"SUBSTRATE_ROUTER_ADDRESS":           "https://" + r.ln.Addr().String(),
		"SUBSTRATE_ROUTER_SERVER_NAME":       routerServerName,
		"SUBSTRATE_ROUTER_CLIENT_CREDENTIAL": r.credentialPath(),
		"SUBSTRATE_ROUTER_CA":                r.caPath(),
	}
}

func (r *fakeRouter) seenClients() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.clients...)
}

func (r *fakeRouter) handle(c net.Conn) {
	defer func() { _ = c.Close() }()
	tc := c.(*tls.Conn)
	if err := tc.HandshakeContext(context.Background()); err != nil {
		return
	}
	var id string
	if peer := tc.ConnectionState().PeerCertificates; len(peer) > 0 && len(peer[0].URIs) == 1 {
		id = peer[0].URIs[0].String()
	}
	r.mu.Lock()
	r.clients = append(r.clients, id)
	r.mu.Unlock()
	br := bufio.NewReader(c)
	if id != r.allowed.Load().(string) {
		if _, err := http.ReadRequest(br); err == nil {
			_, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\n\r\n")
		}
		return
	}
	req, err := http.ReadRequest(br)
	if err != nil {
		return
	}
	r.mu.Lock()
	r.targets = append(r.targets, req.Header.Get("Ate-Target-Actor")+" "+req.Host+" "+req.Method)
	r.mu.Unlock()
	if r.refuse.Add(-1) >= 0 {
		_, _ = io.WriteString(c, "HTTP/1.1 503 Service Unavailable\r\nContent-Length: 0\r\n\r\n")
		return
	}
	dev, err := (&net.Dialer{}).DialContext(context.Background(), "tcp", r.devAddr.Load().(string))
	if err != nil {
		_, _ = io.WriteString(c, "HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\n\r\n")
		return
	}
	defer func() { _ = dev.Close() }()
	_, _ = io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n")
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(dev, br); done <- struct{}{} }()
	go func() { _, _ = io.Copy(c, dev); done <- struct{}{} }()
	<-done
}

func (r *fakeRouter) seen() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.targets...)
}

// env is a seeded owner workspace behind a fake router and dev server.
type env struct {
	t      *testing.T
	pool   *pgxpool.Pool
	waker  *fakeWaker
	router *fakeRouter
	proxy  *Proxy
	// next gets everything that is not a preview host.
	next http.Handler
	dev  *httptest.Server
	// devHandler serves the dev server; tests replace it before sending.
	devHandler atomic.Value // http.Handler
}

// fakeSessions is kagent with every Session running its actor under a generation-suffixed name.
type fakeSessions struct{}

func (fakeSessions) ObserveSession(_ context.Context, id string) (*kagentapi.Session, error) {
	return &kagentapi.Session{Id: id, State: kagentapi.RuntimeState_RUNTIME_STATE_READY, RuntimeAssociation: &kagentapi.RuntimeAssociation{
		Atespace: "kagent", ActorName: "session-" + id + "-ab12", CurrentActive: true,
	}}, nil
}

func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{t: t, waker: &fakeWaker{}, router: newFakeRouter(t)}
	e.devHandler.Store(http.Handler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "dev") })))
	e.dev = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.devHandler.Load().(http.Handler).ServeHTTP(w, r)
	}))
	t.Cleanup(e.dev.Close)
	e.router.devAddr.Store(e.dev.Listener.Addr().String())

	vars := map[string]string{
		"AGENT_TOKEN_KEY": "k", "FRONTEND_DOMAIN": "mainloop.test", "MAINLOOP_API_HOSTS": "api.test",
		"MAINLOOP_OWNER_ID": owner, "SUBSTRATE_PREVIEW_BASE_URL": origin,
	}
	maps.Copy(vars, e.router.vars())
	cfg, err := config.Parse(vars)
	if err != nil {
		t.Fatal(err)
	}
	e.pool = testdb.New(t).Pool
	e.proxy, err = New(cfg, e.pool, e.waker, fakeSessions{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	e.next = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "api") })
	e.seed("ws1", owner, sessionID, `[{"name":"web","number":3000},{"name":"api","number":8080}]`)
	return e
}

// seed inserts a project (once), a session, its agent binding and a workspace row.
func (e *env) seed(id, userID, kagentSession, ports string) {
	e.t.Helper()
	ctx := context.Background()
	project := "proj-" + userID
	stmts := []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO projects (id, user_id, owner, name, full_name, html_url) VALUES ($1, $2, 'o', 'n', $3, 'https://x')
		  ON CONFLICT DO NOTHING`, []any{project, userID, "o/" + userID}},
		{`INSERT INTO sessions (id, user_id, project_id, title, description, prompt) VALUES ($1, $2, $3, 't', 'd', 'p')`,
			[]any{id, userID, project}},
		{`INSERT INTO agent_bindings (session_id, kind, role, kagent_session_id) VALUES ($1, 'claude', 'agent', NULLIF($2, ''))`,
			[]any{id, kagentSession}},
		{`INSERT INTO workspaces (id, user_id, project_id, repo_url, branch, agent_kind, agent_namespace, agent_name, ports, request_id)
		  VALUES ($1, $2, $3, 'https://x', 'b', 'claude', 'kagent', 'claude', $4::jsonb, $5)`, []any{id, userID, project, ports, "req-" + id}},
	}
	for _, s := range stmts {
		if _, err := e.pool.Exec(ctx, s.sql, s.args...); err != nil {
			e.t.Fatalf("seed %s: %v", id, err)
		}
	}
}

// anon marks a request the test sends without the preview cookie handler adds.
const anon = "X-Test-Anonymous"

// handler is the proxy's Route handler behind a signed-in browser: a request to a preview host
// gets a valid preview cookie for that host, added to any Cookie the test set, unless it carries
// the anon header. The cookie is minted by the proxy itself, so every test also exercises sign-in.
func (e *env) handler() http.Handler {
	route := e.proxy.Route(e.next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(anon) != "" {
			r.Header.Del(anon)
		} else if h, ok := e.proxy.base.parse(r.Host); ok {
			r.AddCookie(&http.Cookie{Name: e.proxy.cookieName(), Value: e.proxy.mint(kindSession, h, time.Now().Add(time.Hour))})
		}
		route.ServeHTTP(w, r)
	})
}

// do sends one request through the proxy's Route handler.
func (e *env) do(method, host, path string, body io.Reader, headers map[string]string) *httptest.ResponseRecorder {
	e.t.Helper()
	req := httptest.NewRequestWithContext(context.Background(), method, "http://"+host+path, body)
	req.Host = host
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	e.handler().ServeHTTP(rec, req)
	return rec
}

const wsHost = "3000--ws1--preview." + baseHost

func TestNonPreviewHostFallsThrough(t *testing.T) {
	e := newEnv(t)
	for _, host := range []string{"api.test", baseHost, "3000--ws1--preview.other.test"} {
		if rec := e.do("GET", host, "/", nil, nil); rec.Body.String() != "api" {
			t.Fatalf("%s: got %q, want the API handler", host, rec.Body.String())
		}
	}
	if len(e.router.seen()) != 0 {
		t.Fatal("a non-preview host opened a tunnel")
	}
}

// Mined: test_preview_proxy forwards the request to the workspace over the tunnel with the
// upstream Host and target actor.
func TestProxiesThroughTunnelToTheWorkspaceActor(t *testing.T) {
	e := newEnv(t)
	var gotHost, gotPath, gotQuery string
	e.devHandler.Store(http.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHost, gotPath, gotQuery = r.Host, r.URL.Path, r.URL.RawQuery
		w.Header().Set("X-Dev", "1")
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, "hello")
	})))
	rec := e.do("GET", wsHost, "/a/b?x=1", nil, nil)
	if rec.Code != http.StatusCreated || rec.Body.String() != "hello" || rec.Header().Get("X-Dev") != "1" {
		t.Fatalf("got %d %q %v", rec.Code, rec.Body.String(), rec.Header())
	}
	if gotHost != "actor-upstream:3000" || gotPath != "/a/b" || gotQuery != "x=1" {
		t.Fatalf("upstream saw host=%q path=%q query=%q", gotHost, gotPath, gotQuery)
	}
	want := "kagent/session-" + sessionID + "-ab12 actor-upstream:3000 CONNECT"
	if seen := e.router.seen(); len(seen) != 1 || seen[0] != want {
		t.Fatalf("router saw %v, want [%s]", seen, want)
	}
}

// Mined: the private-header cases (cookie, authorization, x-forwarded-*, tailscale-*).
func TestPrivateHeadersNeverReachTheDevServer(t *testing.T) {
	e := newEnv(t)
	var got http.Header
	e.devHandler.Store(http.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		_, _ = io.WriteString(w, "ok")
	})))
	e.do("GET", wsHost, "/", nil, map[string]string{
		"Authorization": "Bearer s", "Proxy-Authorization": "x", "Cookie": "sid=1", "Forwarded": "for=1.2.3.4",
		"X-Forwarded-For": "1.2.3.4", "X-Forwarded-Host": "h", "X-Forwarded-Proto": "https", "X-Real-Ip": "1.2.3.4",
		"X-User-Id": "owner-1", "Tailscale-User-Login": "me@example.test", "Tailscale-User-Name": "Me",
		"X-Envoy-External-Address": "1.2.3.4", "X-Csrf-Token": "keep", "X-Requested-With": "XMLHttpRequest",
		"Accept": "text/html",
	})
	for _, name := range []string{
		"Authorization", "Proxy-Authorization", "Cookie", "Forwarded", "X-Forwarded-For", "X-Forwarded-Host",
		"X-Forwarded-Proto", "X-Real-Ip", "X-User-Id", "Tailscale-User-Login", "Tailscale-User-Name",
		"X-Envoy-External-Address",
	} {
		if v := got.Values(name); len(v) != 0 {
			t.Errorf("%s reached the dev server: %v", name, v)
		}
	}
	for name, want := range map[string]string{"X-Csrf-Token": "keep", "X-Requested-With": "XMLHttpRequest", "Accept": "text/html"} {
		if got.Get(name) != want {
			t.Errorf("%s = %q, want %q (app headers pass)", name, got.Get(name), want)
		}
	}
}

// Mined: test_preview_proxy_rejects_undeclared_port / foreign owner / unknown workspace.
func TestOwnerAndPortAllowlist(t *testing.T) {
	e := newEnv(t)
	e.seed("ws2", "someone-else", "kagent-sess-2", `[{"name":"web","number":3000}]`)
	e.seed("ws-nosession", owner, "", `[{"name":"web","number":3000}]`)
	if _, err := e.pool.Exec(context.Background(), `UPDATE sessions SET archived_at = now() WHERE id = 'ws-nosession'`); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, host string
		want       int
	}{
		{"declared port", "8080--ws1--preview." + baseHost, http.StatusOK},
		{"undeclared port", "9999--ws1--preview." + baseHost, http.StatusForbidden},
		{"other user's workspace", "3000--ws2--preview." + baseHost, http.StatusNotFound},
		{"unknown workspace", "3000--nope--preview." + baseHost, http.StatusNotFound},
		{"archived workspace", "3000--ws-nosession--preview." + baseHost, http.StatusNotFound},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if rec := e.do("GET", c.host, "/", nil, nil); rec.Code != c.want {
				t.Fatalf("got %d (%s), want %d", rec.Code, rec.Body.String(), c.want)
			}
		})
	}
	for _, s := range e.router.seen() {
		if !strings.HasSuffix(s, "actor-upstream:8080 CONNECT") && !strings.HasSuffix(s, "actor-upstream:3000 CONNECT") {
			t.Fatalf("a tunnel went to an unexpected target: %s", s)
		}
	}
	if n := len(e.router.seen()); n != 1 {
		t.Fatalf("%d tunnels opened for refused requests, want only the one allowed", n)
	}
	if w, _ := e.waker.counts(); w != 1 {
		t.Fatalf("refused requests woke workspaces: %d wakes", w)
	}
}

func TestOriginRules(t *testing.T) {
	e := newEnv(t)
	cases := []struct {
		name, method, origin string
		want                 int
	}{
		{"safe method with foreign origin", "GET", "https://evil.test", http.StatusOK},
		{"post without origin", "POST", "", http.StatusOK},
		{"post same origin", "POST", "http://" + wsHost, http.StatusOK},
		{"post same origin with slash", "POST", "http://" + wsHost + "/", http.StatusOK},
		{"post foreign origin", "POST", "https://evil.test", http.StatusForbidden},
		{"post sibling preview origin", "POST", "http://8080--ws1--preview." + baseHost, http.StatusForbidden},
		{"post null origin", "DELETE", "null", http.StatusForbidden},
		{"post wrong scheme", "PUT", "https://" + wsHost, http.StatusForbidden},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := map[string]string{}
			if c.origin != "" {
				h["Origin"] = c.origin
			}
			if rec := e.do(c.method, wsHost, "/", strings.NewReader("x"), h); rec.Code != c.want {
				t.Fatalf("got %d, want %d", rec.Code, c.want)
			}
		})
	}
}

func TestRefusedOriginIsNotLookedUpWokenOrTouched(t *testing.T) {
	e := newEnv(t)
	rec := e.do("POST", wsHost, "/", strings.NewReader("x"), map[string]string{"Origin": "https://evil.test"})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("got %d", rec.Code)
	}
	if w, tc := e.waker.counts(); w != 0 || tc != 0 || len(e.router.seen()) != 0 {
		t.Fatalf("wakes=%d touches=%d tunnels=%d, want none", w, tc, len(e.router.seen()))
	}
	// Even for a workspace that does not exist: the Origin check answers first.
	rec = e.do("POST", "3000--nope--preview."+baseHost, "/", strings.NewReader("x"), map[string]string{"Origin": "https://evil.test"})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("unknown workspace with foreign origin: got %d, want 403", rec.Code)
	}
}

func TestRequestBodyCap(t *testing.T) {
	e := newEnv(t)
	var got atomic.Int64
	e.devHandler.Store(http.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n, _ := io.Copy(io.Discard, r.Body)
		got.Store(n)
		_, _ = io.WriteString(w, "ok")
	})))
	// Declared length over the cap: refused before a tunnel is opened.
	req := httptest.NewRequestWithContext(context.Background(), "POST", "http://"+wsHost+"/", strings.NewReader(""))
	req.Host = wsHost
	req.ContentLength = maxRequestBytes + 1
	rec := httptest.NewRecorder()
	e.handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge || len(e.router.seen()) != 0 {
		t.Fatalf("declared oversize: got %d with %d tunnels", rec.Code, len(e.router.seen()))
	}
	// Unknown length (chunked) that runs over: cut off by the cap, never fully delivered, and the
	// client gets the 413.
	req = httptest.NewRequestWithContext(context.Background(), "POST", "http://"+wsHost+"/", io.LimitReader(zeros{}, maxRequestBytes+1024))
	req.Host = wsHost
	req.ContentLength = -1
	rec = httptest.NewRecorder()
	e.handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("over-cap chunked body: got %d, want 413", rec.Code)
	}
	if got.Load() > maxRequestBytes {
		t.Fatalf("dev server received %d bytes, over the cap", got.Load())
	}
	// Exactly at the cap passes.
	req = httptest.NewRequestWithContext(context.Background(), "POST", "http://"+wsHost+"/", io.LimitReader(zeros{}, maxRequestBytes))
	req.Host = wsHost
	req.ContentLength = maxRequestBytes
	rec = httptest.NewRecorder()
	e.handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || got.Load() != maxRequestBytes {
		t.Fatalf("at the cap: got %d, dev server received %d", rec.Code, got.Load())
	}
}

type zeros struct{}

func (zeros) Read(b []byte) (int, error) { clear(b); return len(b), nil }

// Mined: test_preview_proxy wakes a suspended workspace first; shows a waking page while kagent
// has not confirmed.
func TestWakeOnPreview(t *testing.T) {
	e := newEnv(t)
	e.do("GET", wsHost, "/", nil, nil)
	if w, _ := e.waker.counts(); w != 1 {
		t.Fatalf("wakes = %d, want 1", w)
	}

	e.waker.wakeErr = &workspaces.UnconfirmedError{Detail: "not yet"}
	e.proxy.awake = map[string]time.Time{}
	rec := e.do("GET", wsHost, "/", nil, nil)
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" ||
		!strings.Contains(rec.Body.String(), "waking up") {
		t.Fatalf("unconfirmed wake: %d %v %q", rec.Code, rec.Header(), rec.Body.String())
	}

	// Another operation is in flight (an idle suspend, say): the same waking page, not a 502.
	e.waker.wakeErr = workspaces.ErrBusy
	rec = e.do("GET", wsHost, "/", nil, nil)
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("busy wake: %d %v, want 503 with Retry-After", rec.Code, rec.Header())
	}

	e.waker.wakeErr = &workspaces.RejectedError{Detail: "gone"}
	if rec := e.do("GET", wsHost, "/", nil, nil); rec.Code != http.StatusConflict {
		t.Fatalf("rejected wake: %d", rec.Code)
	}
	e.waker.wakeErr = workspaces.ErrNotFound
	if rec := e.do("GET", wsHost, "/", nil, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("missing workspace: %d", rec.Code)
	}
	e.waker.wakeErr = errors.New("boom")
	if rec := e.do("GET", wsHost, "/", nil, nil); rec.Code != http.StatusBadGateway || strings.Contains(rec.Body.String(), "boom") {
		t.Fatalf("other wake error: %d %q", rec.Code, rec.Body.String())
	}
}

func TestConfirmedWakeIsCachedButStillTouches(t *testing.T) {
	e := newEnv(t)
	now := time.Now()
	e.proxy.now = func() time.Time { return now }
	for range 3 {
		e.do("GET", wsHost, "/", nil, nil)
	}
	if w, tc := e.waker.counts(); w != 1 || tc != 2 {
		t.Fatalf("wakes=%d touches=%d, want 1 wake and 2 touches", w, tc)
	}
	now = now.Add(wakeTTL + time.Second)
	e.do("GET", wsHost, "/", nil, nil)
	if w, _ := e.waker.counts(); w != 2 {
		t.Fatalf("wakes after the cache expired = %d, want 2", w)
	}
}

// A CONNECT refusal before anything was sent is retried once; two in a row show the waking page.
func TestTunnelRetriesOnceThenShowsWakingPage(t *testing.T) {
	e := newEnv(t)
	e.router.refuse.Store(1)
	if rec := e.do("GET", wsHost, "/", nil, nil); rec.Code != http.StatusOK {
		t.Fatalf("one refusal: got %d, want the retry to succeed", rec.Code)
	}
	e.router.refuse.Store(2)
	rec := e.do("GET", wsHost, "/", nil, nil)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "waking up") {
		t.Fatalf("two refusals: got %d %q", rec.Code, rec.Body.String())
	}
	if n := len(e.router.seen()); n != 2+2 {
		t.Fatalf("router saw %d CONNECTs, want 4 (a refusal and its retry, then two refusals)", n)
	}
}

// A Session that is not READY yet has no Actor to tunnel to; the owner sees the waking page and
// reloads.
func TestASessionThatIsNotReadyShowsWakingPage(t *testing.T) {
	e := newEnv(t)
	e.proxy.Sessions = noActorSessions{}
	rec := e.do("GET", wsHost, "/", nil, nil)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "waking up") {
		t.Fatalf("got %d %q", rec.Code, rec.Body.String())
	}
	if n := len(e.router.seen()); n != 0 {
		t.Fatalf("router saw %d CONNECTs, want none", n)
	}
}

type noActorSessions struct{}

func (noActorSessions) ObserveSession(_ context.Context, id string) (*kagentapi.Session, error) {
	return &kagentapi.Session{Id: id}, nil
}

// A failure after the request was forwarded is never replayed.
func TestForwardedRequestIsNotReplayed(t *testing.T) {
	e := newEnv(t)
	var calls atomic.Int32
	e.devHandler.Store(http.Handler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		hj, _ := w.(http.Hijacker)
		c, _, _ := hj.Hijack()
		_ = c.Close() // die mid-request
	})))
	rec := e.do("POST", wsHost, "/", strings.NewReader("pay"), nil)
	if rec.Code != http.StatusBadGateway || calls.Load() != 1 {
		t.Fatalf("got %d after %d upstream calls, want 502 after 1", rec.Code, calls.Load())
	}
}

// The tunnel is re-admitted at dial time: a workspace archived between the lookup and the dial
// gets no tunnel.
func TestDialRechecksTheWorkspace(t *testing.T) {
	e := newEnv(t)
	if _, err := e.pool.Exec(context.Background(), `UPDATE sessions SET archived_at = now() WHERE id = 'ws1'`); err != nil {
		t.Fatal(err)
	}
	_, err := e.proxy.dial(context.Background(), "tcp", "ws1.actor-upstream:3000")
	if !errors.Is(err, errNotAdmitted) {
		t.Fatalf("dial after archive: %v", err)
	}
	if _, err := e.proxy.dial(context.Background(), "tcp", "ws1.actor-upstream:4444"); !errors.Is(err, errNotAdmitted) {
		t.Fatalf("dial of an undeclared port: %v", err)
	}
	if _, err := e.proxy.dial(context.Background(), "tcp", "evil.example.com:80"); err == nil {
		t.Fatal("dial of a non-upstream address succeeded")
	}
	if len(e.router.seen()) != 0 {
		t.Fatal("refused dials reached the router")
	}
}

func TestSessionIDCannotInjectIntoTheConnectHead(t *testing.T) {
	e := newEnv(t)
	if _, err := e.pool.Exec(context.Background(), `UPDATE agent_bindings SET kagent_session_id = $1 WHERE session_id = 'ws1'`,
		"x\r\nHost: evil"); err != nil {
		t.Fatal(err)
	}
	if rec := e.do("GET", wsHost, "/", nil, nil); rec.Code == http.StatusOK {
		t.Fatal("a session id with control characters was used")
	}
	if len(e.router.seen()) != 0 {
		t.Fatal("tunnel opened for an unsafe session id")
	}
}

// Mined: test_preview_proxy_websocket. The dev server upgrades and echoes raw bytes; the proxy
// must carry both directions and keep the lease while the socket is open.
func TestWebSocketUpgradeIsRelayedAndHoldsALease(t *testing.T) {
	e := newEnv(t)
	var gotUpgrade, gotKey string
	e.devHandler.Store(http.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUpgrade, gotKey = r.Header.Get("Upgrade"), r.Header.Get("Sec-WebSocket-Key")
		hj, _ := w.(http.Hijacker)
		c, brw, err := hj.Hijack()
		if err != nil {
			return
		}
		defer func() { _ = c.Close() }()
		_, _ = io.WriteString(c, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSet-Cookie: s=1; Domain=localhost; HttpOnly\r\n\r\n")
		line, _ := brw.ReadString('\n')
		_, _ = io.WriteString(c, "echo:"+line)
	})))
	front := httptest.NewServer(e.handler())
	t.Cleanup(front.Close)

	conn, err := (&net.Dialer{}).DialContext(context.Background(), "tcp", front.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = fmt.Fprintf(conn, "GET /ws HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: abc\r\nSec-WebSocket-Version: 13\r\nOrigin: %s\r\n\r\n", wsHost, "http://"+wsHost)
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	if err == nil {
		defer func() { _ = resp.Body.Close() }()
	}
	if err != nil || resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("handshake: %v %v", resp, err)
	}
	if gotUpgrade != "websocket" || gotKey != "abc" {
		t.Fatalf("dev server saw Upgrade=%q key=%q", gotUpgrade, gotKey)
	}
	if v := resp.Header.Values("Set-Cookie"); len(v) != 0 {
		t.Fatalf("Set-Cookie reached the client on the 101: %v", v)
	}
	if n := e.activeLeases(); n != 1 {
		t.Fatalf("leases while the socket is open = %d, want 1", n)
	}
	_, _ = io.WriteString(conn, "ping\n")
	line, err := br.ReadString('\n')
	if err != nil || line != "echo:ping\n" {
		t.Fatalf("echo: %q %v", line, err)
	}
	_ = conn.Close()
	e.waitLeases(0)
}

func TestWebSocketRules(t *testing.T) {
	e := newEnv(t)
	ws := map[string]string{"Upgrade": "websocket", "Connection": "Upgrade"}
	with := func(extra map[string]string) map[string]string {
		m := map[string]string{}
		for k, v := range ws {
			m[k] = v
		}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	cases := []struct {
		name, method string
		headers      map[string]string
		want         int
	}{
		{"foreign origin", "GET", with(map[string]string{"Origin": "https://evil.test"}), http.StatusForbidden},
		{"null origin", "GET", with(map[string]string{"Origin": "null"}), http.StatusForbidden},
		{"non-websocket upgrade", "GET", map[string]string{"Upgrade": "h2c", "Connection": "Upgrade"}, http.StatusBadRequest},
		{"upgrade without connection token", "GET", map[string]string{"Upgrade": "websocket"}, http.StatusBadRequest},
		{"upgrade by post", "POST", with(nil), http.StatusBadRequest},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if rec := e.do(c.method, wsHost, "/", nil, c.headers); rec.Code != c.want {
				t.Fatalf("got %d, want %d", rec.Code, c.want)
			}
		})
	}
	if len(e.router.seen()) != 0 {
		t.Fatal("a refused upgrade opened a tunnel")
	}
}

// CONNECT, TRACE and TRACK are refused before any lookup, wake or tunnel.
func TestRefusedMethodsAreNotLookedUpWokenOrTunnelled(t *testing.T) {
	e := newEnv(t)
	for _, m := range []string{"CONNECT", "TRACE", "TRACK"} {
		rec := e.do(m, wsHost, "/", nil, nil)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s: got %d, want 405", m, rec.Code)
		}
		if rec.Header().Get("Allow") != "GET, HEAD, POST, PUT, PATCH, DELETE, OPTIONS" {
			t.Fatalf("%s: missing allowed methods", m)
		}
	}
	if w, tc := e.waker.counts(); w != 0 || tc != 0 || len(e.router.seen()) != 0 {
		t.Fatalf("wakes=%d touches=%d tunnels=%d, want none", w, tc, len(e.router.seen()))
	}
}

// The dev server cannot set cookies on the owner's domain: its Set-Cookie is dropped.
func TestUpstreamSetCookieIsDropped(t *testing.T) {
	e := newEnv(t)
	e.devHandler.Store(http.Handler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Set-Cookie", "s=1; Domain=localhost; HttpOnly")
		_, _ = io.WriteString(w, "ok")
	})))
	rec := e.do("GET", wsHost, "/", nil, nil)
	if rec.Code != http.StatusOK || rec.Body.String() != "ok" {
		t.Fatalf("got %d %q", rec.Code, rec.Body.String())
	}
	if v := rec.Header().Values("Set-Cookie"); len(v) != 0 {
		t.Fatalf("Set-Cookie reached the client: %v", v)
	}
}

func TestUpstreamCookieTrailersAreDropped(t *testing.T) {
	for _, announced := range []bool{true, false} {
		t.Run(fmt.Sprint(announced), func(t *testing.T) {
			e := newEnv(t)
			e.devHandler.Store(http.Handler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Trailer", "X-Dev")
				if announced {
					w.Header().Add("Trailer", "Set-Cookie")
				}
				_, _ = io.WriteString(w, "ok")
				w.(http.Flusher).Flush()
				w.Header().Set("X-Dev", "done")
				if announced {
					w.Header().Set("Set-Cookie", "s=1; Domain=localhost")
				} else {
					w.Header().Set(http.TrailerPrefix+"Set-Cookie", "s=1; Domain=localhost")
				}
			})))
			srv := httptest.NewServer(e.handler())
			defer srv.Close()
			req, _ := http.NewRequestWithContext(context.Background(), "GET", srv.URL, nil)
			req.Host = wsHost
			resp, err := srv.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			body, err := io.ReadAll(resp.Body)
			if err != nil || string(body) != "ok" || resp.StatusCode != http.StatusOK || resp.Trailer.Get("X-Dev") != "done" {
				t.Fatalf("body/trailers: %q, %v, %v", body, err, resp.Trailer)
			}
			if _, ok := resp.Trailer["Set-Cookie"]; ok || resp.Header.Get("Set-Cookie") != "" {
				t.Fatal("upstream cookie trailer reached the client")
			}
		})
	}
}

// activeLeases counts unexpired lease rows.
func (e *env) activeLeases() int {
	e.t.Helper()
	var n int
	if err := e.pool.QueryRow(context.Background(), `SELECT count(*) FROM preview_leases WHERE expires_at > now()`).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func (e *env) waitLeases(want int) {
	e.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for e.activeLeases() != want {
		if time.Now().After(deadline) {
			e.t.Fatalf("leases = %d, want %d", e.activeLeases(), want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (e *env) declareService(id string) {
	e.t.Helper()
	if _, err := e.pool.Exec(context.Background(), `UPDATE projects SET workspace_service_command = '{npm,run,dev}' WHERE id = (SELECT project_id FROM workspaces WHERE id = $1)`, id); err != nil {
		e.t.Fatal(err)
	}
}

func TestWorkspaceServiceHold(t *testing.T) {
	t.Run("Given a workspace that declares a service, when the router refuses while the service starts, assert that the request is held until it answers", func(t *testing.T) {
		e := newEnv(t)
		e.declareService("ws1")
		e.router.refuse.Store(4)

		rec := e.do("GET", wsHost, "/", nil, nil)

		if rec.Code != http.StatusOK || rec.Body.String() != "dev" {
			t.Fatalf("got %d %q, want the dev server's answer", rec.Code, rec.Body.String())
		}
		if n := len(e.router.seen()); n != 5 {
			t.Fatalf("router saw %d CONNECTs, want 5 (four refusals, then the tunnel)", n)
		}
	})

	t.Run("Given a workspace that declares a service, when the router refuses past the hold, assert that the starting page reloads itself", func(t *testing.T) {
		e := newEnv(t)
		e.declareService("ws1")
		e.proxy.ServiceHold = time.Second
		e.router.refuse.Store(1000)

		rec := e.do("GET", wsHost, "/", nil, nil)

		body := rec.Body.String()
		if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "2" ||
			!strings.Contains(body, "service starting") || !strings.Contains(body, `http-equiv="refresh"`) {
			t.Fatalf("got %d %q, want the self-reloading starting page", rec.Code, body)
		}
	})

	t.Run("Given a workspace without a service, when the router refuses twice, assert that the plain waking page shows without a hold", func(t *testing.T) {
		e := newEnv(t)
		e.router.refuse.Store(1000)

		rec := e.do("GET", wsHost, "/", nil, nil)

		if body := rec.Body.String(); rec.Code != http.StatusServiceUnavailable || !strings.Contains(body, "waking up") || strings.Contains(body, "refresh") {
			t.Fatalf("got %d %q, want the plain waking page", rec.Code, body)
		}
		if n := len(e.router.seen()); n != 2 {
			t.Fatalf("router saw %d CONNECTs, want 2", n)
		}
	})

	closed := func(e *env) {
		e.devHandler.Store(http.Handler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hj, _ := w.(http.Hijacker)
			c, _, _ := hj.Hijack()
			_ = c.Close()
		})))
	}
	scenarios := []struct {
		name    string
		service bool
		method  string
		want    int
	}{
		{"Given a workspace that declares a service, when a GET's tunnel closes before a response, assert that the starting page shows", true, "GET", http.StatusServiceUnavailable},
		{"Given a workspace that declares a service, when a POST's tunnel closes before a response, assert that its unknown outcome is reported", true, "POST", http.StatusBadGateway},
		{"Given a workspace without a service, when a GET's tunnel closes before a response, assert that its unknown outcome is reported", false, "GET", http.StatusBadGateway},
	}
	for _, s := range scenarios {
		t.Run(s.name, func(t *testing.T) {
			e := newEnv(t)
			if s.service {
				e.declareService("ws1")
			}
			closed(e)

			rec := e.do(s.method, wsHost, "/", nil, nil)

			if rec.Code != s.want {
				t.Fatalf("got %d %q, want %d", rec.Code, rec.Body.String(), s.want)
			}
		})
	}
}
