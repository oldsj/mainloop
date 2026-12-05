// Package secretscan finds credential-shaped text in what the owner or an agent writes for later
// agents to read (owner instructions, owner memory), so a pasted secret is refused rather than
// rendered into every brief. It reports rule names, never the matched text.
package secretscan

import "regexp"

// secretRules are high-precision patterns: known credential formats, key material, credentials in
// URLs and literal credential assignments. There is no generic entropy rule, which code or minified
// text quoted in instructions would trip.
var secretRules = []struct {
	name string
	re   *regexp.Regexp
}{
	{"private_key", regexp.MustCompile(`-----BEGIN (?:[A-Z0-9]+ )*PRIVATE KEY(?: BLOCK)?-----`)},
	{"github_token", regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{36,}|github_pat_[A-Za-z0-9_]{60,})`)},
	{"aws_access_key", regexp.MustCompile(`\b(?:AKIA|ASIA)[A-Z0-9]{16}\b`)},
	{"slack_token", regexp.MustCompile(`\bxox[abposr]-[A-Za-z0-9-]{10,}`)},
	{"anthropic_key", regexp.MustCompile(`\bsk-ant-[A-Za-z0-9_-]{20,}`)},
	{"openai_key", regexp.MustCompile(`\bsk-(?:(?:proj|svcacct|admin)-[A-Za-z0-9_-]{40,}|[A-Za-z0-9]{20}T3BlbkFJ[A-Za-z0-9]{20})`)},
	{"google_api_key", regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}\b`)},
	{"stripe_key", regexp.MustCompile(`\b(?:sk|rk)_live_[A-Za-z0-9]{20,}`)},
	{"jwt", regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}`)},
	// user:password@ in a URL, with a literal password (not a ${VAR} or $VAR reference).
	{"url_credentials", regexp.MustCompile(`\b[a-z][a-z0-9+.-]*://[^/\s:@"'<>]+:[^/\s@"'<>$]{3,}@`)},
	// An environment-style assignment of a literal to an upper-case credential name.
	{"credential_assignment", regexp.MustCompile(`(?m)^\s*(?:export\s+)?[A-Z][A-Z0-9_]*(?:TOKEN|SECRET|PASSWORD|PASSWD|API_KEY|APIKEY|ACCESS_KEY)\s*=\s*["']?[^\s"'$]{12,}`)},
	// A JSON or YAML credential key holding a literal.
	{"credential_value", regexp.MustCompile(`(?i)["']?\b(?:api[_-]?key|access[_-]?token|auth[_-]?token|client[_-]?secret|secret[_-]?key|password)["']?\s*:\s*["'][^"'\s$]{12,}["']`)},
}

// Scan returns the name of every rule that matches text, in rule order; none for ordinary text.
func Scan(text string) []string {
	var out []string
	for _, r := range secretRules {
		if r.re.MatchString(text) {
			out = append(out, r.name)
		}
	}
	return out
}
