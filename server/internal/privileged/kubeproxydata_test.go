package privileged

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Postgres must never be lost: whatever the executor is configured with, no kubectl or command.exec
// run execs into, attaches to, port-forwards to, changes or deletes the pods, volume claims and
// CloudNativePG objects of prod Mainloop's namespace, or of a namespace added to the guard.
func TestKubeProxyGuardsTheDataNamespaces(t *testing.T) {
	stream := map[string]string{"Connection": "Upgrade", "Upgrade": "SPDY/3.1"}
	for _, mode := range []struct {
		name        string
		portForward bool
	}{{"kubectl", false}, {"command.exec sidecar", true}} {
		t.Run(mode.name, func(t *testing.T) {
			api := newRecorder(t, true)
			cfg := api.config()
			cfg.BearerToken = proxyRealToken
			p, err := newKubeProxyFor(cfg, proxyOwnNS, false, []string{"mainloop-toolbox"}, mode.portForward, []string{"prod-db", "", "mainloop"})
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(p.data, ","); got != "mainloop,prod-db" {
				t.Fatalf("data namespaces = %q", got)
			}
			srv := httptest.NewServer(p)
			t.Cleanup(srv.Close)
			for _, ns := range []string{"mainloop", "prod-db"} {
				base := "/api/v1/namespaces/" + ns
				for _, c := range []proxyCase{
					{method: "GET", path: base + "/pods/main-db-1/exec", header: stream},
					{method: "POST", path: base + "/pods/main-db-1/exec?command=psql"},
					{method: "GET", path: base + "/pods/main-db-1/attach", header: stream},
					{method: "GET", path: base + "/pods/main-db-1/portforward", header: stream},
					{method: "POST", path: base + "/pods/main-db-1/portforward"},
					{method: "DELETE", path: base + "/pods/main-db-1"},
					{method: "DELETE", path: base + "/pods"},
					{method: "POST", path: base + "/pods/main-db-1/eviction", ctype: "application/json", body: `{}`},
					{method: "PATCH", path: base + "/pods/main-db-1/ephemeralcontainers", ctype: "application/strategic-merge-patch+json", body: `{}`},
					{method: "PATCH", path: base + "/pods/main-db-1", ctype: "application/merge-patch+json", body: `{}`},
					{method: "POST", path: base + "/pods", ctype: "application/json", body: `{}`},
					{method: "DELETE", path: base + "/persistentvolumeclaims/main-db-1"},
					{method: "DELETE", path: base + "/persistentvolumeclaims"},
					{method: "PATCH", path: base + "/persistentvolumeclaims/main-db-1", ctype: "application/merge-patch+json", body: `{}`},
					{method: "DELETE", path: "/apis/postgresql.cnpg.io/v1/namespaces/" + ns + "/clusters/main-db"},
					{method: "PATCH", path: "/apis/postgresql.cnpg.io/v1/namespaces/" + ns + "/clusters/main-db", ctype: "application/merge-patch+json", body: `{"spec":{"instances":0}}`},
					{method: "DELETE", path: "/apis/postgresql.cnpg.io/v1/namespaces/" + ns + "/backups/b1"},
					{method: "DELETE", path: "/apis/barmancloud.cnpg.io/v1/namespaces/" + ns + "/objectstores/store"},
					{method: "DELETE", path: "/api/v1/namespaces/" + ns},
					{method: "PATCH", path: "/api/v1/namespaces/" + ns + "/finalize", ctype: "application/merge-patch+json", body: `{}`},
					{method: "GET", path: base + "/services/main-db-rw/portforward", header: stream},
				} {
					if code, body := send(t, srv.URL, p.runToken, c); code != http.StatusForbidden || !strings.Contains(body, "database namespace") {
						t.Errorf("%s %s %v = %d %s", c.method, c.path, c.header, code, body)
					}
				}
			}
			if got := api.all(); len(got) != 0 {
				t.Errorf("guarded requests reached the API server: %+v", got)
			}
			// A PersistentVolume's namespace is not in its path, so none is deleted, in any namespace.
			for _, c := range []proxyCase{
				{method: "DELETE", path: "/api/v1/persistentvolumes/pvc-1234"},
				{method: "DELETE", path: "/api/v1/persistentvolumes"},
			} {
				if code, _ := send(t, srv.URL, p.runToken, c); code != http.StatusForbidden {
					t.Errorf("%s %s = %d", c.method, c.path, code)
				}
			}
			// What stays open: reads (logs and the cluster's status included), and writes to other
			// namespaces and to the data namespaces' other objects.
			for _, c := range []proxyCase{
				{method: "GET", path: "/api/v1/namespaces/mainloop/pods"},
				{method: "GET", path: "/api/v1/namespaces/mainloop/pods/main-db-1/log"},
				{method: "GET", path: "/api/v1/namespaces/mainloop/persistentvolumeclaims"},
				{method: "GET", path: "/apis/postgresql.cnpg.io/v1/namespaces/mainloop/clusters/main-db"},
				{method: "GET", path: "/api/v1/namespaces/mainloop"},
				{method: "GET", path: "/api/v1/persistentvolumes"},
				{method: "GET", path: "/api/v1/pods"},
				{method: "GET", path: "/api/v1/namespaces/mainloop/pods?watch=true"},
				{method: "DELETE", path: "/api/v1/namespaces/widgets/pods/api-1"},
				{method: "DELETE", path: "/api/v1/namespaces/widgets/persistentvolumeclaims/data"},
				{method: "DELETE", path: "/apis/postgresql.cnpg.io/v1/namespaces/widgets/clusters/scratch"},
				{method: "GET", path: "/api/v1/namespaces/widgets/pods/api-1/exec", header: stream},
				{method: "PATCH", path: "/apis/apps/v1/namespaces/mainloop/deployments/mainloop/scale", ctype: "application/merge-patch+json", body: `{}`},
				{method: "DELETE", path: "/api/v1/namespaces/mainloop/configmaps/old"},
			} {
				c := c
				if c.header["Upgrade"] != "" && !mode.portForward && !strings.HasSuffix(c.path, "/exec") {
					continue
				}
				if code, body := send(t, srv.URL, p.runToken, c); code != http.StatusOK {
					t.Errorf("%s %s = %d %s", c.method, c.path, code, body)
				}
			}
		})
	}
}

// The floor holds with nothing configured: prod's namespace is guarded and an extra name is added
// once.
func TestDataNamespacesAlwaysIncludeProd(t *testing.T) {
	if got := strings.Join(DataNamespaces(nil), ","); got != DataNamespace {
		t.Errorf("DataNamespaces(nil) = %q", got)
	}
	if got := strings.Join(DataNamespaces([]string{"a", "a", "mainloop"}), ","); got != "mainloop,a" {
		t.Errorf("DataNamespaces = %q", got)
	}
}
