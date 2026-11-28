package onepassword_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	op "github.com/1password/onepassword-sdk-go"

	"github.com/oldsj/mainloop/server/internal/onepassword"
	"github.com/oldsj/mainloop/server/internal/privileged"
)

type fakeAPI struct {
	vaults []op.VaultOverview
	items  map[string][]op.ItemOverview
	full   map[string]op.Item
	// created and put record what was written; putErr fails PutItem.
	created *[]op.ItemCreateParams
	put     *[]op.Item
	putErr  error
}

func (f fakeAPI) CreateItem(_ context.Context, p op.ItemCreateParams) (op.Item, error) {
	*f.created = append(*f.created, p)
	return op.Item{ID: "new", Title: p.Title, VaultID: p.VaultID, Category: p.Category, Fields: p.Fields, Tags: p.Tags, Version: 1}, nil
}

func (f fakeAPI) PutItem(_ context.Context, it op.Item) (op.Item, error) {
	if f.putErr != nil {
		return op.Item{}, f.putErr
	}
	*f.put = append(*f.put, it)
	it.Version++
	return it, nil
}

func (f fakeAPI) ListVaults(context.Context) ([]op.VaultOverview, error) { return f.vaults, nil }
func (f fakeAPI) ListItems(_ context.Context, v string) ([]op.ItemOverview, error) {
	return f.items[v], nil
}
func (f fakeAPI) GetItem(_ context.Context, _, id string) (op.Item, error) {
	it, ok := f.full[id]
	if !ok {
		return op.Item{}, errors.New("not found")
	}
	return it, nil
}

func fixture() fakeAPI {
	section := "sec-1"
	return fakeAPI{
		created: new([]op.ItemCreateParams), put: new([]op.Item),
		vaults: []op.VaultOverview{{ID: "v1", Title: "Apps"}, {ID: "v2", Title: "Twins"}, {ID: "v3", Title: "Twins"}},
		items: map[string][]op.ItemOverview{"v1": {
			{ID: "i1", Title: "widgets-db", State: op.ItemStateActive},
			{ID: "i2", Title: "old", State: op.ItemStateArchived},
			{ID: "i3", Title: "dup", State: op.ItemStateActive}, {ID: "i4", Title: "dup", State: op.ItemStateActive},
		}},
		full: map[string]op.Item{"i1": {
			ID: "i1", Title: "widgets-db", VaultID: "v1", Category: op.ItemCategoryDatabase, Version: 4,
			Sections: []op.ItemSection{{ID: section, Title: "Admin"}},
			Fields: []op.ItemField{
				{ID: "password", Title: "password", FieldType: op.ItemFieldTypeConcealed, Value: "fictional-value"},
				{ID: "f2", Title: "token", FieldType: op.ItemFieldTypeConcealed, Value: "t1", SectionID: &section},
				{ID: "f3", Title: "token", FieldType: op.ItemFieldTypeText, Value: "t2"},
			},
		}},
	}
}

// Given vault, item and field by title or id, Lookup returns metadata only; missing, archived
// and ambiguous names are ErrBadTarget with a message naming them.
func TestLookup(t *testing.T) {
	c := &onepassword.Client{API: fixture()}
	ctx := context.Background()
	m, err := c.Lookup(ctx, privileged.OPRef{Vault: "Apps", Item: "widgets-db", Field: "password"})
	if err != nil || m.ItemID != "i1" || m.Version != 4 || m.FieldType != "Concealed" || m.Empty {
		t.Fatalf("lookup = %+v, %v", m, err)
	}
	m, err = c.Lookup(ctx, privileged.OPRef{Vault: "v1", Item: "i1", Field: "f2"})
	if err != nil || m.Section != "Admin" || m.FieldTitle != "token" {
		t.Fatalf("lookup by id = %+v, %v", m, err)
	}
	for _, ref := range []privileged.OPRef{
		{Vault: "Nope", Item: "widgets-db", Field: "password"},
		{Vault: "Twins", Item: "widgets-db", Field: "password"},
		{Vault: "Apps", Item: "old", Field: "password"},
		{Vault: "Apps", Item: "dup", Field: "password"},
		{Vault: "Apps", Item: "widgets-db", Field: "token"},
		{Vault: "Apps", Item: "widgets-db", Field: "nope"},
	} {
		if _, err := c.Lookup(ctx, ref); !errors.Is(err, privileged.ErrBadTarget) {
			t.Errorf("%+v: err = %v", ref, err)
		} else if strings.Contains(err.Error(), "fictional-value") {
			t.Errorf("%+v: the error carries a value", ref)
		}
	}
}

// Value reads the field by id with the item's current version; a field that is gone is
// ErrBadTarget.
func TestValue(t *testing.T) {
	c := &onepassword.Client{API: fixture()}
	ctx := context.Background()
	m, err := c.Lookup(ctx, privileged.OPRef{Vault: "Apps", Item: "widgets-db", Field: "password"})
	if err != nil {
		t.Fatal(err)
	}
	got, v, err := c.Value(ctx, m)
	if err != nil || string(v) != "fictional-value" || got.Version != 4 {
		t.Fatalf("value = %+v %q %v", got, v, err)
	}
	m.FieldID = "gone"
	if _, _, err := c.Value(ctx, m); !errors.Is(err, privileged.ErrBadTarget) {
		t.Fatalf("err = %v", err)
	}
}

func writeFixture() fakeAPI {
	f := fixture()
	f.vaults = []op.VaultOverview{{ID: "v1", Title: "kubernetes"}}
	f.full["i1"] = op.Item{
		ID: "i1", Title: "widgets-db", VaultID: "v1", Category: op.ItemCategoryAPICredentials, Version: 4, Tags: []string{"x"},
		Fields: []op.ItemField{
			{ID: "password", Title: "password", FieldType: op.ItemFieldTypeConcealed, Value: "fictional-value"},
			{ID: "user", Title: "user", FieldType: op.ItemFieldTypeText, Value: "widgets"},
			{ID: "gone", Title: "gone", FieldType: op.ItemFieldTypeText, Value: "x"},
		},
	}
	return f
}

// Given the vault, Find returns an item's labels, types and public text, never a concealed value;
// a missing item is not found and a duplicated title is ErrBadTarget.
func TestFind(t *testing.T) {
	c := &onepassword.Client{API: writeFixture()}
	ctx := context.Background()
	got, found, err := c.Find(ctx, "kubernetes", "widgets-db")
	if err != nil || !found || got.ItemID != "i1" || got.Version != 4 || got.VaultTitle != "kubernetes" || len(got.Fields) != 3 {
		t.Fatalf("find = %+v, %v, %v", got, found, err)
	}
	if got.Public["user"] != "widgets" || got.Public["password"] != "" {
		t.Fatalf("public = %v: only public text may be kept", got.Public)
	}
	if _, found, err := c.Find(ctx, "kubernetes", "i1"); err != nil || !found {
		t.Fatalf("by id: %v, %v", found, err)
	}
	if _, found, err := c.Find(ctx, "kubernetes", "old"); err != nil || found {
		t.Fatalf("archived: %v, %v", found, err)
	}
	if _, _, err := c.Find(ctx, "kubernetes", "dup"); !errors.Is(err, privileged.ErrBadTarget) {
		t.Fatalf("dup: %v", err)
	}
	if _, _, err := c.Find(ctx, "nope", "x"); !errors.Is(err, privileged.ErrBadTarget) {
		t.Fatalf("vault: %v", err)
	}
	if id, title, err := c.Vault(ctx, "kubernetes"); err != nil || id != "v1" || title != "kubernetes" {
		t.Fatalf("vault = %s %s %v", id, title, err)
	}
}

// Given fields, Create makes concealed, URL and text fields with the action's tag and the notes.
func TestCreate(t *testing.T) {
	api := writeFixture()
	c := &onepassword.Client{API: api}
	got, err := c.Create(context.Background(), "kubernetes", "zz", "ApiCredentials", "a note", "mainloop-action-1", []privileged.OPFieldValue{
		{Label: "password", Concealed: true, Value: []byte("generated-value")}, {Label: "site", URL: true, Value: []byte("https://example.com")}, {Label: "user", Value: []byte("u")},
	})
	if err != nil || got.Version != 1 || len(*api.created) != 1 {
		t.Fatalf("create = %+v, %v", got, err)
	}
	p := (*api.created)[0]
	types := []op.ItemFieldType{p.Fields[0].FieldType, p.Fields[1].FieldType, p.Fields[2].FieldType}
	if p.VaultID != "v1" || p.Category != op.ItemCategoryAPICredentials || *p.Notes != "a note" || p.Tags[0] != "mainloop-action-1" ||
		types[0] != op.ItemFieldTypeConcealed || types[1] != op.ItemFieldTypeURL || types[2] != op.ItemFieldTypeText {
		t.Fatalf("params = %+v", p)
	}
	if got.Public["password"] != "" {
		t.Fatal("the concealed value is in the returned metadata")
	}
}

// Given an item at the version the owner saw, Update replaces, adds and removes fields by label,
// keeps the replaced field's id, tags the item and writes it once; at another version it writes
// nothing (ErrTargetChanged).
func TestUpdate(t *testing.T) {
	api := writeFixture()
	c := &onepassword.Client{API: api}
	ctx := context.Background()
	want, _, _ := c.Find(ctx, "kubernetes", "widgets-db")
	got, err := c.Update(ctx, want, "mainloop-action-2", privileged.OPChange{
		Set:    []privileged.OPFieldValue{{Label: "password", Concealed: true, Value: []byte("rotated-value")}, {Label: "added", Value: []byte("new")}},
		Remove: []string{"gone"},
	})
	if err != nil || got.Version != 5 || len(*api.put) != 1 {
		t.Fatalf("update = %+v, %v", got, err)
	}
	it := (*api.put)[0]
	if len(it.Fields) != 3 || it.Fields[0].ID != "password" || it.Fields[0].Value != "rotated-value" || it.Fields[1].Title != "user" || it.Fields[2].Title != "added" ||
		it.Tags[len(it.Tags)-1] != "mainloop-action-2" {
		t.Fatalf("put = %+v", it)
	}
	stale := want
	stale.Version = 3
	if _, err := c.Update(ctx, stale, "t", privileged.OPChange{Set: []privileged.OPFieldValue{{Label: "user", Value: []byte("x")}}}); !errors.Is(err, privileged.ErrTargetChanged) {
		t.Fatalf("stale: %v", err)
	}
	if _, err := c.Update(ctx, want, "t", privileged.OPChange{Remove: []string{"nope"}}); !errors.Is(err, privileged.ErrBadTarget) {
		t.Fatalf("remove missing: %v", err)
	}
	if len(*api.put) != 1 {
		t.Fatalf("writes = %d, want 1", len(*api.put))
	}
}

// Given the service's refusals, a permission failure is ErrForbidden (not retried) and an unknown
// failure may have been written (retried after observing).
func TestUpdateErrors(t *testing.T) {
	for text, want := range map[string]error{"permission denied for vault": privileged.ErrForbidden, "validation failed": privileged.ErrRejected} {
		api := writeFixture()
		api.putErr = errors.New(text)
		c := &onepassword.Client{API: api}
		w, _, _ := c.Find(context.Background(), "kubernetes", "widgets-db")
		if _, err := c.Update(context.Background(), w, "t", privileged.OPChange{Set: []privileged.OPFieldValue{{Label: "user", Value: []byte("x")}}}); !errors.Is(err, want) {
			t.Errorf("%q: %v", text, err)
		}
	}
	api := writeFixture()
	api.putErr = errors.New("connection reset")
	c := &onepassword.Client{API: api}
	w, _, _ := c.Find(context.Background(), "kubernetes", "widgets-db")
	_, err := c.Update(context.Background(), w, "t", privileged.OPChange{Set: []privileged.OPFieldValue{{Label: "user", Value: []byte("x")}}})
	if err == nil || errors.Is(err, privileged.ErrForbidden) || errors.Is(err, privileged.ErrRejected) {
		t.Errorf("unknown error classified: %v", err)
	}
}
