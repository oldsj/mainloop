package privileged_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/oldsj/mainloop/server/internal/privileged"
	"github.com/oldsj/mainloop/server/internal/privileged/privilegedtest"
)

type opWriteEnv struct {
	*execEnv
	w *privilegedtest.OPWriter
}

// newOPWriteEnv is serve-api and an executor whose 1Password account can write the vault.
func newOPWriteEnv(t *testing.T) *opWriteEnv {
	t.Helper()
	e := &opWriteEnv{execEnv: newExecEnv(t), w: privilegedtest.NewOPWriter()}
	e.svc.OPWriteOn = true
	e.ex.Service.OPWrite = e.w
	e.ex.Service.OPConsumers = privilegedtest.Consumers{Names: []string{"widgets/widgets-db", "kagent/db"}}
	return e
}

func (e *opWriteEnv) request(t *testing.T, typ string, args any, requestID string) privileged.Action {
	t.Helper()
	b, _ := json.Marshal(args)
	a, err := e.svc.Request(context.Background(), mainSession, typ, b, "The widgets app needs a credential.", requestID)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// everything is the card, the stored record and the agent's message of an action, for leak checks.
func (e *opWriteEnv) everything(t *testing.T, id string) string {
	t.Helper()
	a := e.get(t, id)
	_, evs, err := e.svc.Get(context.Background(), mainSession.SessionID, id)
	if err != nil {
		t.Fatal(err)
	}
	all := string(a.Args) + string(a.Facts) + string(a.Result) + deref(a.LastError)
	for _, it := range e.openItems(t) {
		all += it.Title + it.QueueItem.Content
	}
	for _, m := range e.sender.msgs {
		all += m.text
	}
	for _, ev := range evs {
		all += ev.Detail
	}
	return all
}

func (e *opWriteEnv) noLeak(t *testing.T, id string) {
	t.Helper()
	all := e.everything(t, id)
	for _, v := range e.w.Values {
		if len(v) < 8 {
			continue
		}
		if strings.Contains(all, v) {
			t.Fatalf("a generated value leaked into the record, the card or the message")
		}
	}
}

func createArgs(title string, fields ...map[string]any) map[string]any {
	return map[string]any{"title": title, "category": "ApiCredentials", "fields": fields}
}

// Given a title that does not exist, when main requests an item with a generated password, a key
// pair and public text, then the executor preflights it, the card shows the plan and no value, and
// after Approve the executor makes the item: values concealed, public text plain, the key pair's
// public half and fingerprint returned. No value reaches the record, the card or the agent.
func TestItemCreateGeneratesAndNeverLeaks(t *testing.T) {
	e := newOPWriteEnv(t)
	a := e.request(t, privileged.TypeItemCreate, createArgs("zz-widgets",
		map[string]any{"label": "password", "kind": "password"},
		map[string]any{"label": "private-key", "kind": "ed25519"},
		map[string]any{"label": "user", "kind": "text", "value": "widgets"},
	), "create-1")
	if a.State != privileged.StateRequested {
		t.Fatalf("request = %+v", a)
	}
	e.runExecutor(t)
	e.run(t)
	items := e.openItems(t)
	if len(items) != 1 {
		t.Fatalf("cards = %d", len(items))
	}
	card := items[0].Title + "\n" + items[0].QueueItem.Content
	for _, want := range []string{`Create 1Password item "zz-widgets" in kubernetes`, "a generated password, 32 characters (alphanumeric), concealed",
		`generated ed25519 key pair`, `"private-key-public"`, `public text "widgets"`, "never hold them", "its claim"} {
		if !strings.Contains(card, want) {
			t.Errorf("card lacks %q:\n%s", want, card)
		}
	}
	if e.w.Count() != 0 {
		t.Fatal("preflight wrote")
	}

	e.approve(t, a.ID)
	e.runExecutor(t)
	a = e.get(t, a.ID)
	if a.State != privileged.StateSucceeded {
		t.Fatalf("after execution: %+v (%v)", a, deref(a.LastError))
	}
	pw, _ := e.w.Value("zz-widgets", "password")
	if len(pw) != 32 || !e.w.Concealed("zz-widgets", "password") || !e.w.Concealed("zz-widgets", "private-key") || e.w.Concealed("zz-widgets", "user") {
		t.Fatalf("stored: password %d characters, concealed %v/%v", len(pw), e.w.Concealed("zz-widgets", "password"), e.w.Concealed("zz-widgets", "private-key"))
	}
	priv, _ := e.w.Value("zz-widgets", "private-key")
	pub, _ := e.w.Value("zz-widgets", "private-key-public")
	key, err := ssh.ParseRawPrivateKey([]byte(priv))
	if err != nil || !strings.HasPrefix(priv, "-----BEGIN OPENSSH PRIVATE KEY-----") {
		t.Fatalf("private key: %v", err)
	}
	_ = key
	var res privileged.ItemWriteResult
	if err := json.Unmarshal(a.Result, &res); err != nil || !res.Created || res.Item != "zz-widgets" || len(res.PublicKeys) != 1 {
		t.Fatalf("result = %s (%v)", a.Result, err)
	}
	if res.PublicKeys[0].PublicKey != pub || !strings.HasPrefix(res.PublicKeys[0].Fingerprint, "SHA256:") || res.PublicKeys[0].Label != "private-key" {
		t.Fatalf("public key = %+v, stored %q", res.PublicKeys[0], pub)
	}
	parsed, _, _, _, err := ssh.ParseAuthorizedKey([]byte(pub))
	if err != nil || ssh.FingerprintSHA256(parsed) != res.PublicKeys[0].Fingerprint {
		t.Fatalf("public line does not match its fingerprint: %v", err)
	}
	e.run(t) // delivery
	if len(e.sender.msgs) != 1 || !strings.Contains(e.sender.msgs[0].text, "ended: succeeded") || !strings.Contains(e.sender.msgs[0].text, res.PublicKeys[0].Fingerprint) {
		t.Fatalf("messages = %+v", e.sender.msgs)
	}
	if !strings.Contains(string(a.Result), pub) {
		t.Fatal("the public half is not returned to the agent")
	}
	e.noLeak(t, a.ID)
	if strings.Contains(e.everything(t, a.ID), priv) || strings.Contains(e.everything(t, a.ID), pw) {
		t.Fatal("a secret reached the agent's view")
	}
}

// Given requests the vault's guard list or its state refuse, then the preflight ends them before
// any card: an existing title, an operator or op-gate name. A new mainloop-executor- item is the
// one exception: Mainloop mints the executor's keys.
func TestItemCreateRefusalsAndTheExecutorException(t *testing.T) {
	e := newOPWriteEnv(t)
	e.w.Seed("taken", "Password", nil, map[string]string{"password": "x"})
	field := map[string]any{"label": "password", "kind": "password"}
	for i, title := range []string{"taken", "op-gate-token", "op-connect-server", "onepassword-credentials", "1Password-x"} {
		by := mainSession
		by.SessionID = fmt.Sprintf("main-session-%d", i)
		b, _ := json.Marshal(createArgs(title, field))
		a, err := e.svc.Request(context.Background(), by, privileged.TypeItemCreate, b, "r", "refuse-"+title)
		if err != nil {
			t.Fatal(err)
		}
		e.runExecutor(t)
		if a, _, err = e.svc.Get(context.Background(), by.SessionID, a.ID); err != nil || a.State != privileged.StatePreflightFailed {
			t.Errorf("%s: %+v (%v)", title, a, err)
		}
	}
	if len(e.openItems(t)) != 0 || e.w.Creates != 0 {
		t.Fatalf("a card opened or something was written: %d cards, %d creates", len(e.openItems(t)), e.w.Creates)
	}
	a := e.request(t, privileged.TypeItemCreate, createArgs("mainloop-executor-ssh-nas",
		map[string]any{"label": "private-key", "kind": "ed25519"}, map[string]any{"label": "user", "kind": "text", "value": "admin"}), "ssh-nas")
	e.runExecutor(t)
	e.run(t)
	e.approve(t, a.ID)
	e.runExecutor(t)
	if a = e.get(t, a.ID); a.State != privileged.StateSucceeded {
		t.Fatalf("executor item: %+v (%v)", a, deref(a.LastError))
	}
}

// Given arguments that carry or name a secret, the request is invalid before anything is stored,
// and the refusal never quotes the value.
func TestItemWriteArgumentsRefuseSecrets(t *testing.T) {
	e := newOPWriteEnv(t)
	const leak = "ghp_0123456789abcdef0123456789abcdef0123"
	cases := map[string]map[string]any{
		"credential in text":    createArgs("a", map[string]any{"label": "note", "kind": "text", "value": leak}),
		"secret-named text":     createArgs("a", map[string]any{"label": "api-key", "kind": "text", "value": "just-some-words"}),
		"value on a password":   createArgs("a", map[string]any{"label": "pw", "kind": "password", "value": "hunter22hunter22"}),
		"short password":        createArgs("a", map[string]any{"label": "pw", "kind": "password", "length": 8}),
		"bad charset":           createArgs("a", map[string]any{"label": "pw", "kind": "password", "charset": "emoji"}),
		"duplicate label":       createArgs("a", map[string]any{"label": "x", "kind": "text", "value": "1"}, map[string]any{"label": "X", "kind": "text", "value": "2"}),
		"key pair public clash": createArgs("a", map[string]any{"label": "k", "kind": "ed25519"}, map[string]any{"label": "k-public", "kind": "text", "value": "1"}),
		"bad kind":              createArgs("a", map[string]any{"label": "x", "kind": "rsa"}),
		"bad category":          map[string]any{"title": "a", "category": "Identity", "fields": []any{map[string]any{"label": "x", "kind": "text", "value": "1"}}},
		"empty":                 createArgs("a"),
		"url with login":        createArgs("a", map[string]any{"label": "site", "kind": "url", "value": "https://u:p@example.com/"}),
		"unknown field":         {"title": "a", "category": "Login", "fields": []any{}, "vault": "other"},
	}
	for name, args := range cases {
		b, _ := json.Marshal(args)
		_, err := e.svc.Request(context.Background(), mainSession, privileged.TypeItemCreate, b, "r", "bad-"+name)
		if !errors.Is(err, privileged.ErrInvalid) {
			t.Errorf("%s: err = %v", name, err)
		} else if strings.Contains(err.Error(), leak) {
			t.Errorf("%s: the refusal quotes the value", name)
		}
	}
	for name, args := range map[string]map[string]any{
		"nothing":      {"item": "x"},
		"set and drop": {"item": "x", "set": []any{map[string]any{"label": "p", "kind": "password"}}, "remove": []any{"p"}},
		"drop twice":   {"item": "x", "remove": []any{"p", "p"}},
	} {
		b, _ := json.Marshal(args)
		if _, err := e.svc.Request(context.Background(), mainSession, privileged.TypeItemUpdate, b, "r", "bad-upd-"+name); !errors.Is(err, privileged.ErrInvalid) {
			t.Errorf("update %s: err = %v", name, err)
		}
	}
}

// Given a Mainloop whose executor cannot write 1Password, the types answer unsupported.
func TestItemWriteNeedsTheWriteAccount(t *testing.T) {
	e := newExecEnv(t)
	b, _ := json.Marshal(createArgs("a", map[string]any{"label": "pw", "kind": "password"}))
	if _, err := e.svc.Request(context.Background(), mainSession, privileged.TypeItemCreate, b, "r", "off"); !errors.Is(err, privileged.ErrUnsupported) {
		t.Fatalf("err = %v", err)
	}
}

func updateArgs(item string, set []map[string]any, remove ...string) map[string]any {
	m := map[string]any{"item": item}
	if len(set) > 0 {
		m["set"] = set
	}
	if len(remove) > 0 {
		m["remove"] = remove
	}
	return m
}

// Given an existing item, when main replaces a generated value, adds a field and removes one, then
// the card names the labels, the item's last edit and its consumers, tags the replacement, expires
// in an hour, and Approve changes only those fields.
func TestItemUpdateReplacesAndTheCardNamesConsumers(t *testing.T) {
	e := newOPWriteEnv(t)
	e.w.Seed("zz-widgets", "ApiCredentials", map[string]string{"user": "widgets", "old": "x"}, map[string]string{"password": "old-password-value"})
	a := e.request(t, privileged.TypeItemUpdate, updateArgs("zz-widgets",
		[]map[string]any{{"label": "password", "kind": "password", "length": 24, "charset": "hex"}, {"label": "url", "kind": "url", "value": "https://widgets.example.com"}}, "old"), "upd-1")
	if until := time.Until(a.ExpiresAt); until > time.Hour || until < 55*time.Minute {
		t.Fatalf("expires in %v, want an hour", until)
	}
	e.runExecutor(t)
	e.run(t)
	items := e.openItems(t)
	if len(items) != 1 {
		t.Fatalf("cards = %d", len(items))
	}
	card := items[0].Title + "\n" + items[0].QueueItem.Content
	for _, want := range []string{`Change 1Password item "zz-widgets" in kubernetes`, "version 1", "last edited 2026-01-02T03:04:05Z", "Replaces the value of: password",
		"keeps the old value", "Adds: url", "Removes: old", "widgets/widgets-db, kagent/db", "next sync", "replaces an existing value", "removes a field", "24 characters (hex)"} {
		if !strings.Contains(card, want) {
			t.Errorf("card lacks %q:\n%s", want, card)
		}
	}
	e.approve(t, a.ID)
	e.runExecutor(t)
	a = e.get(t, a.ID)
	if a.State != privileged.StateSucceeded {
		t.Fatalf("after execution: %+v (%v)", a, deref(a.LastError))
	}
	pw, _ := e.w.Value("zz-widgets", "password")
	if len(pw) != 24 || pw == "old-password-value" {
		t.Fatalf("password = %d characters", len(pw))
	}
	if _, ok := e.w.Value("zz-widgets", "old"); ok {
		t.Fatal("old was not removed")
	}
	if v, _ := e.w.Value("zz-widgets", "user"); v != "widgets" {
		t.Fatal("an untouched field changed")
	}
	if v, _ := e.w.Value("zz-widgets", "url"); v != "https://widgets.example.com" {
		t.Fatal("url not added")
	}
	e.run(t)
	e.noLeak(t, a.ID)
	if strings.Contains(e.everything(t, a.ID), "old-password-value") {
		t.Fatal("the old value reached the record")
	}
}

// Given a consumers read that fails, the card says so rather than hiding it.
func TestItemUpdateCardSaysWhenConsumersCannotBeRead(t *testing.T) {
	e := newOPWriteEnv(t)
	e.ex.Service.OPConsumers = privilegedtest.Consumers{Err: errors.New("forbidden")}
	e.w.Seed("zz-widgets", "ApiCredentials", nil, map[string]string{"password": "p"})
	e.request(t, privileged.TypeItemUpdate, updateArgs("zz-widgets", []map[string]any{{"label": "password", "kind": "password"}}), "upd-1")
	e.runExecutor(t)
	e.run(t)
	if items := e.openItems(t); len(items) != 1 || !strings.Contains(items[0].QueueItem.Content, "could not be read from the cluster") {
		t.Fatalf("cards = %+v", items)
	}
}

// Given the guard list's items, an update is refused at preflight, before any card, including a
// mainloop-executor- item: Mainloop never changes a credential the executor uses. Missing items and
// fields are refused too.
func TestItemUpdateRefusals(t *testing.T) {
	e := newOPWriteEnv(t)
	for _, title := range []string{"mainloop-executor-1password", "op-gate-token", "op-connect-token", "onepassword-credentials"} {
		e.w.Seed(title, "Password", nil, map[string]string{"token": "t"})
	}
	e.w.Seed("fine", "Password", map[string]string{"user": "u"}, map[string]string{"password": "p"})
	set := []map[string]any{{"label": "password", "kind": "password"}}
	cases := map[string]map[string]any{
		"executor": updateArgs("mainloop-executor-1password", set), "op-gate": updateArgs("op-gate-token", set),
		"op-connect": updateArgs("op-connect-token", set), "onepassword": updateArgs("onepassword-credentials", set),
		"missing item": updateArgs("nope", set), "missing remove": updateArgs("fine", nil, "nope"),
	}
	ids := map[string]string{}
	for name, args := range cases {
		by := mainSession
		by.SessionID = "main-session-" + strings.ReplaceAll(name, " ", "-")
		b, _ := json.Marshal(args)
		a, err := e.svc.Request(context.Background(), by, privileged.TypeItemUpdate, b, "r", name)
		if err != nil {
			t.Fatal(err)
		}
		ids[by.SessionID] = a.ID
		e.runExecutor(t)
	}
	for session, id := range ids {
		if a, _, err := e.svc.Get(context.Background(), session, id); err != nil || a.State != privileged.StatePreflightFailed {
			t.Errorf("%s: %+v (%v)", session, a, err)
		}
	}
	if len(e.openItems(t)) != 0 || e.w.Updates != 0 {
		t.Fatalf("a card opened or something was written")
	}
}

// Given an approved update, when the item is edited after the owner saw it, then nothing is
// written and the action is stale.
func TestItemUpdateGoesStaleWhenTheItemChanges(t *testing.T) {
	e := newOPWriteEnv(t)
	e.w.Seed("zz-widgets", "ApiCredentials", map[string]string{"user": "u"}, map[string]string{"password": "p"})
	a := e.request(t, privileged.TypeItemUpdate, updateArgs("zz-widgets", []map[string]any{{"label": "password", "kind": "password"}}), "upd-1")
	e.runExecutor(t)
	e.run(t)
	e.approve(t, a.ID)
	e.w.Edit("zz-widgets", "user", "someone-else")
	e.runExecutor(t)
	if a = e.get(t, a.ID); a.State != privileged.StateStale || e.w.Updates != 0 {
		t.Fatalf("action = %+v (%v), updates %d", a, deref(a.LastError), e.w.Updates)
	}
	if pw, _ := e.w.Value("zz-widgets", "password"); pw != "p" {
		t.Fatal("the password changed")
	}
}

// Given a create whose answer was lost after the item was made, when the executor retries, then it
// observes the item by its action tag and succeeds without making a second one, returning the same
// public half.
func TestItemCreateObservesALostAnswer(t *testing.T) {
	e := newOPWriteEnv(t)
	e.w.CreateErr, e.w.CreateLost = errors.New("connection reset"), true
	a := e.request(t, privileged.TypeItemCreate, createArgs("zz-lost", map[string]any{"label": "private-key", "kind": "ed25519"}), "lost-1")
	e.runExecutor(t)
	e.run(t)
	e.approve(t, a.ID)
	e.runExecutor(t) // the attempt: the item is made, the answer is lost, so it retries
	if a = e.get(t, a.ID); a.State != privileged.StateApproved && a.State != privileged.StateExecuting {
		t.Fatalf("after the lost answer: %+v", a)
	}
	e.exec(t, `UPDATE privileged_actions SET next_attempt_at = now() - interval '1 second' WHERE id = $1`, a.ID)
	e.runExecutor(t)
	a = e.get(t, a.ID)
	if a.State != privileged.StateSucceeded || e.w.Count() != 1 || e.w.Creates != 1 {
		t.Fatalf("action = %+v (%v), items %d, creates %d", a, deref(a.LastError), e.w.Count(), e.w.Creates)
	}
	var res privileged.ItemWriteResult
	pub, _ := e.w.Value("zz-lost", "private-key-public")
	if err := json.Unmarshal(a.Result, &res); err != nil || !res.Observed || len(res.PublicKeys) != 1 || res.PublicKeys[0].PublicKey != pub {
		t.Fatalf("result = %s", a.Result)
	}
}

// Given an item made by someone else under the title between the card and the run, the create is
// stale and writes nothing.
func TestItemCreateGoesStaleWhenTheTitleIsTaken(t *testing.T) {
	e := newOPWriteEnv(t)
	a := e.request(t, privileged.TypeItemCreate, createArgs("zz-race", map[string]any{"label": "pw", "kind": "password"}), "race-1")
	e.runExecutor(t)
	e.run(t)
	e.approve(t, a.ID)
	e.w.Seed("zz-race", "Password", nil, map[string]string{"password": "p"})
	e.runExecutor(t)
	if a = e.get(t, a.ID); a.State != privileged.StateStale || e.w.Creates != 0 {
		t.Fatalf("action = %+v (%v), creates %d", a, deref(a.LastError), e.w.Creates)
	}
}

// Given an owner who denies the card, nothing is written.
func TestItemCreateDeniedWritesNothing(t *testing.T) {
	e := newOPWriteEnv(t)
	a := e.request(t, privileged.TypeItemCreate, createArgs("zz-denied", map[string]any{"label": "pw", "kind": "password"}), "deny-1")
	e.runExecutor(t)
	e.run(t)
	e.answer(t, e.get(t, a.ID), privileged.AnswerDeny, nil)
	e.run(t)
	e.runExecutor(t)
	if a = e.get(t, a.ID); a.State != privileged.StateDenied || e.w.Count() != 0 || e.w.Creates != 0 {
		t.Fatalf("action = %+v, items %d", a, e.w.Count())
	}
}
