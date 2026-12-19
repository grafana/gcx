package flow

import "regexp"

// Redacted replaces a removed secret in text.
const Redacted = "[redacted]"

var (
	// PEM private keys, including ones escaped onto a single line.
	pemKeyPattern = regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?(?:-----END [A-Z ]*PRIVATE KEY-----|$)`)
	// Authorization header values.
	authHeaderPattern = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=-]{8,}`)
	// Google OAuth access tokens and JSON Web Tokens.
	googleTokenPattern = regexp.MustCompile(`\bya29\.[A-Za-z0-9._-]+`)
	jwtPattern         = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]*`)
	// JSON values and query parameters whose names look secret.
	jsonSecretPattern  = regexp.MustCompile(`(?i)("[a-z_]*(?:secret|password|private_?key|access_token|refresh_token|assertion)[a-z_]*"\s*:\s*)"(?:[^"\\]|\\.)*"`)
	querySecretPattern = regexp.MustCompile(`(?i)(\b[a-z_]*(?:secret|password|access_token|refresh_token|assertion)[a-z_]*=)[^&\s"']+`)
)

// Redact removes credentials from text that is about to be shown to a person or
// written to a log: private key blocks, bearer tokens, OAuth tokens and values
// of secret-looking fields. It is a safety net for error text from remote
// services, not a reason to put credentials in messages.
func Redact(s string) string {
	s = pemKeyPattern.ReplaceAllString(s, Redacted)
	s = authHeaderPattern.ReplaceAllString(s, "${1} "+Redacted)
	s = googleTokenPattern.ReplaceAllString(s, Redacted)
	s = jwtPattern.ReplaceAllString(s, Redacted)
	s = jsonSecretPattern.ReplaceAllString(s, `${1}"`+Redacted+`"`)
	return querySecretPattern.ReplaceAllString(s, "${1}"+Redacted)
}
