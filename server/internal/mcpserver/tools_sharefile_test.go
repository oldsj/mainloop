package mcpserver_test

import (
	"context"
	"encoding/base64"
	"slices"
	"strings"
	"testing"

	"github.com/oldsj/mainloop/server/internal/agentauth/authtest"
	"github.com/oldsj/mainloop/server/internal/db/dbq"
	"github.com/oldsj/mainloop/server/internal/db/dbstate"
)

func TestShareFileIsEveryLiveAgentsTool(t *testing.T) {
	h := newScreenshotHarness(t, &fakeBrowser{}, false, 0)
	for _, a := range []authtest.Agent{
		{Role: dbstate.RoleMain, Grant: dbstate.GrantCoordination},
		{Role: dbstate.RoleAgent, Grant: dbstate.GrantWorkspace},
	} {
		if !slices.Contains(h.list(t, ordinary, h.env.Seed(t, a).Token), "share_file") {
			t.Errorf("%s/%s does not list share_file", a.Role, a.Grant)
		}
	}
}

func TestShareFileStoresTheFileForTheOwnerAndReplaysByRequestID(t *testing.T) {
	h := newScreenshotHarness(t, &fakeBrowser{}, false, 0)
	ws := h.env.Seed(t, authtest.Agent{Role: dbstate.RoleAgent, Grant: dbstate.GrantWorkspace})
	args := map[string]any{"request_id": "share-1", "name": "sales.csv", "media_type": "text/csv", "content": "item,units\nrye,25\n"}

	_, r := h.call(ordinary, ws.Token, "share_file", args)
	if r.Result.IsError {
		t.Fatalf("share_file = %q", r.text())
	}
	id, _ := r.Result.StructuredContent["file_id"].(string)
	f, err := dbq.New(h.env.Pool).GetMessageFile(context.Background(), dbq.GetMessageFileParams{ID: id, SessionID: ws.SessionID})
	if err != nil || f.Name != "sales.csv" || string(f.Data) != "item,units\nrye,25\n" || f.Direction != "to_owner" {
		t.Fatalf("stored %+v, %v", f, err)
	}

	_, again := h.call(ordinary, ws.Token, "share_file", args)
	if again.Result.IsError || again.Result.StructuredContent["replayed"] != true || again.Result.StructuredContent["file_id"] != id {
		t.Errorf("replay = %v %q", again.Result.StructuredContent, again.text())
	}
	args["content"] = "something else"
	if _, r := h.call(ordinary, ws.Token, "share_file", args); !r.Result.IsError || !strings.HasPrefix(r.text(), "[validation]") {
		t.Errorf("changed replay = %v %q", r.Result.IsError, r.text())
	}
}

func TestShareFileTakesBase64AndRefusesWhatItShould(t *testing.T) {
	h := newScreenshotHarness(t, &fakeBrowser{}, false, 0)
	ws := h.env.Seed(t, authtest.Agent{Role: dbstate.RoleAgent, Grant: dbstate.GrantWorkspace})
	pdf := base64.StdEncoding.EncodeToString([]byte("%PDF-1.4\n% fictional\n%%EOF\n"))
	if _, r := h.call(ordinary, ws.Token, "share_file", map[string]any{
		"request_id": "pdf", "name": "menu.pdf", "media_type": "application/pdf", "content": pdf, "encoding": "base64",
	}); r.Result.IsError {
		t.Fatalf("base64 pdf = %q", r.text())
	}
	cases := map[string]map[string]any{
		"bad base64":      {"request_id": "a", "name": "a.pdf", "media_type": "application/pdf", "content": "!!!", "encoding": "base64"},
		"an executable":   {"request_id": "b", "name": "a.sh", "media_type": "application/x-sh", "content": "echo hi"},
		"a path":          {"request_id": "c", "name": "../a.txt", "media_type": "text/plain", "content": "x"},
		"over 1 MiB":      {"request_id": "d", "name": "a.txt", "media_type": "text/plain", "content": strings.Repeat("x", 1<<20+1)},
		"an unknown mode": {"request_id": "e", "name": "a.txt", "media_type": "text/plain", "content": "x", "encoding": "rot13"},
	}
	for name, args := range cases {
		if _, r := h.call(ordinary, ws.Token, "share_file", args); !r.Result.IsError {
			t.Errorf("%s was accepted", name)
		}
	}
	var n int
	if err := h.env.Pool.QueryRow(context.Background(), `SELECT count(*) FROM message_files`).Scan(&n); err != nil || n != 1 {
		t.Errorf("%d files stored, want only the PDF; %v", n, err)
	}
}
