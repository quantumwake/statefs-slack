package core

import (
	"regexp"
	"strings"
)

// secretPatterns are the shapes of text that must never go to a public
// Slack channel (SPEC §4.2 step 5). `no-slack` is opt-out; this list is
// the floor under it.
//
// statefs mints two tokens, "en_" (enrollment, single use) and "in_"
// (invitation, reusable), each 32 random bytes in base64url, and hands
// them out in URLs such as …/enroll#en_…, …/enroll#in_… and
// …/enroll?p=1#in_… (statefs docs/cluster/ENROLLMENT.md).
var secretPatterns = []*regexp.Regexp{
	// a statefs enrollment or invitation URL
	regexp.MustCompile(`/enroll[#?]\S*?\b(?:en|in)_[A-Za-z0-9_-]{6,}`),
	// a Slack token
	regexp.MustCompile(`\b(?:xox[abeoprs]|xapp)-[A-Za-z0-9-]{4,}`),
	// a private key block: PEM, OpenSSH, PGP
	regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----`),
	// a bearer token, and Basic credentials in an Authorization header
	regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/=-]{16,}`),
	regexp.MustCompile(`(?i)\bauthorization:\s*basic\s+[A-Za-z0-9+/]{8,}={0,2}`),
	// a JWT: two base64url JSON objects ({" is eyJ) and a signature, which
	// may be empty
	regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]*`),
	// a URL with a password: scheme://user:password@host (a DSN)
	regexp.MustCompile(`\b[A-Za-z][A-Za-z0-9+.-]{1,20}://[^\s:/@]*:[^\s@/]+@[^\s/]+`),
	// an AWS access key id, and an AWS secret key set in a config line
	regexp.MustCompile(`\b(?:AKIA|ASIA|ABIA|ACCA)[A-Z0-9]{16}\b`),
	regexp.MustCompile(`(?i)\baws_secret_access_key\s*[=:]\s*[A-Za-z0-9/+=]{30,}`),
	// a GitHub token: classic (ghp_, gho_, ghu_, ghs_, ghr_) and fine-grained
	regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{36}\b`),
	regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{22,}`),
}

// bareToken is a statefs token outside a URL. Random base64url of 32
// bytes holds a digit or a capital letter; a snake_case name such as
// in_flight_requests_total holds neither, so it is not a token.
var bareToken = regexp.MustCompile(`\b(?:en|in)_[A-Za-z0-9_-]{24,}`)

// LooksSecret tells if text looks like a secret: a statefs enrollment or
// invitation URL or token, a Slack token (xoxb-, xapp-, xoxp- and kin), a
// private key block, a bearer token, Basic credentials, a JWT, a URL with
// a password (a DSN), an AWS key or a GitHub token. It errs toward keeping
// text in: a post that trips it stays out of Slack, is counted, and is
// still in the conversation.
func LooksSecret(text string) bool {
	for _, re := range secretPatterns {
		if re.MatchString(text) {
			return true
		}
	}
	for _, tok := range bareToken.FindAllString(text, -1) {
		if strings.ContainsFunc(tok[3:], func(r rune) bool { return r >= '0' && r <= '9' || r >= 'A' && r <= 'Z' }) {
			return true
		}
	}
	return false
}
