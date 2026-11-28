package onepassword

import (
	"context"
	"fmt"
	"slices"
	"strings"

	op "github.com/1password/onepassword-sdk-go"

	"github.com/oldsj/mainloop/server/internal/privileged"
)

var _ privileged.OnePasswordWriter = (*Client)(nil)

// vault resolves a vault by id or exact title.
func (c *Client) vault(ctx context.Context, name string) (op.VaultOverview, error) {
	vaults, err := c.API.ListVaults(ctx)
	if err != nil {
		return op.VaultOverview{}, fmt.Errorf("onepassword: list vaults: %w", err)
	}
	var found []op.VaultOverview
	for _, v := range vaults {
		if v.ID == name || v.Title == name {
			found = append(found, v)
		}
	}
	switch len(found) {
	case 0:
		return op.VaultOverview{}, bad("no vault %q is visible to the executor's 1Password service account", name)
	case 1:
		return found[0], nil
	}
	return op.VaultOverview{}, bad("%d vaults are named %q; name it by id", len(found), name)
}

// Vault implements privileged.OnePasswordWriter.
func (c *Client) Vault(ctx context.Context, name string) (string, string, error) {
	v, err := c.vault(ctx, name)
	return v.ID, v.Title, err
}

// Find implements privileged.OnePasswordWriter.
func (c *Client) Find(ctx context.Context, vaultName, item string) (privileged.OPItemInfo, bool, error) {
	v, err := c.vault(ctx, vaultName)
	if err != nil {
		return privileged.OPItemInfo{}, false, err
	}
	items, err := c.API.ListItems(ctx, v.ID)
	if err != nil {
		return privileged.OPItemInfo{}, false, fmt.Errorf("onepassword: list items: %w", err)
	}
	var match []op.ItemOverview
	for _, it := range items {
		if it.State == op.ItemStateActive && (it.ID == item || it.Title == item) {
			match = append(match, it)
		}
	}
	switch len(match) {
	case 0:
		return privileged.OPItemInfo{VaultID: v.ID, VaultTitle: v.Title}, false, nil
	case 1:
	default:
		return privileged.OPItemInfo{}, false, bad("%d items in vault %q are named %q; name it by id", len(match), v.Title, item)
	}
	full, err := c.API.GetItem(ctx, v.ID, match[0].ID)
	if err != nil {
		return privileged.OPItemInfo{}, false, fmt.Errorf("onepassword: read item: %w", err)
	}
	return info(v.Title, full), true, nil
}

// info is an item's metadata. Only the values of Text and URL fields are kept, as public text.
func info(vaultTitle string, it op.Item) privileged.OPItemInfo {
	out := privileged.OPItemInfo{
		VaultID: it.VaultID, VaultTitle: vaultTitle, ItemID: it.ID, ItemTitle: it.Title, Category: string(it.Category),
		Version: it.Version, UpdatedAt: it.UpdatedAt.UTC(), Tags: it.Tags, Public: map[string]string{},
	}
	for _, f := range it.Fields {
		out.Fields = append(out.Fields, privileged.OPFieldInfo{Title: f.Title, Type: string(f.FieldType)})
		if f.FieldType == op.ItemFieldTypeText || f.FieldType == op.ItemFieldTypeURL {
			out.Public[f.Title] = f.Value
		}
	}
	return out
}

func field(v privileged.OPFieldValue) op.ItemField {
	t := op.ItemFieldTypeText
	switch {
	case v.Concealed:
		t = op.ItemFieldTypeConcealed
	case v.URL:
		t = op.ItemFieldTypeURL
	}
	return op.ItemField{ID: v.Label, Title: v.Label, FieldType: t, Value: string(v.Value)}
}

// Create implements privileged.OnePasswordWriter.
func (c *Client) Create(ctx context.Context, vaultName, title, category, notes, tag string, fields []privileged.OPFieldValue) (privileged.OPItemInfo, error) {
	v, err := c.vault(ctx, vaultName)
	if err != nil {
		return privileged.OPItemInfo{}, err
	}
	p := op.ItemCreateParams{Category: op.ItemCategory(category), VaultID: v.ID, Title: title, Tags: []string{tag}}
	if notes != "" {
		p.Notes = &notes
	}
	for _, f := range fields {
		p.Fields = append(p.Fields, field(f))
	}
	made, err := c.API.CreateItem(ctx, p)
	if err != nil {
		return privileged.OPItemInfo{}, writeError("create item", err)
	}
	return info(v.Title, made), nil
}

// Update implements privileged.OnePasswordWriter.
func (c *Client) Update(ctx context.Context, want privileged.OPItemInfo, tag string, change privileged.OPChange) (privileged.OPItemInfo, error) {
	cur, err := c.API.GetItem(ctx, want.VaultID, want.ItemID)
	if err != nil {
		return privileged.OPItemInfo{}, fmt.Errorf("onepassword: read item: %w", err)
	}
	if cur.Version != want.Version {
		return privileged.OPItemInfo{}, privileged.ErrTargetChanged
	}
	byLabel := func(label string) []int {
		var at []int
		for i, f := range cur.Fields {
			if f.Title == label {
				at = append(at, i)
			}
		}
		return at
	}
	for _, label := range change.Remove {
		at := byLabel(label)
		if len(at) != 1 {
			return privileged.OPItemInfo{}, bad("item %q has no single field %q any more", cur.Title, label)
		}
		cur.Fields = slices.Delete(cur.Fields, at[0], at[0]+1)
	}
	for _, v := range change.Set {
		f := field(v)
		switch at := byLabel(v.Label); len(at) {
		case 0:
			cur.Fields = append(cur.Fields, f)
		case 1:
			// Keep the field's id and section; only its type and value change.
			old := cur.Fields[at[0]]
			f.ID, f.SectionID, f.Details = old.ID, old.SectionID, nil
			cur.Fields[at[0]] = f
		default:
			return privileged.OPItemInfo{}, bad("%d fields of item %q are named %q", len(at), cur.Title, v.Label)
		}
	}
	if !slices.Contains(cur.Tags, tag) {
		cur.Tags = append(cur.Tags, tag)
	}
	put, err := c.API.PutItem(ctx, cur)
	if err != nil {
		return privileged.OPItemInfo{}, writeError("update item", err)
	}
	return info(want.VaultTitle, put), nil
}

// writeError classifies the SDK's error text: a permission or validation refusal is not worth
// retrying; anything else may have been written.
func writeError(what string, err error) error {
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "permission") || strings.Contains(msg, "not authorized") || strings.Contains(msg, "forbidden") || strings.Contains(msg, "read-only"):
		return fmt.Errorf("%w: onepassword: %s: %w", privileged.ErrForbidden, what, err)
	case strings.Contains(msg, "invalid") || strings.Contains(msg, "validation"):
		return fmt.Errorf("%w: onepassword: %s: %w", privileged.ErrRejected, what, err)
	}
	return fmt.Errorf("onepassword: %s: %w", what, err)
}
