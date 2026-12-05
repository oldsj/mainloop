package github

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
)

// ErrSeedFraming means a seed was asked for a malformed commit id, or GitHub's answer did not
// start the way a packfile response must.
var ErrSeedFraming = errors.New("github: malformed seed request or answer")

var seedOID = regexp.MustCompile(`^[0-9a-f]{40}$`)

// Seed streams a packfile of the given commits from repo to out with a repository-scoped
// contents:read installation token, minted and used here and never returned. It sends no "have"
// lines, so GitHub answers with every object reachable from wants.
func (a *App) Seed(ctx context.Context, repo Repo, wants []string, out io.Writer) error {
	var body []byte
	for _, oid := range wants {
		if !seedOID.MatchString(oid) || oid == "0000000000000000000000000000000000000000" {
			return ErrSeedFraming
		}
		body = append(body, pkt("want "+oid+"\n")...)
	}
	body = append(body, "0000"...)
	body = append(body, pkt("done\n")...)
	resp, err := a.GitFetch(ctx, repo, GitFetch{Body: bytes.NewReader(body)})
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if line, err := readPkt(resp.Body); err != nil || line != "NAK\n" {
		return ErrSeedFraming
	}
	if _, err := io.Copy(out, resp.Body); err != nil {
		return ErrUnavailable
	}
	return nil
}

func pkt(s string) []byte { return append(fmt.Appendf(nil, "%04x", len(s)+4), s...) }

// readPkt reads one data pkt-line; a flush or a malformed header is an error.
func readPkt(r io.Reader) (string, error) {
	var head [4]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		return "", ErrSeedFraming
	}
	n, err := strconv.ParseUint(string(head[:]), 16, 16)
	if err != nil || n < 4 || n > 65520 {
		return "", ErrSeedFraming
	}
	b := make([]byte, n-4)
	if _, err := io.ReadFull(r, b); err != nil {
		return "", ErrSeedFraming
	}
	return string(b), nil
}
