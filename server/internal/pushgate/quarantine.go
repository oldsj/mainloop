package pushgate

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/oldsj/mainloop/server/internal/config"
	"github.com/oldsj/mainloop/server/internal/github"
)

type Limits struct {
	BodyBytes     int64
	CommandBytes  int64
	Objects       int64
	ExpandedBytes int64
	DiskBytes     int64
	Timeout       time.Duration
}

func (l Limits) defaults() Limits {
	if l.BodyBytes <= 0 {
		l.BodyBytes = 256 << 20
	}
	if l.CommandBytes <= 0 {
		l.CommandBytes = 256 << 10
	}
	if l.Objects <= 0 {
		l.Objects = 100000
	}
	if l.ExpandedBytes <= 0 {
		l.ExpandedBytes = 512 << 20
	}
	if l.DiskBytes <= 0 {
		l.DiskBytes = config.PushGateDiskBytes
	}
	if l.Timeout <= 0 {
		l.Timeout = 60 * time.Second
	}
	return l
}

type spool struct {
	root    string
	body    *os.File
	Size    int64
	Digest  string
	scratch *scratchReservation
}

func (s *spool) close() { _ = s.body.Close(); _ = os.RemoveAll(s.root) }

// defaultSpoolRoot is a directory the gate creates inside its spool volume. The volume's own
// root (an emptyDir with fsGroup) is root-owned and group-writable, so it can never pass the
// private-spool check itself.
const defaultSpoolRoot = "/var/lib/mainloop/git/spool"

func newSpool(ctx context.Context, root string, source io.Reader, l Limits) (*spool, error) {
	if root == "" {
		root = defaultSpoolRoot
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		return nil, denial("disk_unavailable")
	}
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return nil, denial("private_spool_required")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int64(stat.Uid) != int64(os.Getuid()) {
		return nil, denial("private_spool_required")
	} //nolint:gosec // UID is an OS unsigned 32-bit value
	var fs unix.Statfs_t
	if err = unix.Statfs(root, &fs); err != nil || fs.Type == unix.TMPFS_MAGIC || fs.Type == unix.RAMFS_MAGIC {
		return nil, denial("disk_spool_required")
	}
	if fs.Bsize <= 0 || fs.Bavail*uint64(fs.Bsize) < freeReserve { //nolint:gosec // positive statfs block size checked above
		return nil, denial("disk_unavailable")
	}
	work, err := os.MkdirTemp(root, "receive-")
	if err != nil {
		return nil, denial("disk_unavailable")
	}
	body, err := os.OpenFile(filepath.Join(work, "request"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600) //nolint:gosec // private directory created above; never a request path
	if err != nil {
		_ = os.RemoveAll(work)
		return nil, err
	}
	s := &spool{root: work, body: body}
	kept := false
	defer func() {
		if !kept {
			s.close()
		}
	}()
	h := sha256.New()
	limit := min(l.BodyBytes, l.DiskBytes)
	writer := &scratchWriter{ctx: ctx, w: &limitedWriter{w: body, left: limit, code: "body_limit", detail: "pack size > " + formatSize(limit) + " request body limit"}, available: func() (uint64, error) { return diskAvailable(work) }}
	n, err := io.Copy(io.MultiWriter(writer, h), io.LimitReader(&contextReader{ctx, source}, limit+1))
	if err != nil {
		var d denial
		if errors.As(err, &d) {
			return nil, err
		}
		return nil, denial("http_disconnected")
	}
	if n > limit {
		return nil, refused("body_limit", "pack size > %s request body limit", formatSize(limit))
	}
	s.Size = n
	s.Digest = hex.EncodeToString(h.Sum(nil))
	if err = body.Chmod(0400); err != nil {
		return nil, err
	}
	if _, err = body.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	kept = true
	return s, nil
}

const freeReserve uint64 = 64 << 20

// Serialize our free-space check and allocation across handlers in this pod. Other filesystem
// users can still change available space; check again for each bounded copy chunk.
var scratchWrites sync.Mutex

type scratchWriter struct {
	ctx       context.Context
	w         io.Writer
	available func() (uint64, error)
}

func (w *scratchWriter) Write(b []byte) (int, error) {
	scratchWrites.Lock()
	defer scratchWrites.Unlock()
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	free, err := w.available()
	if err != nil || free < freeReserve || uint64(len(b)) > free-freeReserve {
		return 0, denial("disk_unavailable")
	}
	return w.w.Write(b)
}

func diskAvailable(root string) (uint64, error) {
	var fs unix.Statfs_t
	if err := unix.Statfs(root, &fs); err != nil || fs.Bsize <= 0 {
		return 0, denial("disk_unavailable")
	}
	return fs.Bavail * uint64(fs.Bsize), nil //nolint:gosec // positive block size checked above
}

type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (r *contextReader) Read(b []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(b)
}

func (s *spool) verify() error {
	if _, err := s.body.Seek(0, io.SeekStart); err != nil {
		return err
	}
	h := sha256.New()
	n, err := io.Copy(h, s.body)
	if err != nil || n != s.Size || hex.EncodeToString(h.Sum(nil)) != s.Digest {
		return denial("body_identity_changed")
	}
	_, err = s.body.Seek(0, io.SeekStart)
	return err
}

type validation struct {
	Objects       int64 `json:"objects"`
	ExpandedBytes int64 `json:"expanded_bytes"`
	DiskBytes     int64 `json:"disk_bytes"`
	Workflows     bool  `json:"workflows"`
}

// Upstream performs repository-scoped operations. Read and write are separate methods so a
// quarantine seed cannot accidentally publish. Every implementation must bound its responses.
// Push's workflows flag asks for the workflows:write permission in addition to contents:write.
type Upstream interface {
	Refs(context.Context, github.Repo) (map[string]string, error)
	Seed(context.Context, github.Repo, []string, io.Writer) error
	Push(ctx context.Context, repo github.Repo, body io.Reader, workflows bool) ([]byte, error)
	DefaultBranch(context.Context, github.Repo) (string, error)
}

// emptyTreeOID is git's well-known empty tree: the diff base for a new branch whose history
// shares no commit already known to the repository.
const emptyTreeOID = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"

// touchesWorkflowFiles reports whether c's push creates or changes a file under
// .github/workflows/, so the caller knows whether to ask GitHub for the workflows permission in
// addition to contents:write. It diffs from c.Old when the branch already existed; for a new
// branch (c.Old is zero) it diffs from the merge-base with the default branch head (base) —
// commits the repository already has — falling back to the empty tree when the new history
// shares no ancestor with it. Any error here answers true: asking for a permission the push
// turns out not to need is safe, refusing one it does need is not.
func (s *spool) touchesWorkflowFiles(ctx context.Context, l Limits, c commands, base string) bool {
	from := c.Old
	if from == zeroOID {
		from = emptyTreeOID
		if mb, err := s.git(ctx, l, nil, 0, "merge-base", base, c.New); err == nil {
			if trimmed := strings.TrimSpace(string(mb)); oidPattern.MatchString(trimmed) {
				from = trimmed
			}
		}
	}
	out, err := s.git(ctx, l, nil, l.CommandBytes, "diff", "--name-only", "--no-renames", from, c.New, "--", ".github/workflows/")
	return err != nil || len(strings.TrimSpace(string(out))) > 0
}

func (s *spool) validate(ctx context.Context, c commands, repo github.Repo, policy Policy, u Upstream, l Limits, guard func(context.Context) error) (validation, error) {
	var v validation
	if s.scratch != nil {
		if err := s.scratch.validation(l); err != nil {
			return v, err
		}
	}
	if _, err := s.body.Seek(c.Offset, io.SeekStart); err != nil {
		return v, err
	}
	if err := walkPack(&contextReader{ctx, s.body}, l); err != nil {
		return v, err
	}
	if err := guard(ctx); err != nil {
		return v, err
	}
	refs, err := u.Refs(ctx, repo)
	if err != nil {
		return v, err
	}
	old := refs[c.Ref]
	if old == "" {
		old = zeroOID
	}
	if old != c.Old {
		return v, denial("remote_ref_changed")
	}
	base := refs["refs/heads/"+policy.DefaultBranch]
	if base == "" || base == zeroOID {
		return v, denial("default_objects_unavailable")
	}
	if _, err = s.git(ctx, l, nil, 0, "init", "--bare", "--initial-branch=quarantine", "--template="); err != nil {
		return v, err
	}
	seed, err := os.OpenFile(filepath.Join(s.root, "seed.pack"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return v, err
	}
	defer func() { _ = seed.Close() }()
	wants := []string{base}
	if old != zeroOID && old != base {
		wants = append(wants, old)
	}
	if err = guard(ctx); err != nil {
		return v, err
	}
	seedWriter := &scratchWriter{ctx: ctx, w: seed, available: func() (uint64, error) { return diskAvailable(s.root) }}
	allocated, err := s.disk(l)
	if err != nil {
		return v, err
	}
	seedLimit := min(l.BodyBytes, l.DiskBytes-allocated)
	if err = u.Seed(ctx, repo, wants, &limitedWriter{w: seedWriter, left: seedLimit, detail: "seed pack of the existing branches > " + formatSize(seedLimit) + " limit"}); err != nil {
		return v, err
	}
	if _, err = seed.Seek(0, io.SeekStart); err != nil {
		return v, err
	}
	if err = walkPack(&contextReader{ctx, seed}, l); err != nil {
		return v, err
	}
	if _, err = seed.Seek(0, io.SeekStart); err != nil {
		return v, err
	}
	if _, err = s.git(ctx, l, seed, 0, "index-pack", "--stdin", "--strict"); err != nil {
		return v, err
	}
	if _, err = s.body.Seek(c.Offset, io.SeekStart); err != nil {
		return v, err
	}
	if _, err = s.git(ctx, l, s.body, 0, "index-pack", "--stdin", "--fix-thin", "--strict"); err != nil {
		return v, err
	}
	kind, err := s.git(ctx, l, nil, 0, "cat-file", "-t", c.New)
	if err != nil {
		return v, err
	}
	if string(kind) != "commit\n" {
		return v, denial("commit_required")
	}
	if _, err = s.git(ctx, l, nil, 0, "fsck", "--strict", "--no-reflogs", "--no-dangling", c.New); err != nil {
		return v, err
	}
	if c.Old != zeroOID {
		if _, err = s.git(ctx, l, nil, 0, "merge-base", "--is-ancestor", c.Old, c.New); err != nil {
			return v, denial("non_fast_forward")
		}
	}
	v.Workflows = s.touchesWorkflowFiles(ctx, l, c, base)
	inventory, err := s.git(ctx, l, nil, l.Objects*80, "cat-file", "--batch-all-objects", "--batch-check=%(objectname) %(objecttype) %(objectsize)")
	if err != nil {
		return v, err
	}
	for _, line := range strings.Split(strings.TrimSpace(string(inventory)), "\n") {
		f := strings.Fields(line)
		if len(f) != 3 {
			return v, denial("git_inventory")
		}
		size, err := strconv.ParseInt(f[2], 10, 64)
		if err != nil || size < 0 || size > l.ExpandedBytes-v.ExpandedBytes {
			return v, refused("validated_object_limit", "reconstructed objects > %s expanded-size limit", formatSize(l.ExpandedBytes))
		}
		v.Objects++
		v.ExpandedBytes += size
		if v.Objects > l.Objects {
			return v, refused("validated_object_limit", "%d reconstructed objects > %d object limit", v.Objects, l.Objects)
		}
	}
	v.DiskBytes, err = s.disk(l)
	return v, err
}

func (s *spool) disk(l Limits) (int64, error) {
	var size int64
	err := filepath.WalkDir(s.root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			st, err := d.Info()
			if err != nil {
				return err
			}
			size += st.Size()
			if size > l.DiskBytes {
				return refused("disk_limit", "quarantine files > %s scratch disk limit", formatSize(l.DiskBytes))
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	var fs unix.Statfs_t
	if err = unix.Statfs(s.root, &fs); err != nil || fs.Bavail*uint64(fs.Bsize) < 64<<20 { //nolint:gosec // a successful statfs reports a positive block size
		return 0, denial("disk_unavailable")
	} //nolint:gosec // positive block size
	return size, nil
}

func (s *spool) git(ctx context.Context, l Limits, in io.Reader, outputLimit int64, args ...string) ([]byte, error) {
	disk, err := s.disk(l)
	if err != nil {
		return nil, err
	}
	// Git does not write through scratchWriter. Reserve free headroom for its entire remaining
	// allowance before launch; concurrent gate allocations cannot consume it because validation
	// owns the full shared scratch reservation until quarantine cleanup.
	free, err := diskAvailable(s.root)
	if err != nil || free < freeReserve || uint64(l.DiskBytes-disk) > free-freeReserve { //nolint:gosec // disk() checked 0 <= disk <= DiskBytes
		return nil, denial("disk_unavailable")
	}
	if outputLimit <= 0 {
		outputLimit = l.CommandBytes
	}
	ctx, cancel := context.WithTimeout(ctx, l.Timeout)
	defer cancel()
	argv := []string{fmt.Sprintf("--as=%d", gitAddressSpaceBytes), fmt.Sprintf("--cpu=%d", gitCPUSeconds), fmt.Sprintf("--fsize=%d", (l.DiskBytes-disk)/4), "--nofile=64", "--", "/usr/bin/git",
		"-c", "core.hooksPath=/dev/null", "-c", "protocol.allow=never", "-c", "gc.auto=0", "--git-dir=" + filepath.Join(s.root, "repo.git")}
	argv = append(argv, args...)
	cmd := exec.CommandContext(ctx, "/usr/bin/prlimit", argv...) //nolint:gosec // argv is internal, client OIDs have been validated; no shell.
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LANG=C", "HOME=" + s.root, "XDG_CONFIG_HOME=" + s.root, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null", "GIT_NO_REPLACE_OBJECTS=1", "GIT_TERMINAL_PROMPT=0"}
	var out, stderr bytes.Buffer
	cmd.Stdin = in
	stdout := &limitedWriter{w: &out, left: outputLimit}
	stdoutLimit := outputLimit
	stderrW := &limitedWriter{w: &stderr, left: l.CommandBytes}
	cmd.Stdout = stdout
	cmd.Stderr = stderrW
	cmd.WaitDelay = time.Second
	if err = cmd.Run(); err != nil {
		step := gitStep(args)
		switch {
		case ctx.Err() != nil:
			return nil, refused("validation_timeout", "git %s did not finish within the %s validation time limit", step, l.Timeout)
		case stdout.hit:
			return nil, refused("git_validation", "git %s output > %s limit", step, formatSize(stdoutLimit))
		case stderrW.hit:
			return nil, refused("git_validation", "git %s error output > %s limit", step, formatSize(l.CommandBytes))
		}
		return nil, refused("git_validation", "git %s failed: %s", step, gitFailure(err, stderr.String()))
	}
	if _, err = s.disk(l); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// Per-process caps applied to every quarantine git subprocess through prlimit.
const (
	gitAddressSpaceBytes = 1 << 30
	gitCPUSeconds        = 30
)

// gitStep names the git command in a refusal: its subcommand and flags, never an argument that
// came from the client (object names, revisions).
func gitStep(args []string) string {
	if len(args) == 0 {
		return "command"
	}
	step := []string{args[0]}
	for _, a := range args[1:] {
		if strings.HasPrefix(a, "--") && !strings.Contains(a, "=") {
			step = append(step, a)
		}
	}
	return strings.Join(step, " ")
}

// gitFailure says why a quarantine git subprocess failed, from its exit status or signal and a
// closed set of classes recognised in its stderr. Git's own text is never passed on.
func gitFailure(err error, stderr string) string {
	reason := "could not run"
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		reason = fmt.Sprintf("exit status %d", exit.ExitCode())
		if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			switch status.Signal() {
			case syscall.SIGXCPU:
				reason = fmt.Sprintf("killed at the %d s CPU-time limit", gitCPUSeconds)
			case syscall.SIGXFSZ:
				reason = "killed for exceeding the file size limit"
			default:
				reason = fmt.Sprintf("killed by signal %d", int(status.Signal()))
			}
		}
	}
	lower := strings.ToLower(stderr)
	for _, class := range []struct{ hint, why string }{
		{"out of memory", fmt.Sprintf("out of memory (limit %s address space)", formatSize(gitAddressSpaceBytes))},
		{"cannot allocate memory", fmt.Sprintf("out of memory (limit %s address space)", formatSize(gitAddressSpaceBytes))},
		{"no space left", "out of scratch disk"},
		{"did not receive expected object", "objects missing from the pushed pack"},
		{"broken link", "objects missing from the pushed history"},
		{"missing", "objects missing from the pushed history"},
		{"fsck error", "an object failed the strict object check"},
		{"error in ", "an object failed the strict object check"},
		{"warning in ", "an object failed the strict object check"},
	} {
		if strings.Contains(lower, class.hint) {
			return reason + "; " + class.why
		}
	}
	return reason
}

type limitedWriter struct {
	w      io.Writer
	left   int64
	code   string
	detail string // the rule and limit, shown to the client with the code
	hit    bool   // a write was refused for exceeding the limit
}

func (w *limitedWriter) Write(b []byte) (int, error) {
	if int64(len(b)) > w.left {
		w.hit = true
		code := w.code
		if code == "" {
			code = "response_limit"
		}
		if w.detail != "" {
			return 0, refused(code, "%s", w.detail)
		}
		return 0, denial(code)
	}
	n, err := w.w.Write(b)
	w.left -= int64(n)
	return n, err
}
