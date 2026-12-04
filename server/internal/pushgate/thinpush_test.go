package pushgate

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/oldsj/mainloop/server/internal/db/dbstate"
)

func (e *env) commitRandom(path string, size int) {
	e.t.Helper()
	buf := make([]byte, size)
	if _, err := rand.Read(buf); err != nil {
		e.t.Fatal(err)
	}
	e.commitPath(path, string(buf))
}

// discover answers the receive-pack ref discovery the way git's first request does.
func (e *env) discover() map[string]string {
	e.t.Helper()
	r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "http://localhost/oldsj/alpha.git/info/refs?service=git-receive-pack", nil)
	r.Header.Set("Authorization", "Bearer "+e.token)
	w := httptest.NewRecorder()
	e.server.Handler().ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		e.t.Fatalf("discovery: %d %s", w.Code, w.Body.String())
	}
	refs, err := advertisedRefs(w.Body.Bytes(), "git-receive-pack")
	if err != nil {
		e.t.Fatalf("advertisement: %v", err)
	}
	return refs
}

// refusalLog returns the log entry written for the refusal the response carries the id of.
func (e *env) refusalLog(w *httptest.ResponseRecorder) map[string]any {
	e.t.Helper()
	id := w.Header().Get("x-mainloop-request-id")
	for _, line := range strings.Split(strings.TrimSpace(e.logs.String()), "\n") {
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) == nil && entry["request_id"] == id {
			return entry
		}
	}
	e.t.Fatalf("no refusal log for request %s in %q", id, e.logs.String())
	return nil
}

type countingBody struct {
	io.ReadCloser
	n *atomic.Int64
}

func (c countingBody) Read(b []byte) (int, error) {
	n, err := c.ReadCloser.Read(b)
	c.n.Add(int64(n))
	return n, err
}

// A new branch has no remote ref of its own. The advertisement still names the default branch,
// so git packs only the commits the repository lacks, and the gate accepts that thin pack.
func TestFirstPushOfNewBranchSendsThinPack(t *testing.T) {
	e := newEnv(t)
	e.git(e.work, "checkout", "main")
	for _, name := range []string{"a", "b", "c", "d", "e", "f", "g", "h"} {
		e.commitRandom("history/"+name, 256<<10)
	}
	e.git(e.work, "push", e.bare, "main")
	e.git(e.work, "checkout", "-B", "feature/test", "main")
	e.commit("one small change")
	head := e.git(e.work, "rev-parse", "HEAD")

	var posted atomic.Int64
	counted := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			r.Body = countingBody{r.Body, &posted}
		}
		e.server.Handler().ServeHTTP(w, r)
	}))
	t.Cleanup(counted.Close)

	e.git(e.work, "-c", "http.extraHeader=Authorization: Bearer "+e.token, "push", counted.URL+"/oldsj/alpha.git", "HEAD:refs/heads/feature/test")

	if got := e.git(e.bare, "rev-parse", "refs/heads/feature/test"); got != head || e.state() != dbstate.PublicationConfirmed {
		t.Fatalf("new branch not published: remote=%s state=%s", got, e.state())
	}
	// The history is 2 MiB of incompressible data; a full pack would carry all of it.
	if n := posted.Load(); n == 0 || n > 16<<10 {
		t.Fatalf("push body was %d bytes; want only the new commit, not the 2 MiB history", n)
	}
}

func TestReceiveAdvertisementIncludesDefaultBranch(t *testing.T) {
	e := newEnv(t)
	refs := e.discover()
	if refs["refs/heads/main"] != e.base || len(refs) != 1 {
		t.Fatalf("new branch advertisement = %v, want only the default branch at %s", refs, e.base)
	}

	e.git(e.work, "push", e.bare, "HEAD:refs/heads/unrelated")
	e.request(e.body(zeroOID, e.head, "refs/heads/feature/test"), nil)
	refs = e.discover()
	if len(refs) != 2 || refs["refs/heads/main"] != e.base || refs["refs/heads/feature/test"] != e.head {
		t.Fatalf("advertisement = %v, want the default branch and the task branch only", refs)
	}
}

func TestReceiveAdvertisementShape(t *testing.T) {
	const a, b = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
	for _, tc := range []struct {
		name string
		refs map[string]string
		want []string
	}{
		{"empty repository", map[string]string{}, []string{zeroOID + " capabilities^{}\x00" + capabilities + "\n"}},
		{"default only", map[string]string{"refs/heads/main": a}, []string{a + " refs/heads/main\x00" + capabilities + "\n"}},
		{"both, sorted, others hidden", map[string]string{"refs/heads/main": a, "refs/heads/feature/x": b, "refs/heads/other": b, "HEAD": a},
			[]string{b + " refs/heads/feature/x\x00" + capabilities + "\n", a + " refs/heads/main\n"}},
		{"task branch only", map[string]string{"refs/heads/feature/x": b}, []string{b + " refs/heads/feature/x\x00" + capabilities + "\n"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := bytes.NewReader(receiveAdvertisement(tc.refs, "feature/x", "main"))
			head, _, err := packet(r)
			if err != nil || string(head) != "# service=git-receive-pack\n" {
				t.Fatalf("service line %q: %v", head, err)
			}
			if _, end, err := packet(r); err != nil || !end {
				t.Fatal("missing flush after service line")
			}
			var got []string
			for {
				line, end, err := packet(r)
				if err != nil {
					t.Fatal(err)
				}
				if end {
					break
				}
				got = append(got, string(line))
			}
			if strings.Join(got, "|") != strings.Join(tc.want, "|") || r.Len() != 0 {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// Advertising the default branch lets git use it as a base. It does not make it writable.
func TestAdvertisedDefaultBranchIsNotWritable(t *testing.T) {
	e := newEnv(t)
	if e.discover()["refs/heads/main"] != e.base {
		t.Fatal("default branch not advertised")
	}
	w := e.request(e.body(e.base, e.head, "refs/heads/main"), nil)
	_, pushes := e.upstream.counts()
	if w.Code != http.StatusForbidden || pushes != 0 {
		t.Fatalf("push to the default branch: %d %s", w.Code, w.Body.String())
	}
	want := "ref refs/heads/main not writable by this task; it may update only refs/heads/feature/test"
	if !strings.HasPrefix(w.Body.String(), "branch_mismatch ") || !strings.Contains(w.Body.String(), want) {
		t.Fatalf("body %q does not name the rule", w.Body.String())
	}
	entry := e.refusalLog(w)
	if entry["code"] != "branch_mismatch" || entry["detail"] != want {
		t.Fatalf("log %v does not name the rule", entry)
	}
	if e.git(e.bare, "rev-parse", "refs/heads/main") != e.base {
		t.Fatal("default branch moved")
	}
}

func TestPolicyRefusalsNameTheRule(t *testing.T) {
	for _, tc := range []struct {
		name, code, detail string
		change             func(*env)
	}{
		{"protected pattern", "protected_branch", "branch feature/test matches protected pattern feature/*", func(e *env) {
			e.exec(`UPDATE git_branch_policies SET policy = policy || '{"protected_patterns":["feature/*"]}'`)
		}},
		{"outside allowed patterns", "branch_mismatch", "branch feature/test matches none of the allowed branch patterns", func(e *env) {
			e.exec(`UPDATE git_branch_policies SET policy = policy || '{"allowed_patterns":["task/*"]}'`)
		}},
		{"deletion", "deletion", "deleting ref refs/heads/feature/test is not allowed", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			body := e.body(zeroOID, e.head, "refs/heads/feature/test")
			if tc.change != nil {
				tc.change(e)
			} else {
				body = append(pkt([]byte(e.head+" "+zeroOID+" refs/heads/feature/test\x00report-status")), []byte("0000")...)
			}
			w := e.request(body, nil)
			if w.Code != http.StatusForbidden || !strings.HasPrefix(w.Body.String(), tc.code+" ") || !strings.Contains(w.Body.String(), tc.detail) {
				t.Fatalf("refusal: %d %q", w.Code, w.Body.String())
			}
			if entry := e.refusalLog(w); entry["detail"] != tc.detail {
				t.Fatalf("log %v", entry)
			}
		})
	}
}

func TestOversizePackRefusalNamesSizeAndLimit(t *testing.T) {
	e := newEnv(t)
	e.commitRandom("big", 8<<10)
	head := e.git(e.work, "rev-parse", "HEAD")
	e.server.Limits.BodyBytes = 1 << 10
	body := e.body(zeroOID, head, "refs/heads/feature/test")
	w := e.request(body, nil)
	if w.Code != http.StatusRequestEntityTooLarge || !strings.HasPrefix(w.Body.String(), "body_limit ") {
		t.Fatalf("oversize: %d %q", w.Code, w.Body.String())
	}
	if _, pushes := e.upstream.counts(); pushes != 0 {
		t.Fatal("oversize pack published")
	}
	want := "pack size " + formatSize(int64(len(body))) + " > 1.0 KiB request body limit"
	if !strings.Contains(w.Body.String(), want) {
		t.Fatalf("body %q lacks %q", w.Body.String(), want)
	}
	if entry := e.refusalLog(w); entry["detail"] != want || entry["code"] != "body_limit" {
		t.Fatalf("log %v lacks %q", entry, want)
	}
}

// A body whose length the client did not declare is cut off while it is spooled.
func TestSpoolRefusalNamesTheLimit(t *testing.T) {
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.MkdirTemp(cache, "mainloop-spool-limit-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	limits := (Limits{BodyBytes: 1 << 10, DiskBytes: 1 << 20}).defaults()
	sp, err := newSpool(context.Background(), root, bytes.NewReader(make([]byte, 4<<10)), limits)
	if sp != nil {
		sp.close()
	}
	if !errors.Is(err, denial("body_limit")) || detailOf(err) != "pack size > 1.0 KiB request body limit" {
		t.Fatalf("err=%v detail=%q", err, detailOf(err))
	}
}

func TestObjectCountRefusalNamesCountAndLimit(t *testing.T) {
	e := newEnv(t)
	e.server.Limits.Objects = 1
	body := e.body(zeroOID, e.head, "refs/heads/feature/test")
	w := e.request(body, nil)
	const want = "pack has 6 objects > 1 object limit"
	if !strings.HasPrefix(w.Body.String(), "pack_limit ") || !strings.Contains(w.Body.String(), want) {
		t.Fatalf("refusal %q, want it to name %q", w.Body.String(), want)
	}
	if detail, _ := e.refusalLog(w)["detail"].(string); detail != want {
		t.Fatalf("log detail %q", detail)
	}
}

// A pack whose new commit builds on a commit the repository does not have fails inside git. The
// refusal names the git step and how it failed, not just the code.
func TestGitValidationRefusalNamesTheStep(t *testing.T) {
	e := newEnv(t)
	e.commit("unpublished parent")
	parent := e.git(e.work, "rev-parse", "HEAD")
	e.commit("child of an unpublished commit")
	head := e.git(e.work, "rev-parse", "HEAD")
	pack := e.gitBytes(e.work, strings.NewReader(head+"\n^"+parent+"\n"), "pack-objects", "--stdout", "--revs", "--thin", "--delta-base-offset")
	b := pkt([]byte(zeroOID + " " + head + " refs/heads/feature/test\x00report-status ofs-delta\n"))
	b = append(b, []byte("0000")...)
	w := e.request(append(b, pack...), nil)
	if w.Code != http.StatusForbidden || !strings.HasPrefix(w.Body.String(), "git_validation ") {
		t.Fatalf("refusal: %d %q", w.Code, w.Body.String())
	}
	detail, _ := e.refusalLog(w)["detail"].(string)
	if !strings.HasPrefix(detail, "git ") || !strings.Contains(detail, " failed: exit status ") || !strings.Contains(w.Body.String(), detail) {
		t.Fatalf("detail %q, body %q", detail, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "fatal:") {
		t.Fatal("git's own text reached the client")
	}
}

func TestGitStepAndFailure(t *testing.T) {
	if got := gitStep([]string{"index-pack", "--stdin", "--fix-thin", "--strict"}); got != "index-pack --stdin --fix-thin --strict" {
		t.Fatalf("step %q", got)
	}
	// Revisions, object names and key=value arguments are not part of the step.
	if got := gitStep([]string{"cat-file", "--batch-all-objects", "--batch-check=%(objectname)"}); got != "cat-file --batch-all-objects" {
		t.Fatalf("step %q", got)
	}
	if got := gitStep([]string{"merge-base", "--is-ancestor", strings.Repeat("a", 40), strings.Repeat("b", 40)}); got != "merge-base --is-ancestor" {
		t.Fatalf("step %q", got)
	}
	run := func(script string) error {
		return exec.CommandContext(context.Background(), "/bin/sh", "-c", script).Run()
	}
	for _, tc := range []struct{ name, script, stderr, want string }{
		{"exit status", "exit 128", "", "exit status 128"},
		{"cpu limit", "kill -24 $$", "", "killed at the 30 s CPU-time limit"},
		{"file size", "kill -25 $$", "", "killed for exceeding the file size limit"},
		{"other signal", "kill -15 $$", "", "killed by signal 15"},
		{"memory", "exit 128", "fatal: Out of memory, malloc failed", "exit status 128; out of memory (limit 1.0 GiB address space)"},
		{"strict check", "exit 128", "error in commit abc: badTimezone", "exit status 128; an object failed the strict object check"},
		{"missing", "exit 128", "fatal: did not receive expected object abc", "exit status 128; objects missing from the pushed pack"},
		{"unclassified stderr", "exit 1", "something with /secret/path in it", "exit status 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := gitFailure(run(tc.script), tc.stderr)
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
	if got := gitFailure(errors.New("fork failed"), ""); got != "could not run" {
		t.Fatalf("non-exit error: %q", got)
	}
}
