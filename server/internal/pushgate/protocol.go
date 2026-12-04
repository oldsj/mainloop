// Package pushgate validates and publishes one feature-branch update through smart HTTP.
// Client packets supply proposed data, never identity or publication authority.
package pushgate

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/oldsj/mainloop/server/internal/gitref"
)

const zeroOID = "0000000000000000000000000000000000000000"
const capabilities = "report-status side-band-64k ofs-delta object-format=sha1 agent=mainloop"

var oidPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)
var agentPattern = regexp.MustCompile(`^agent=[A-Za-z0-9./_+-]{1,128}$`)

type denial string

func (d denial) Error() string { return string(d) }

// refusal is a denial that also names the rule and the limit it applied, for example "pack has
// 120000 objects > 100000 object limit". The detail reaches the client and the refusal log beside
// the closed code, so it may hold only what the gate computed itself: numbers, rule names, and ref
// or branch names that already passed gitref validation. Never put request text, exception text or
// git's stderr in it.
type refusal struct {
	code   denial
	detail string
}

func (r refusal) Error() string { return string(r.code) }
func (r refusal) Unwrap() error { return r.code }

func refused(code, format string, args ...any) error {
	return refusal{denial(code), fmt.Sprintf(format, args...)}
}

// detailOf returns the rule description attached to err, or "" for a bare code.
func detailOf(err error) string {
	var r refusal
	if errors.As(err, &r) {
		return r.detail
	}
	return ""
}

// formatSize renders a byte count for a refusal: "45.2 MiB", "3.0 KiB" or "17 B".
func formatSize(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

type Update struct {
	Old string `json:"old"`
	New string `json:"new"`
	Ref string `json:"ref"`
}
type commands struct {
	Update
	Offset   int64
	Sideband bool
}

func pkt(b []byte) []byte { return append(fmt.Appendf(nil, "%04x", len(b)+4), b...) }
func packet(r io.Reader) ([]byte, bool, error) {
	var head [4]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		return nil, false, denial("pkt_header")
	}
	for _, b := range head {
		if !strings.ContainsRune("0123456789abcdefABCDEF", rune(b)) {
			return nil, false, denial("pkt_header")
		}
	}
	n, err := strconv.ParseUint(string(head[:]), 16, 16)
	if err != nil {
		return nil, false, denial("pkt_header")
	}
	if n == 0 {
		return nil, true, nil
	}
	if n < 4 || n > 65520 {
		return nil, false, denial("pkt_length")
	}
	b := make([]byte, n-4)
	if _, err := io.ReadFull(r, b); err != nil {
		return nil, false, denial("pkt_truncated")
	}
	return b, false, nil
}

func receiveCommands(r io.ReadSeeker, limit int64) (commands, error) {
	var c commands
	seen := map[string]bool{}
	count := 0
	for {
		b, end, err := packet(r)
		if err != nil {
			return c, err
		}
		offset, err := r.Seek(0, io.SeekCurrent)
		if err != nil {
			return c, err
		}
		if offset > limit {
			return c, denial("command_limit")
		}
		if end {
			c.Offset = offset
			break
		}
		if bytes.HasPrefix(b, []byte("shallow ")) {
			oid := strings.TrimSuffix(string(b[8:]), "\n")
			if count > 0 || !oidPattern.MatchString(oid) || oid == zeroOID || seen[oid] {
				return c, denial("shallow_invalid")
			}
			seen[oid] = true
			continue
		}
		count++
		if count > 1 {
			return c, denial("single_ref_required")
		}
		if bytes.Count(b, []byte{0}) != 1 {
			return c, denial("capability_placement")
		}
		line, caps, _ := bytes.Cut(b, []byte{0})
		words := strings.Split(strings.TrimPrefix(strings.TrimSuffix(string(caps), "\n"), " "), " ")
		capSeen := map[string]bool{}
		agents := 0
		for _, w := range words {
			if capSeen[w] {
				return c, denial("capability_duplicate")
			}
			capSeen[w] = true
			switch w {
			case "report-status", "ofs-delta", "object-format=sha1":
			case "side-band-64k":
				c.Sideband = true
			default:
				if !agentPattern.MatchString(w) {
					return c, denial("unsupported_capability")
				}
				agents++
			}
		}
		if !capSeen["report-status"] || agents > 1 {
			return c, denial("unsupported_capability")
		}
		fields := strings.Split(strings.TrimSuffix(string(line), "\n"), " ")
		if len(fields) != 3 || !oidPattern.MatchString(fields[0]) || !oidPattern.MatchString(fields[1]) || !gitref.Valid(fields[2]) {
			return c, denial("command_invalid")
		}
		c.Update = Update{fields[0], fields[1], fields[2]}
	}
	if count != 1 {
		return c, denial("single_ref_required")
	}
	return c, nil
}

// advertisedRef is one ref in the receive-pack advertisement. The advertisement is information
// only: git uses each advertised object as a base for a thin pack, and nothing in it grants a write.
// Which ref a push may update is decided by Policy.update when the push arrives.
type advertisedRef struct{ name, oid string }

// advertisement lists the refs a client may use as pack bases, in the order given; the first
// carries the capabilities. With none it sends git's capabilities line for an empty repository.
func advertisement(refs []advertisedRef) []byte {
	b := pkt([]byte("# service=git-receive-pack\n"))
	b = append(b, []byte("0000")...)
	if len(refs) == 0 {
		refs = []advertisedRef{{"capabilities^{}", zeroOID}}
	}
	for i, ref := range refs {
		line := ref.oid + " " + ref.name
		if i == 0 {
			line += "\x00" + capabilities
		}
		b = append(b, pkt([]byte(line+"\n"))...)
	}
	return append(b, []byte("0000")...)
}

// receiveAdvertisement advertises the task's branch when it exists and the default branch, so a
// first push of a new branch finds a common base and sends only its own commits. Refs is the
// upstream's read advertisement. Names sort as git sorts them, so the order is stable.
func receiveAdvertisement(refs map[string]string, branch, defaultBranch string) []byte {
	var out []advertisedRef
	for _, name := range []string{"refs/heads/" + branch, "refs/heads/" + defaultBranch} {
		if oid := refs[name]; oid != "" && oid != zeroOID && !slices.ContainsFunc(out, func(r advertisedRef) bool { return r.name == name }) {
			out = append(out, advertisedRef{name, oid})
		}
	}
	slices.SortFunc(out, func(a, b advertisedRef) int { return strings.Compare(a.name, b.name) })
	return advertisement(out)
}

func advertisedRefs(data []byte, service string) (map[string]string, error) {
	r := bytes.NewReader(data)
	b, end, err := packet(r)
	if err != nil || end || string(b) != "# service="+service+"\n" {
		return nil, denial("upstream_advertisement")
	}
	if _, end, err = packet(r); err != nil || !end {
		return nil, denial("upstream_advertisement")
	}
	refs := map[string]string{}
	first := true
	for {
		b, end, err = packet(r)
		if err != nil {
			return nil, denial("upstream_advertisement")
		}
		if end {
			break
		}
		if bytes.Contains(b, []byte{0}) {
			if !first || bytes.Count(b, []byte{0}) != 1 {
				return nil, denial("upstream_advertisement")
			}
			line, caps, _ := bytes.Cut(b, []byte{0})
			b = line
			for _, c := range strings.Fields(string(caps)) {
				if strings.HasPrefix(c, "object-format=") && c != "object-format=sha1" {
					return nil, denial("upstream_object_format")
				}
			}
		}
		first = false
		f := strings.Split(strings.TrimSuffix(string(b), "\n"), " ")
		if len(f) != 2 || !oidPattern.MatchString(f[0]) || refs[f[1]] != "" {
			return nil, denial("upstream_advertisement")
		}
		if f[1] != "HEAD" && f[1] != "capabilities^{}" && (!strings.HasPrefix(f[1], "refs/") || !gitref.Valid(strings.TrimSuffix(f[1], "^{}"))) {
			return nil, denial("upstream_advertisement")
		}
		refs[f[1]] = f[0]
	}
	if r.Len() != 0 {
		return nil, denial("upstream_advertisement")
	}
	return refs, nil
}

func report(c commands, accepted bool) []byte {
	status := "ng " + c.Ref + " upstream_rejected\n"
	if accepted {
		status = "ok " + c.Ref + "\n"
	}
	b := append(pkt([]byte("unpack ok\n")), pkt([]byte(status))...)
	b = append(b, []byte("0000")...)
	if c.Sideband {
		b = append(pkt(append([]byte{1}, b...)), []byte("0000")...)
	}
	return b
}

func receipt(data []byte, c commands) (bool, error) {
	if c.Sideband {
		r := bytes.NewReader(data)
		var inner []byte
		for {
			b, end, err := packet(r)
			if err != nil {
				return false, denial("upstream_receipt")
			}
			if end {
				break
			}
			if len(b) == 0 || (b[0] != 1 && b[0] != 2) {
				return false, denial("upstream_receipt")
			}
			if b[0] == 1 {
				inner = append(inner, b[1:]...)
			}
		}
		if r.Len() != 0 {
			return false, denial("upstream_receipt")
		}
		data = inner
	}
	r := bytes.NewReader(data)
	unpack, end, err := packet(r)
	if err != nil || end || !safeLine(unpack, "unpack ") {
		return false, denial("upstream_receipt")
	}
	status, end, err := packet(r)
	if err != nil || end {
		return false, denial("upstream_receipt")
	}
	if _, end, err = packet(r); err != nil || !end || r.Len() != 0 {
		return false, denial("upstream_receipt")
	}
	if string(status) == "ok "+c.Ref+"\n" && string(unpack) == "unpack ok\n" {
		return true, nil
	}
	if safeLine(status, "ng "+c.Ref+" ") {
		return false, nil
	}
	return false, denial("upstream_receipt")
}

func safeLine(b []byte, prefix string) bool {
	if !bytes.HasPrefix(b, []byte(prefix)) || !bytes.HasSuffix(b, []byte("\n")) || len(b) <= len(prefix)+1 {
		return false
	}
	for _, v := range b[:len(b)-1] {
		if v < 32 || v == 127 {
			return false
		}
	}
	return true
}
