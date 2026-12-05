package ownerinstructions_test

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/oldsj/mainloop/server/internal/ownerinstructions"
	"github.com/oldsj/mainloop/server/internal/testdb"
)

func TestMain(m *testing.M) { os.Exit(testdb.Main(m)) }

const owner = "owner-1"

func TestInstructionsAreVersionedAndConflictChecked(t *testing.T) {
	db := testdb.New(t)
	svc := &ownerinstructions.Service{Pool: db.Pool, OwnerID: owner}
	ctx := context.Background()

	in, err := svc.Instructions(ctx)
	if err != nil || in.Version != 0 || in.Text != "" || in.UpdatedAt != nil {
		t.Fatalf("unset = %+v, %v", in, err)
	}
	v1, err := svc.Set(ctx, "  Report evidence, not claims.\n", 0)
	if err != nil || v1.Version != 1 || v1.Text != "Report evidence, not claims." || v1.UpdatedAt == nil {
		t.Fatalf("v1 = %+v, %v", v1, err)
	}
	// A save from a stale read is refused and changes nothing.
	if _, err := svc.Set(ctx, "other", 0); !errors.Is(err, ownerinstructions.ErrVersionConflict) {
		t.Fatalf("stale save: %v", err)
	}
	// The same text again keeps the version.
	if same, err := svc.Set(ctx, "Report evidence, not claims.", 1); err != nil || same.Version != 1 {
		t.Fatalf("same = %+v, %v", same, err)
	}
	// Another owner's instructions are their own.
	if other, err := (&ownerinstructions.Service{Pool: db.Pool, OwnerID: "someone-else"}).Instructions(ctx); err != nil || other.Version != 0 {
		t.Fatalf("another owner = %+v, %v", other, err)
	}
	if v2, err := svc.Set(ctx, "", 1); err != nil || v2.Version != 2 || v2.Text != "" {
		t.Fatalf("clear = %+v, %v", v2, err)
	}
	if cur, err := svc.Instructions(ctx); err != nil || cur.Version != 2 || ownerinstructions.Section(cur) != "" {
		t.Fatalf("cleared = %+v, %v", cur, err)
	}
}

func TestInstructionsRefuseTextNoBriefShouldCarry(t *testing.T) {
	svc := &ownerinstructions.Service{Pool: testdb.New(t).Pool, OwnerID: owner}
	ctx := context.Background()
	for name, c := range map[string]struct {
		text string
		want error
	}{
		"too long":   {strings.Repeat("x", ownerinstructions.MaxBytes+1), ownerinstructions.ErrTooLarge},
		"NUL":        {"a\x00b", ownerinstructions.ErrInvalidText},
		"not UTF-8":  {"a\xffb", ownerinstructions.ErrInvalidText},
		"secret":     {"export DEPLOY_API_TOKEN=" + strings.Repeat("aB3dE5gH7j", 2), ownerinstructions.ErrSecret},
		"at the cap": {strings.Repeat("x", ownerinstructions.MaxBytes), nil},
	} {
		t.Run(name, func(t *testing.T) {
			cur, err := svc.Instructions(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := svc.Set(ctx, c.text, cur.Version); !errors.Is(err, c.want) {
				t.Fatalf("err = %v, want %v", err, c.want)
			}
		})
	}
}

func TestSectionNamesTheVersionAndThePrecedence(t *testing.T) {
	got := ownerinstructions.Section(ownerinstructions.Instructions{Version: 3, Text: "Report evidence, not claims."})
	want := "## Owner instructions (v3)\n" +
		"The owner's standing instructions for every agent in every project. Follow them unless the assigned work, " +
		"the project's instructions or memory, or the owner memory below say otherwise.\n\nReport evidence, not claims.\n"
	if got != want {
		t.Fatalf("section = %q\nwant %q", got, want)
	}
	if ownerinstructions.Section(ownerinstructions.Instructions{}) != "" {
		t.Fatal("no instructions render a section")
	}
}
