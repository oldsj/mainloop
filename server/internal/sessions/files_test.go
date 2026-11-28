package sessions_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/oldsj/mainloop/server/internal/api"
	"github.com/oldsj/mainloop/server/internal/apierr"
	"github.com/oldsj/mainloop/server/internal/db/dbq"
	"github.com/oldsj/mainloop/server/internal/db/dbstate"
	"github.com/oldsj/mainloop/server/internal/sessionfiles"
	"github.com/oldsj/mainloop/server/internal/sessions"
)

// fictional files: a quarterly sheet for a made-up bakery, and the minimum a PDF needs to be one.
const (
	bakeryCSV = "item,units\nsourdough,40\nrye,25\n"
	fakePDF   = "%PDF-1.4\n% fictional bakery menu\n%%EOF\n"
)

func TestUploadFileValidatesNameTypeAndSize(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	main := e.mainID()
	cases := []struct {
		name, file, mediaType string
		data                  []byte
	}{
		{"unsupported type", "a.svg", "image/svg+xml", []byte("<svg/>")},
		{"empty file", "a.txt", "text/plain", nil},
		{"too large", "big.txt", "text/plain", make([]byte, sessionfiles.MaxBytes+1)},
		{"a path as the name", "../etc/passwd", "text/plain", []byte("x")},
		{"a line break in the name", "a\nb.txt", "text/plain", []byte("x")},
		{"no name", "  ", "text/plain", []byte("x")},
	}
	for _, c := range cases {
		if _, err := e.svc.UploadFile(ctx, main, c.file, c.mediaType, c.data); !errors.Is(err, sessions.ErrInvalid) {
			t.Errorf("%s: got %v, want ErrInvalid", c.name, err)
		}
	}
	if _, err := e.svc.UploadFile(ctx, "no-such-session", "a.txt", "text/plain", []byte("x")); !errors.Is(err, sessions.ErrNotFound) {
		t.Errorf("unknown session: got %v", err)
	}
	ref, err := e.svc.UploadFile(ctx, main, "sales.csv", "text/csv", []byte(bakeryCSV))
	if err != nil {
		t.Fatal(err)
	}
	if ref.ID == "" || ref.Name != "sales.csv" || ref.MediaType != "text/csv" || ref.SizeBytes != len(bakeryCSV) {
		t.Fatalf("ref %+v", ref)
	}
}

func TestUploadFileCapsWhatIsWaitingToBeSent(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	main := e.mainID()
	for i := 0; i < sessionfiles.MaxUnclaimed; i++ {
		if _, err := e.svc.UploadFile(ctx, main, "a.txt", "text/plain", []byte("x")); err != nil {
			t.Fatalf("upload %d: %v", i, err)
		}
	}
	if _, err := e.svc.UploadFile(ctx, main, "a.txt", "text/plain", []byte("x")); !errors.Is(err, sessions.ErrInvalid) {
		t.Fatalf("over the cap: got %v", err)
	}
	// An upload nobody claimed within a day is dropped the next time the session uploads.
	if _, err := e.pool.Exec(ctx, `UPDATE message_files SET created_at = now() - interval '2 days'`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.UploadFile(ctx, main, "a.txt", "text/plain", []byte("x")); err != nil {
		t.Fatalf("after the stale ones expired: %v", err)
	}
}

func TestMainSendClaimsFilesAndAFileAloneIsEnough(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	ref, err := e.svc.UploadFile(ctx, e.mainID(), "sales.csv", "text/csv", []byte(bakeryCSV))
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.NewString()
	if _, err := e.svc.SendWithAttachments(ctx, id, "", "", sessions.Attachments{FileIDs: []string{ref.ID}}); err != nil {
		t.Fatal(err)
	}
	rows, err := dbq.New(e.pool).ListMessageFilesByMessage(ctx, id)
	if err != nil || len(rows) != 1 || rows[0].Name != "sales.csv" {
		t.Fatalf("claimed files %v, %v", rows, err)
	}
	// The same send again claims nothing twice and is not refused.
	if _, err := e.svc.SendWithAttachments(ctx, id, "", "", sessions.Attachments{FileIDs: []string{ref.ID}}); err != nil {
		t.Fatalf("repeat: %v", err)
	}
	// Another message cannot take a file a message already holds.
	if _, err := e.svc.SendWithAttachments(ctx, uuid.NewString(), "", "again", sessions.Attachments{FileIDs: []string{ref.ID}}); !errors.Is(err, sessions.ErrInvalid) {
		t.Fatalf("claimed file taken again: got %v", err)
	}
	// An empty message with no file is still refused.
	if _, err := e.svc.SendWithAttachments(ctx, uuid.NewString(), "", " ", sessions.Attachments{}); !errors.Is(err, sessions.ErrInvalid) {
		t.Fatalf("empty: got %v", err)
	}
}

func TestSendRefusesAnUnknownFileAndTooManyFiles(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	if _, err := e.svc.SendWithAttachments(ctx, uuid.NewString(), "", "hi", sessions.Attachments{FileIDs: []string{"no-such-file"}}); !errors.Is(err, sessions.ErrInvalid) {
		t.Fatalf("unknown file: got %v", err)
	}
	ids := make([]string, sessionfiles.MaxPerMessage+1)
	for i := range ids {
		ids[i] = uuid.NewString()
	}
	if _, err := e.svc.SendWithAttachments(ctx, uuid.NewString(), "", "many", sessions.Attachments{FileIDs: ids}); !errors.Is(err, sessions.ErrInvalid) {
		t.Fatalf("too many files: got %v", err)
	}
	// A refused send leaves nothing behind: no message was recorded.
	var n int
	if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM session_messages WHERE content IN ('hi', 'many')`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("%d messages recorded by refused sends, %v", n, err)
	}
}

func TestAWorkerSessionSendClaimsFilesToo(t *testing.T) {
	e := newEnv(t)
	e.withProviders()
	ctx := context.Background()
	sid := e.newSession("start")
	other := e.newSession("another")
	ref, err := e.svc.UploadFile(ctx, sid, "menu.pdf", "application/pdf", []byte(fakePDF))
	if err != nil {
		t.Fatal(err)
	}
	// A file uploaded to one session cannot ride a message to another.
	if _, err := e.svc.SendToWith(ctx, sessions.SourceUser, other, uuid.NewString(), "see this", sessions.SendOptions{FileIDs: []string{ref.ID}}); !errors.Is(err, sessions.ErrInvalid) {
		t.Fatalf("another session's upload: got %v", err)
	}
	mid := uuid.NewString()
	// A steer is never a file send, even when asked for.
	sent, err := e.svc.SendToWith(ctx, sessions.SourceUser, sid, mid, "see this", sessions.SendOptions{FileIDs: []string{ref.ID}, Steer: true})
	if err != nil {
		t.Fatal(err)
	}
	if sent.Steered {
		t.Fatal("a message with files was sent as a steer")
	}
	rows, err := dbq.New(e.pool).ListMessageFilesByMessage(ctx, mid)
	if err != nil || len(rows) != 1 {
		t.Fatalf("claimed files %v, %v", rows, err)
	}
}

// TestTheAgentGetsAttachedFiles runs the real delivery loop: a small text file is written into the
// turn's text, a PDF goes as a file part, and a message with only a file is delivered.
func TestTheAgentGetsAttachedFiles(t *testing.T) {
	log := &sentLog{}
	e := newEnv(t, carryOpt(t, 0, log))
	e.run()
	ctx := context.Background()
	csv, err := e.svc.UploadFile(ctx, e.mainID(), "sales.csv", "text/csv", []byte(bakeryCSV))
	if err != nil {
		t.Fatal(err)
	}
	pdf, err := e.svc.UploadFile(ctx, e.mainID(), "menu.pdf", "application/pdf", []byte(fakePDF))
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.NewString()
	if _, err := e.svc.SendWithAttachments(ctx, id, "", "", sessions.Attachments{FileIDs: []string{csv.ID, pdf.ID}}); err != nil {
		t.Fatal(err)
	}
	if d := e.waitState(id, dbstate.DeliveryCompleted); deref(d.Detail) != "" {
		t.Fatalf("delivery detail %q", deref(d.Detail))
	}
	got := log.last(t)
	for _, want := range []string{"sales.csv (text/csv, 31 bytes)", "sourdough,40", "menu.pdf (application/pdf"} {
		if !strings.Contains(got.Text, want) {
			t.Errorf("turn text lacks %q:\n%s", want, got.Text)
		}
	}
	if strings.Contains(got.Text, "%PDF") {
		t.Error("the PDF's bytes were written into the text")
	}
	if len(got.Files) != 1 || got.Files[0] != "menu.pdf (application/pdf)" {
		t.Errorf("file parts = %v, want the PDF only", got.Files)
	}
}

func TestFilesShowInTheConversationAndDownloadOverHTTPShape(t *testing.T) {
	e := newEnv(t)
	a := e.API()
	ctx := context.Background()
	main := e.mainID()

	up, err := a.UploadSessionFile(ctx, api.UploadSessionFileRequestObject{
		SessionId: main, Body: &api.SessionFileUpload{Name: "sales.csv", MediaType: "text/csv", Data: []byte(bakeryCSV)},
	})
	if err != nil {
		t.Fatal(err)
	}
	ref := api.SessionFileRef(up.(api.UploadSessionFile200JSONResponse))
	if ref.Id == "" || ref.Name != "sales.csv" || ref.SizeBytes != len(bakeryCSV) {
		t.Fatalf("upload response %+v", ref)
	}
	// Before a message claims it, nothing serves it back.
	_, err = a.GetSessionFile(ctx, api.GetSessionFileRequestObject{SessionId: main, FileId: ref.Id})
	if apierr.StatusOf(err) != 404 {
		t.Fatalf("unclaimed upload: got %v", err)
	}
	sent, err := a.SendMessage(ctx, api.SendMessageRequestObject{Body: &api.ChatRequest{Message: "totals?", FileIds: &[]string{ref.Id}}})
	if err != nil {
		t.Fatal(err)
	}
	chat := api.ChatResponse(sent.(api.SendMessage200JSONResponse))
	conv, err := a.GetConversation(ctx, api.GetConversationRequestObject{ConversationId: chat.ConversationId})
	if err != nil {
		t.Fatal(err)
	}
	msgs := api.ConversationResponse(conv.(api.GetConversation200JSONResponse)).Messages
	if len(msgs) != 1 || msgs[0].Files == nil || len(*msgs[0].Files) != 1 {
		t.Fatalf("messages %+v", msgs)
	}
	f := (*msgs[0].Files)[0]
	if f.Id != ref.Id || f.Name != "sales.csv" || f.Direction != api.MessageFileDirection(sessionfiles.ToAgent) {
		t.Fatalf("message file %+v", f)
	}
	got, err := a.GetSessionFile(ctx, api.GetSessionFileRequestObject{SessionId: main, FileId: ref.Id})
	if err != nil {
		t.Fatal(err)
	}
	content := api.SessionFileContent(got.(api.GetSessionFile200JSONResponse))
	if string(content.Data) != bakeryCSV || content.MediaType != "text/csv" {
		t.Fatalf("content %+v", content)
	}
	// Another session cannot fetch it by id.
	e.withProviders()
	other := e.newSession("elsewhere")
	if _, err := a.GetSessionFile(ctx, api.GetSessionFileRequestObject{SessionId: other, FileId: ref.Id}); apierr.StatusOf(err) != 404 {
		t.Fatalf("another session's file: got %v", err)
	}
}

func TestUploadSessionFileMapsRefusalsToTheContractStatuses(t *testing.T) {
	e := newEnv(t)
	a := e.API()
	ctx := context.Background()
	_, err := a.UploadSessionFile(ctx, api.UploadSessionFileRequestObject{
		SessionId: e.mainID(), Body: &api.SessionFileUpload{Name: "x.svg", MediaType: "text/plain", Data: nil},
	})
	if apierr.StatusOf(err) != 422 {
		t.Fatalf("empty file: got %v", err)
	}
	_, err = a.UploadSessionFile(ctx, api.UploadSessionFileRequestObject{
		SessionId: "no-such-session", Body: &api.SessionFileUpload{Name: "a.txt", MediaType: "text/plain", Data: []byte("x")},
	})
	if apierr.StatusOf(err) != 404 {
		t.Fatalf("unknown session: got %v", err)
	}
}
