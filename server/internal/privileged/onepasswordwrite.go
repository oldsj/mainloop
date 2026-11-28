package privileged

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/crypto/ssh"

	"github.com/oldsj/mainloop/server/internal/db/dbq"
	"github.com/oldsj/mainloop/server/internal/redact"
)

// onepassword.item_create and onepassword.item_update write items of the vault kubernetes through
// the executor's 1Password service account (read and write on that vault). A value is either
// generated in the executor when the owner approves (a password, an ed25519 key pair) or is plain
// public text (a user name, a URL, a known_hosts line, a certificate). A value the agent holds is
// never accepted for a secret: it would already be in its transcript.
const (
	TypeItemCreate = "onepassword.item_create"
	TypeItemUpdate = "onepassword.item_update"
)

// OPWriteVault is the one vault the write types act on.
const OPWriteVault = ExecSecretsVault

// Field kinds of the write types.
const (
	// KindPassword is a random password the executor generates, stored concealed.
	KindPassword = "password"
	// KindEd25519 is a key pair the executor generates: the OpenSSH private key is stored
	// concealed under the label, and the public line under "<label>-public".
	KindEd25519 = "ed25519"
	// KindText is plain public text.
	KindText = "text"
	// KindURL is a public http(s) URL.
	KindURL = "url"
)

// Charsets of a generated password.
const (
	CharsetAlphanumeric = "alphanumeric"
	CharsetSymbols      = "symbols"
	CharsetHex          = "hex"
)

// Bounds of the write types.
const (
	MaxOPFields        = 16
	MaxOPTitleLen      = 100
	MaxOPLabelLen      = 64
	MaxOPPublicBytes   = 8 << 10
	MaxOPNotesBytes    = 4 << 10
	DefaultPasswordLen = 32
	MinPasswordLen     = 16
	MaxPasswordLen     = 128
	// publicSuffix names the public half of a generated key pair.
	publicSuffix = "-public"
)

// opCategories are the item categories the write types make, as the SDK names them.
var opCategories = []string{"Login", "Password", "ApiCredentials", "SecureNote", "Server"}

var (
	opLabelRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 _.-]{0,63}$`)
	// secretLabelRE is a label that says its field holds a secret. A public field with such a label
	// is the agent trying to write a value it holds, which a generated field is for.
	secretLabelRE = regexp.MustCompile(`(?i)(pass(word|phrase|wd)?\b|secret|token|credential|private|api[ _-]?key|apikey|\bpin\b)`)
)

// FieldSpec is one field the write types set. Password fields take Length and Charset (defaults
// filled in), public ones take Value, and key pairs take neither.
type FieldSpec struct {
	Label   string `json:"label"`
	Kind    string `json:"kind"`
	Length  int    `json:"length,omitempty"`
	Charset string `json:"charset,omitempty"`
	Value   string `json:"value,omitempty"`
}

func (f FieldSpec) public() bool { return f.Kind == KindText || f.Kind == KindURL }

// ItemCreateArgs are onepassword.item_create's arguments, in vault kubernetes.
type ItemCreateArgs struct {
	Title    string      `json:"title"`
	Category string      `json:"category"`
	Fields   []FieldSpec `json:"fields"`
	Notes    string      `json:"notes,omitempty"`
}

// ItemUpdateArgs are onepassword.item_update's arguments: Item is an id or the exact title.
type ItemUpdateArgs struct {
	Item   string      `json:"item"`
	Set    []FieldSpec `json:"set,omitempty"`
	Remove []string    `json:"remove,omitempty"`
}

// OPItemInfo is an item's metadata for the write types: its fields' labels and types, never a
// value.
type OPItemInfo struct {
	VaultID    string        `json:"vault_id"`
	VaultTitle string        `json:"vault_title"`
	ItemID     string        `json:"item_id"`
	ItemTitle  string        `json:"item_title"`
	Category   string        `json:"category"`
	Version    uint32        `json:"version"`
	UpdatedAt  time.Time     `json:"updated_at"`
	Tags       []string      `json:"tags,omitempty"`
	Fields     []OPFieldInfo `json:"fields,omitempty"`
	// Public holds the values of the item's non-concealed Text and URL fields by label: public
	// text, for the public half of a key pair. It is never stored.
	Public map[string]string `json:"-"`
}

// OPFieldInfo is a field's label and type.
type OPFieldInfo struct {
	Title string `json:"title"`
	Type  string `json:"type"`
}

func (i OPItemInfo) has(label string) int {
	n := 0
	for _, f := range i.Fields {
		if f.Title == label {
			n++
		}
	}
	return n
}

// OPFieldValue is a field the executor writes. Concealed says it is stored as a concealed field.
type OPFieldValue struct {
	Label     string
	Concealed bool
	URL       bool
	Value     []byte
}

// OPChange is an update: fields set (added or replaced by label) and fields removed.
type OPChange struct {
	Set    []OPFieldValue
	Remove []string
}

// OnePasswordWriter makes and changes items of the vault kubernetes through the executor's
// service account. It implements nothing a serve-api process holds.
type OnePasswordWriter interface {
	// Vault finds the vault by id or exact title. A missing or ambiguous one is ErrBadTarget.
	Vault(ctx context.Context, vault string) (id, title string, err error)
	// Find returns the active item of the vault named by id or exact title; found is false when
	// there is none. More than one is ErrBadTarget.
	Find(ctx context.Context, vault, item string) (info OPItemInfo, found bool, err error)
	// Create makes the item with the fields as given, tagged with tag.
	Create(ctx context.Context, vault, title, category, notes, tag string, fields []OPFieldValue) (OPItemInfo, error)
	// Update changes the item only if it is still at want's version (ErrTargetChanged otherwise),
	// and adds tag to it.
	Update(ctx context.Context, want OPItemInfo, tag string, change OPChange) (OPItemInfo, error)
}

// OPConsumers names what in the cluster takes an item's values.
type OPConsumers interface {
	// Consumers returns the OnePasswordItems (namespace/name) whose itemPath names the item.
	Consumers(ctx context.Context, item OPItemInfo) ([]string, error)
}

// opActionTag marks an item an action made or changed, so a retry can observe that it ran.
func opActionTag(actionID string) string { return "mainloop-action-" + actionID }

func normalizeCategory(c string) (string, error) {
	c = strings.TrimSpace(c)
	for _, ok := range opCategories {
		if strings.EqualFold(c, ok) {
			return ok, nil
		}
	}
	return "", invalidf("category is one of %s", strings.Join(opCategories, ", "))
}

// normalizeFields validates fields and fills in their defaults. Labels are unique, whatever the
// letter case, and no label is another's public half.
func normalizeFields(in []FieldSpec) ([]FieldSpec, error) {
	out := make([]FieldSpec, 0, len(in))
	seen := map[string]bool{}
	claim := func(label string) error {
		if seen[strings.ToLower(label)] {
			return invalidf("the label %q is used twice (a key pair also takes %q)", label, label+publicSuffix)
		}
		seen[strings.ToLower(label)] = true
		return nil
	}
	for _, f := range in {
		f.Label = strings.TrimSpace(f.Label)
		f.Kind = strings.TrimSpace(f.Kind)
		if !opLabelRE.MatchString(f.Label) {
			return nil, invalidf("a field's label is 1 to %d letters, digits, spaces, '-', '_' or '.', starting with a letter or digit", MaxOPLabelLen)
		}
		if err := claim(f.Label); err != nil {
			return nil, err
		}
		switch f.Kind {
		case KindPassword:
			if f.Value != "" {
				return nil, invalidf("field %q is generated: a password takes no value (a secret you hold never goes through Mainloop; save it in 1Password yourself)", f.Label)
			}
			if f.Length == 0 {
				f.Length = DefaultPasswordLen
			}
			if f.Length < MinPasswordLen || f.Length > MaxPasswordLen {
				return nil, invalidf("field %q: length is %d to %d", f.Label, MinPasswordLen, MaxPasswordLen)
			}
			if f.Charset == "" {
				f.Charset = CharsetAlphanumeric
			}
			if !slices.Contains([]string{CharsetAlphanumeric, CharsetSymbols, CharsetHex}, f.Charset) {
				return nil, invalidf("field %q: charset is alphanumeric, symbols or hex", f.Label)
			}
		case KindEd25519:
			if f.Value != "" || f.Length != 0 || f.Charset != "" {
				return nil, invalidf("field %q is a generated key pair: it takes no value, length or charset", f.Label)
			}
			if err := claim(f.Label + publicSuffix); err != nil {
				return nil, err
			}
		case KindText, KindURL:
			if f.Length != 0 || f.Charset != "" {
				return nil, invalidf("field %q: length and charset are for a generated password", f.Label)
			}
			if err := checkPublicValue(f); err != nil {
				return nil, err
			}
		default:
			return nil, invalidf("field %q: kind is password, ed25519, text or url", f.Label)
		}
		out = append(out, f)
	}
	return out, nil
}

func checkPublicValue(f FieldSpec) error {
	switch {
	case secretLabelRE.MatchString(f.Label):
		return invalidf("field %q looks like it holds a secret, and a %s field is public text: generate it (kind password or ed25519), "+
			"or save a value you hold in 1Password yourself", f.Label, f.Kind)
	case strings.TrimSpace(f.Value) == "":
		return invalidf("field %q has no value", f.Label)
	case len(f.Value) > MaxOPPublicBytes:
		return invalidf("field %q is at most %d KiB", f.Label, MaxOPPublicBytes>>10)
	case !utf8.ValidString(f.Value) || strings.ContainsFunc(f.Value, unprintableText):
		return invalidf("field %q is text: no control characters but newlines and tabs, and no invisible ones", f.Label)
	case redact.Credential(f.Value):
		// Never quote it.
		return invalidf("field %q holds what looks like a credential (contains_secret); a secret is generated here, not carried: "+
			"use kind password or ed25519, or save a value you hold in 1Password yourself", f.Label)
	}
	if f.Kind == KindURL {
		u, err := url.Parse(f.Value)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || strings.ContainsFunc(f.Value, unicode.IsSpace) {
			return invalidf("field %q is an http or https URL without credentials", f.Label)
		}
	}
	return nil
}

func normalizeItemCreate(raw json.RawMessage) (any, error) {
	var a ItemCreateArgs
	if err := decodeStrict(raw, &a); err != nil {
		return nil, err
	}
	a.Title = strings.TrimSpace(a.Title)
	if !plainLine(a.Title, MaxOPTitleLen) {
		return nil, invalidf("title is one line of 1 to %d characters", MaxOPTitleLen)
	}
	var err error
	if a.Category, err = normalizeCategory(a.Category); err != nil {
		return nil, err
	}
	if len(a.Fields) > MaxOPFields {
		return nil, invalidf("at most %d fields", MaxOPFields)
	}
	if a.Fields, err = normalizeFields(a.Fields); err != nil {
		return nil, err
	}
	a.Notes = strings.TrimSpace(a.Notes)
	switch {
	case len(a.Fields) == 0 && a.Notes == "":
		return nil, invalidf("an item needs fields or notes")
	case len(a.Notes) > MaxOPNotesBytes || !utf8.ValidString(a.Notes) || strings.ContainsFunc(a.Notes, unprintableText):
		return nil, invalidf("notes are text of at most %d KiB without control characters", MaxOPNotesBytes>>10)
	case redact.Credential(a.Notes):
		return nil, invalidf("notes hold what looks like a credential (contains_secret)")
	}
	return a, nil
}

func normalizeItemUpdate(raw json.RawMessage) (any, error) {
	var a ItemUpdateArgs
	if err := decodeStrict(raw, &a); err != nil {
		return nil, err
	}
	a.Item = strings.TrimSpace(a.Item)
	if !plainLine(a.Item, maxOPRefLen) {
		return nil, invalidf("item is an id or the exact title, one line of 1 to %d characters", maxOPRefLen)
	}
	if len(a.Set) == 0 && len(a.Remove) == 0 {
		return nil, invalidf("an update sets or removes at least one field")
	}
	if len(a.Set) > MaxOPFields || len(a.Remove) > MaxOPFields {
		return nil, invalidf("at most %d fields to set and %d to remove", MaxOPFields, MaxOPFields)
	}
	var err error
	if a.Set, err = normalizeFields(a.Set); err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for i, l := range a.Remove {
		l = strings.TrimSpace(l)
		if !opLabelRE.MatchString(l) {
			return nil, invalidf("remove names fields by label")
		}
		if seen[strings.ToLower(l)] {
			return nil, invalidf("the label %q is removed twice", l)
		}
		seen[strings.ToLower(l)] = true
		a.Remove[i] = l
	}
	for _, f := range a.Set {
		for _, l := range append([]string{f.Label}, publicOf(f)...) {
			if seen[strings.ToLower(l)] {
				return nil, invalidf("the label %q is both set and removed", l)
			}
		}
	}
	return a, nil
}

// publicOf is the extra label a key pair's public half takes.
func publicOf(f FieldSpec) []string {
	if f.Kind == KindEd25519 {
		return []string{f.Label + publicSuffix}
	}
	return nil
}

// labelsOf is every label a set of fields writes.
func labelsOf(fields []FieldSpec) []string {
	var out []string
	for _, f := range fields {
		out = append(out, f.Label)
		out = append(out, publicOf(f)...)
	}
	return out
}

// ItemCreateFacts are onepassword.item_create's frozen facts: the vault and what will be made.
type ItemCreateFacts struct {
	VaultID    string    `json:"vault_id"`
	VaultTitle string    `json:"vault_title"`
	CheckedAt  time.Time `json:"checked_at"`
}

// ItemUpdateFacts are onepassword.item_update's frozen facts: the item as the executor saw it, the
// labels that change and the OnePasswordItems that take it.
type ItemUpdateFacts struct {
	Item OPItemInfo `json:"item"`
	// Replaces are labels with a value now, Adds labels that are new, Removes labels taken away.
	Replaces []string `json:"replaces,omitempty"`
	Adds     []string `json:"adds,omitempty"`
	Removes  []string `json:"removes,omitempty"`
	// Consumers are the OnePasswordItems (namespace/name) that take the item; ConsumersRead says
	// the cluster could be read.
	Consumers     []string  `json:"consumers,omitempty"`
	ConsumersRead bool      `json:"consumers_read,omitempty"`
	CheckedAt     time.Time `json:"checked_at"`
}

// PublicKey is the public half of a generated key pair.
type PublicKey struct {
	Label       string `json:"label"`
	PublicKey   string `json:"public_key"`
	Fingerprint string `json:"fingerprint"`
}

// ItemWriteResult is what item_create and item_update return. It never carries a generated value
// or a hash of one; a key pair's public half and fingerprint are the one thing returned.
type ItemWriteResult struct {
	Item       string      `json:"item"`
	ItemID     string      `json:"item_id"`
	Version    uint32      `json:"version"`
	Created    bool        `json:"created,omitempty"`
	Written    []string    `json:"written,omitempty"`
	Removed    []string    `json:"removed,omitempty"`
	PublicKeys []PublicKey `json:"public_keys,omitempty"`
	// Observed is set when an earlier attempt had already written it.
	Observed bool `json:"observed,omitempty"`
}

// guardedTitle reports whether an item title or id is one the executor, 1Password's operator or
// op-gate depend on (patterns, DefaultGuardedItems when empty).
func guardedTitle(patterns []string, names ...string) bool {
	if len(patterns) == 0 {
		patterns = DefaultGuardedItems
	}
	for _, name := range names {
		for _, p := range patterns {
			if ok, _ := path.Match(strings.ToLower(p), strings.ToLower(name)); ok {
				return true
			}
		}
	}
	return false
}

// creatable is the one exception to the guard list: a new item named mainloop-executor-… (an ssh
// key for a host), since Mainloop mints the executor's keys. Updating one is never allowed.
func creatable(title string) bool {
	return strings.HasPrefix(strings.ToLower(title), "mainloop-executor-")
}

func (s *Service) opWriteReady() error {
	if s.OPWrite == nil {
		return refuse("this executor's 1Password account cannot write items (executor.onePasswordWrite is off)")
	}
	return nil
}

func preflightItemCreate(ctx context.Context, s *Service, raw json.RawMessage, now time.Time) (any, error) {
	var a ItemCreateArgs
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	if err := s.opWriteReady(); err != nil {
		return nil, err
	}
	if guardedTitle(s.OPGuardedItems, a.Title) && !creatable(a.Title) {
		return nil, refuse("%q is a name the executor, the 1Password operator or op-gate depend on: Mainloop does not write it", a.Title)
	}
	existing, found, err := s.OPWrite.Find(ctx, OPWriteVault, a.Title)
	switch {
	case errors.Is(err, ErrBadTarget):
		return nil, refuse("%s", strings.TrimPrefix(err.Error(), ErrBadTarget.Error()+": "))
	case err != nil:
		return nil, err
	case found:
		return nil, refuse("vault %q already has an item named %q (id %s); use onepassword.item_update to change it", existing.VaultTitle, a.Title, existing.ItemID)
	}
	id, title, err := s.OPWrite.Vault(ctx, OPWriteVault)
	switch {
	case errors.Is(err, ErrBadTarget):
		return nil, refuse("%s", strings.TrimPrefix(err.Error(), ErrBadTarget.Error()+": "))
	case err != nil:
		return nil, err
	}
	return ItemCreateFacts{VaultID: id, VaultTitle: title, CheckedAt: now}, nil
}

func preflightItemUpdate(ctx context.Context, s *Service, raw json.RawMessage, now time.Time) (any, error) {
	var a ItemUpdateArgs
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	if err := s.opWriteReady(); err != nil {
		return nil, err
	}
	// Before any read: whether a guarded item exists is not for an agent to learn from the refusal.
	if guardedTitle(s.OPGuardedItems, a.Item) {
		return nil, refuse("item %q is one the executor, the 1Password operator or op-gate depend on: Mainloop never changes it", a.Item)
	}
	item, found, err := s.OPWrite.Find(ctx, OPWriteVault, a.Item)
	switch {
	case errors.Is(err, ErrBadTarget):
		return nil, refuse("%s", strings.TrimPrefix(err.Error(), ErrBadTarget.Error()+": "))
	case err != nil:
		return nil, err
	case !found:
		return nil, refuse("vault %q has no item %q", OPWriteVault, a.Item)
	case guardedTitle(s.OPGuardedItems, item.ItemTitle, item.ItemID):
		return nil, refuse("item %q is one the executor, the 1Password operator or op-gate depend on: Mainloop never changes it", item.ItemTitle)
	}
	f := ItemUpdateFacts{Item: item, CheckedAt: now}
	for _, l := range labelsOf(a.Set) {
		switch item.has(l) {
		case 0:
			f.Adds = append(f.Adds, l)
		case 1:
			f.Replaces = append(f.Replaces, l)
		default:
			return nil, refuse("%d fields of item %q are named %q; rename them in 1Password first", item.has(l), item.ItemTitle, l)
		}
	}
	for _, l := range a.Remove {
		switch item.has(l) {
		case 0:
			return nil, refuse("item %q has no field %q to remove", item.ItemTitle, l)
		case 1:
			f.Removes = append(f.Removes, l)
		default:
			return nil, refuse("%d fields of item %q are named %q; rename them in 1Password first", item.has(l), item.ItemTitle, l)
		}
	}
	if s.OPConsumers != nil {
		if c, err := s.OPConsumers.Consumers(ctx, item); err == nil {
			f.Consumers, f.ConsumersRead = c, true
		}
	}
	return f, nil
}

func renderItemCreate(r dbq.PrivilegedAction, ctx map[string]any) (string, string, map[string]any, error) {
	var a ItemCreateArgs
	if err := json.Unmarshal(r.Args, &a); err != nil {
		return "", "", nil, err
	}
	var f ItemCreateFacts
	if err := json.Unmarshal(r.FrozenFacts, &f); err != nil {
		return "", "", nil, err
	}
	title := fmt.Sprintf("Create 1Password item %q in %s", a.Title, f.VaultTitle)
	var b strings.Builder
	fmt.Fprintf(&b, "New item %q (%s) in vault %q; no item has that title now.\n", a.Title, a.Category, f.VaultTitle)
	writeFieldPlan(&b, a.Fields)
	if a.Notes != "" {
		fmt.Fprintf(&b, "Notes: %q\n", a.Notes)
	}
	b.WriteString("Generated values are made by Mainloop's executor when you approve; this card, the agent and the audit record never hold them. " +
		"If the title is taken before this runs, nothing is written.")
	ctx["vault"] = f.VaultTitle
	return title, b.String(), ctx, nil
}

func renderItemUpdate(r dbq.PrivilegedAction, ctx map[string]any) (string, string, map[string]any, error) {
	var a ItemUpdateArgs
	if err := json.Unmarshal(r.Args, &a); err != nil {
		return "", "", nil, err
	}
	var f ItemUpdateFacts
	if err := json.Unmarshal(r.FrozenFacts, &f); err != nil {
		return "", "", nil, err
	}
	it := f.Item
	title := fmt.Sprintf("Change 1Password item %q in %s", it.ItemTitle, it.VaultTitle)
	var b strings.Builder
	fmt.Fprintf(&b, "Item %q (%s, id %s, version %d, last edited %s) in vault %q.\n",
		it.ItemTitle, it.Category, it.ItemID, it.Version, it.UpdatedAt.UTC().Format(time.RFC3339), it.VaultTitle)
	writeFieldPlan(&b, a.Set)
	if len(f.Replaces) > 0 {
		fmt.Fprintf(&b, "Replaces the value of: %s. 1Password keeps the old value in the item's history.\n", strings.Join(f.Replaces, ", "))
	}
	if len(f.Adds) > 0 {
		fmt.Fprintf(&b, "Adds: %s.\n", strings.Join(f.Adds, ", "))
	}
	if len(f.Removes) > 0 {
		fmt.Fprintf(&b, "Removes: %s.\n", strings.Join(f.Removes, ", "))
	}
	switch {
	case !f.ConsumersRead:
		b.WriteString("Used by: could not be read from the cluster.\n")
	case len(f.Consumers) == 0:
		b.WriteString("Used by: no OnePasswordItem in the cluster names this item.\n")
	default:
		fmt.Fprintf(&b, "Used by: %s. They pick up the new value at the operator's next sync.\n", strings.Join(f.Consumers, ", "))
	}
	b.WriteString("Generated values are made by Mainloop's executor when you approve; this card, the agent and the audit record never hold them. " +
		"If the item changes before this runs, nothing is written.")
	var tags []string
	if len(f.Replaces) > 0 {
		tags = append(tags, "replaces an existing value")
	}
	if len(f.Removes) > 0 {
		tags = append(tags, "removes a field")
	}
	if len(tags) > 0 {
		fmt.Fprintf(&b, "\nRisk: %s.", strings.Join(tags, ", "))
	}
	ctx["vault"] = it.VaultTitle
	return title, b.String(), ctx, nil
}

func writeFieldPlan(b *strings.Builder, fields []FieldSpec) {
	for _, f := range fields {
		switch f.Kind {
		case KindPassword:
			fmt.Fprintf(b, "- %s: a generated password, %d characters (%s), concealed.\n", f.Label, f.Length, f.Charset)
		case KindEd25519:
			fmt.Fprintf(b, "- %s: a generated ed25519 key pair; the private key is concealed under %q, the public line goes under %q and back to the agent.\n",
				f.Label, f.Label, f.Label+publicSuffix)
		default:
			fmt.Fprintf(b, "- %s: public text %q.\n", f.Label, f.Value)
		}
	}
}

// opUpdateExpiry is an update's expiry: it may replace a value, which 1Password keeps in history but
// which a consumer takes at its next sync, so its card expires in an hour.
func opUpdateExpiry(any) time.Duration { return DeleteExpiry }

// generated is a field's values as the executor writes them, and the public halves it returns.
type generated struct {
	values []OPFieldValue
	public []PublicKey
}

func (g generated) clear() {
	for _, v := range g.values {
		clear(v.Value)
	}
}

func generate(fields []FieldSpec, comment string) (generated, error) {
	var g generated
	for _, f := range fields {
		switch f.Kind {
		case KindPassword:
			v, err := randomString(f.Length, f.Charset)
			if err != nil {
				g.clear()
				return generated{}, err
			}
			g.values = append(g.values, OPFieldValue{Label: f.Label, Concealed: true, Value: v})
		case KindEd25519:
			priv, pub, err := newEd25519(comment)
			if err != nil {
				g.clear()
				return generated{}, err
			}
			g.values = append(g.values,
				OPFieldValue{Label: f.Label, Concealed: true, Value: priv},
				OPFieldValue{Label: f.Label + publicSuffix, Value: []byte(pub.PublicKey)})
			pub.Label = f.Label
			g.public = append(g.public, pub)
		default:
			g.values = append(g.values, OPFieldValue{Label: f.Label, URL: f.Kind == KindURL, Value: []byte(f.Value)})
		}
	}
	return g, nil
}

const (
	alnum   = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	symbols = alnum + "-_.~!@#%^*+="
	hexSet  = "0123456789abcdef"
)

func randomString(n int, charset string) ([]byte, error) {
	set := map[string]string{CharsetAlphanumeric: alnum, CharsetSymbols: symbols, CharsetHex: hexSet}[charset]
	if set == "" {
		return nil, fmt.Errorf("unknown charset %q", charset)
	}
	out := make([]byte, n)
	max := big.NewInt(int64(len(set)))
	for i := range out {
		k, err := rand.Int(rand.Reader, max)
		if err != nil {
			clear(out)
			return nil, err
		}
		out[i] = set[k.Int64()]
	}
	return out, nil
}

// newEd25519 makes a key pair: the OpenSSH private key (PEM) and the public half.
func newEd25519(comment string) ([]byte, PublicKey, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, PublicKey{}, err
	}
	defer clear(priv)
	block, err := ssh.MarshalPrivateKey(priv, comment)
	if err != nil {
		return nil, PublicKey{}, err
	}
	sp, err := ssh.NewPublicKey(pub)
	if err != nil {
		return nil, PublicKey{}, err
	}
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sp)))
	if comment != "" {
		line += " " + comment
	}
	return pem.EncodeToMemory(block), PublicKey{PublicKey: line, Fingerprint: ssh.FingerprintSHA256(sp)}, nil
}

// publicKeysOf returns the public halves of the key pairs in fields, read from the public fields
// an earlier attempt wrote.
func publicKeysOf(fields []FieldSpec, public map[string]string) []PublicKey {
	var out []PublicKey
	for _, f := range fields {
		if f.Kind != KindEd25519 {
			continue
		}
		line := public[f.Label+publicSuffix]
		pk, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
		if err != nil {
			continue
		}
		out = append(out, PublicKey{Label: f.Label, PublicKey: line, Fingerprint: ssh.FingerprintSHA256(pk)})
	}
	return out
}

func (r *Runner) itemCreate(ctx context.Context, row dbq.PrivilegedAction) outcome {
	var a ItemCreateArgs
	var f ItemCreateFacts
	if json.Unmarshal(row.Args, &a) != nil || json.Unmarshal(row.FrozenFacts, &f) != nil {
		return outcome{state: StateFailed, err: "the frozen facts cannot be read"}
	}
	if r.OPWrite == nil {
		return outcome{state: StateFailed, err: "this executor's 1Password account cannot write items"}
	}
	res := ItemWriteResult{Item: a.Title, Created: true}
	// Observe first: an earlier attempt may have made it.
	now, found, err := r.OPWrite.Find(ctx, OPWriteVault, a.Title)
	switch {
	case errors.Is(err, ErrBadTarget):
		return outcome{state: StateStale, err: "the item title is ambiguous now"}
	case err != nil:
		return retry(err)
	case found && slices.Contains(now.Tags, opActionTag(row.ID)):
		res.ItemID, res.Version, res.Observed = now.ItemID, now.Version, true
		res.Written = labelsOf(a.Fields)
		res.PublicKeys = publicKeysOf(a.Fields, now.Public)
		return outcome{state: StateSucceeded, result: res}
	case found:
		return outcome{state: StateStale, err: "an item with that title was made by someone else since the owner saw it"}
	case guardedTitle(r.OPGuardedItems, a.Title) && !creatable(a.Title):
		return outcome{state: StateStale, err: "that name is now one Mainloop does not write"}
	}
	g, err := generate(a.Fields, a.Title)
	defer g.clear()
	if err != nil {
		return outcome{state: StateFailed, err: "generating the values failed"}
	}
	made, err := r.OPWrite.Create(ctx, OPWriteVault, a.Title, a.Category, a.Notes, opActionTag(row.ID), g.values)
	switch {
	case errors.Is(err, ErrForbidden) || errors.Is(err, ErrRejected):
		return outcome{state: StateFailed, err: safeError(err)}
	case err != nil:
		return retry(err) // unknown whether it was made; the next attempt observes
	}
	res.ItemID, res.Version, res.Written, res.PublicKeys = made.ItemID, made.Version, labelsOf(a.Fields), g.public
	return outcome{state: StateSucceeded, result: res}
}

func (r *Runner) itemUpdate(ctx context.Context, row dbq.PrivilegedAction) outcome {
	var a ItemUpdateArgs
	var f ItemUpdateFacts
	if json.Unmarshal(row.Args, &a) != nil || json.Unmarshal(row.FrozenFacts, &f) != nil {
		return outcome{state: StateFailed, err: "the frozen facts cannot be read"}
	}
	if r.OPWrite == nil {
		return outcome{state: StateFailed, err: "this executor's 1Password account cannot write items"}
	}
	res := ItemWriteResult{Item: f.Item.ItemTitle, ItemID: f.Item.ItemID, Written: labelsOf(a.Set), Removed: a.Remove}
	now, found, err := r.OPWrite.Find(ctx, OPWriteVault, f.Item.ItemID)
	switch {
	case errors.Is(err, ErrBadTarget):
		return outcome{state: StateStale, err: "the 1Password item is ambiguous now"}
	case err != nil:
		return retry(err)
	case !found:
		return outcome{state: StateStale, err: "the 1Password item is gone"}
	case slices.Contains(now.Tags, opActionTag(row.ID)):
		res.Version, res.Observed = now.Version, true
		res.PublicKeys = publicKeysOf(a.Set, now.Public)
		return outcome{state: StateSucceeded, result: res}
	case guardedTitle(r.OPGuardedItems, now.ItemTitle, now.ItemID):
		return outcome{state: StateStale, err: "the item is now one Mainloop never changes"}
	case now.Version != f.Item.Version:
		return outcome{state: StateStale, err: fmt.Sprintf("the 1Password item changed since the owner saw it (version %d, now %d)", f.Item.Version, now.Version)}
	}
	g, err := generate(a.Set, f.Item.ItemTitle)
	defer g.clear()
	if err != nil {
		return outcome{state: StateFailed, err: "generating the values failed"}
	}
	made, err := r.OPWrite.Update(ctx, f.Item, opActionTag(row.ID), OPChange{Set: g.values, Remove: a.Remove})
	switch {
	case errors.Is(err, ErrTargetChanged):
		return outcome{state: StateStale, err: "the 1Password item changed while it was written; nothing was written"}
	case errors.Is(err, ErrBadTarget):
		return outcome{state: StateStale, err: "a field of the 1Password item is gone"}
	case errors.Is(err, ErrForbidden) || errors.Is(err, ErrRejected):
		return outcome{state: StateFailed, err: safeError(err)}
	case err != nil:
		return retry(err)
	}
	res.Version, res.PublicKeys = made.Version, g.public
	return outcome{state: StateSucceeded, result: res}
}
