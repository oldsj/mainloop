package app_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/oldsj/mainloop/server/internal/api"
)

func TestProjectPreviewPorts(t *testing.T) {
	t.Run("Given an imported project, when the owner sets and then clears its preview ports, assert that each read returns the stored ports", func(t *testing.T) {
		h, _ := projectServer(t, false)
		p := importProject(t, h, "oldsj/mainloop")
		path := "/projects/" + p.Id + "/preview-ports"
		var v api.ProjectPreviewPorts

		r := send(h, "GET", path, "", nil)
		strict(t, r.body, &v)
		if r.status != 200 || v.Ports == nil || len(v.Ports) != 0 {
			t.Fatalf("initial: %d %s, want no ports", r.status, r.body)
		}
		r = send(h, "PUT", path, `{"ports":[{"name":"web","number":3000}]}`, nil)
		strict(t, r.body, &v)
		want := []api.WorkspacePort{{Name: "web", Number: 3000}}
		if r.status != 200 || !slices.Equal(v.Ports, want) {
			t.Fatalf("put: %d %s", r.status, r.body)
		}
		r = send(h, "GET", path, "", nil)
		strict(t, r.body, &v)
		if !slices.Equal(v.Ports, want) {
			t.Fatalf("read back: %s", r.body)
		}
		r = send(h, "PUT", path, `{"ports":[]}`, nil)
		strict(t, r.body, &v)
		if r.status != 200 || v.Ports == nil || len(v.Ports) != 0 {
			t.Fatalf("clear: %d %s", r.status, r.body)
		}
	})

	scenarios := []struct {
		name string
		body string
	}{
		{"Given an imported project, when the owner omits the ports, assert that it is refused", `{}`},
		{"Given an imported project, when the owner sends a badly named port, assert that it is refused", `{"ports":[{"name":"Web","number":3000}]}`},
		{"Given an imported project, when the owner sends port 0, assert that it is refused", `{"ports":[{"name":"web","number":0}]}`},
		{"Given an imported project, when the owner sends two ports with one number, assert that it is refused", `{"ports":[{"name":"web","number":3000},{"name":"api","number":3000}]}`},
		{"Given an imported project, when the owner sends two ports with one name, assert that it is refused", `{"ports":[{"name":"web","number":3000},{"name":"web","number":3001}]}`},
		{"Given an imported project, when the owner sends 17 ports, assert that it is refused", `{"ports":[` + seventeenPorts() + `]}`},
	}
	for _, s := range scenarios {
		t.Run(s.name, func(t *testing.T) {
			h, _ := projectServer(t, false)
			p := importProject(t, h, "oldsj/mainloop")
			path := "/projects/" + p.Id + "/preview-ports"
			send(h, "PUT", path, `{"ports":[{"name":"web","number":8080}]}`, nil)

			r := send(h, "PUT", path, s.body, nil)

			if r.status != 422 {
				t.Fatalf("got %d %s, want 422", r.status, r.body)
			}
			var v api.ProjectPreviewPorts
			strict(t, send(h, "GET", path, "", nil).body, &v)
			if !slices.Equal(v.Ports, []api.WorkspacePort{{Name: "web", Number: 8080}}) {
				t.Fatalf("ports after a refused write = %+v, want them unchanged", v)
			}
		})
	}

	t.Run("Given no such project, when the owner reads or writes its preview ports, assert that both are not found", func(t *testing.T) {
		h, _ := projectServer(t, false)

		get := send(h, "GET", "/projects/nope/preview-ports", "", nil)
		put := send(h, "PUT", "/projects/nope/preview-ports", `{"ports":[]}`, nil)

		if get.status != 404 || put.status != 404 {
			t.Fatalf("get %d, put %d; want 404 for both", get.status, put.status)
		}
	})
}

func seventeenPorts() string {
	ports := make([]string, 17)
	for i := range ports {
		ports[i] = fmt.Sprintf(`{"name":"p%d","number":%d}`, i, 3000+i)
	}
	return strings.Join(ports, ",")
}
