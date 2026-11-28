package sessionfiles_test

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/oldsj/mainloop/server/internal/db/dbq"
	"github.com/oldsj/mainloop/server/internal/sessionfiles"
	"github.com/oldsj/mainloop/server/internal/testdb"
)

func TestMain(m *testing.M) { os.Exit(testdb.Main(m)) }

const (
	owner   = "owner-1"
	session = "sess-1"
)

func newPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := testdb.New(t).Pool
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO sessions (id, user_id, title, description, prompt) VALUES ($1, $2, 't', 'd', 'p')`, session, owner); err != nil {
		t.Fatal(err)
	}
	return pool
}

func TestCleanName(t *testing.T) {
	for _, bad := range []string{"", "  ", ".", "..", "a/b", `a\b`, "a\x00b", "a\nb", "a\tb", strings.Repeat("x", sessionfiles.MaxNameRunes+1)} {
		if _, err := sessionfiles.CleanName(bad); !errors.Is(err, sessionfiles.ErrInvalid) {
			t.Errorf("CleanName(%q) = %v, want ErrInvalid", bad, err)
		}
	}
	got, err := sessionfiles.CleanName("  Quarterly report (final).csv ")
	if err != nil || got != "Quarterly report (final).csv" {
		t.Errorf("CleanName = %q, %v", got, err)
	}
}

func TestShareStoresTheFileWithAnAssistantMessageAndPublishesAnEvent(t *testing.T) {
	pool := newPool(t)
	ctx := context.Background()
	got, err := sessionfiles.Share(ctx, pool, owner, session, "req-1", "notes.md", "text/markdown", []byte("# Notes\nfictional\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got.Replayed || got.ID == "" || got.MessageID == "" {
		t.Fatalf("shared %+v", got)
	}
	f, err := dbq.New(pool).GetMessageFile(ctx, dbq.GetMessageFileParams{ID: got.ID, SessionID: session})
	if err != nil || f.Direction != sessionfiles.ToOwner || string(f.Data) != "# Notes\nfictional\n" || *f.MessageID != got.MessageID {
		t.Fatalf("stored %+v, %v", f, err)
	}
	var role string
	if err := pool.QueryRow(ctx, `SELECT role FROM session_messages WHERE id = $1`, got.MessageID).Scan(&role); err != nil || role != "assistant" {
		t.Fatalf("message role %q, %v", role, err)
	}
	var events int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM events WHERE type = 'session:message'`).Scan(&events); err != nil || events != 1 {
		t.Fatalf("session:message events = %d, %v", events, err)
	}
}

func TestShareIsIdempotentPerRequestIDAndRefusesAChangedReplay(t *testing.T) {
	pool := newPool(t)
	ctx := context.Background()
	first, err := sessionfiles.Share(ctx, pool, owner, session, "req-1", "a.txt", "text/plain", []byte("one"))
	if err != nil {
		t.Fatal(err)
	}
	again, err := sessionfiles.Share(ctx, pool, owner, session, "req-1", "a.txt", "text/plain", []byte("one"))
	if err != nil || !again.Replayed || again.ID != first.ID || again.MessageID != first.MessageID {
		t.Fatalf("replay = %+v, %v", again, err)
	}
	if _, err := sessionfiles.Share(ctx, pool, owner, session, "req-1", "a.txt", "text/plain", []byte("different")); !errors.Is(err, sessionfiles.ErrConflict) {
		t.Fatalf("changed replay: got %v", err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM message_files`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("%d files after a replay, %v", n, err)
	}
}

func TestShareRefusesAnotherOwnersSessionAndBadFiles(t *testing.T) {
	pool := newPool(t)
	ctx := context.Background()
	if _, err := sessionfiles.Share(ctx, pool, "someone-else", session, "r", "a.txt", "text/plain", []byte("x")); !errors.Is(err, sessionfiles.ErrNotFound) {
		t.Errorf("another owner: got %v", err)
	}
	if _, err := sessionfiles.Share(ctx, pool, owner, "no-such", "r", "a.txt", "text/plain", []byte("x")); !errors.Is(err, sessionfiles.ErrNotFound) {
		t.Errorf("unknown session: got %v", err)
	}
	big := make([]byte, sessionfiles.MaxShareBytes+1)
	for name, c := range map[string]struct {
		file, mt string
		data     []byte
	}{
		"too large":        {"a.txt", "text/plain", big},
		"empty":            {"a.txt", "text/plain", nil},
		"an executable":    {"a.sh", "application/x-sh", []byte("echo hi")},
		"a path as a name": {"../a.txt", "text/plain", []byte("x")},
	} {
		if _, err := sessionfiles.Share(ctx, pool, owner, session, "r-"+name, c.file, c.mt, c.data); !errors.Is(err, sessionfiles.ErrInvalid) {
			t.Errorf("%s: got %v, want ErrInvalid", name, err)
		}
	}
}

func TestShareStopsAtTheSessionsLimit(t *testing.T) {
	pool := newPool(t)
	ctx := context.Background()
	for i := 0; i < sessionfiles.MaxShared; i++ {
		if _, err := sessionfiles.Share(ctx, pool, owner, session, "r"+string(rune('A'+i%26))+string(rune('a'+i/26)), "a.txt", "text/plain", []byte("x")); err != nil {
			t.Fatalf("share %d: %v", i, err)
		}
	}
	if _, err := sessionfiles.Share(ctx, pool, owner, session, "one-too-many", "a.txt", "text/plain", []byte("x")); !errors.Is(err, sessionfiles.ErrInvalid) {
		t.Fatalf("over the limit: got %v", err)
	}
}
