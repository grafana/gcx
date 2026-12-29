package feedback

import (
	"net"
	"regexp"
	"strings"
)

// scrubRule replaces every match of re. When replace is set it decides the
// replacement for each match; otherwise repl is used with regexp expansion.
type scrubRule struct {
	re      *regexp.Regexp
	repl    string
	replace func(match string) string
}

// Rules run in order, and the order matters:
//   - Whole http(s) URLs go first, so their user info, hosts and paths
//     disappear in one piece.
//   - Token formats run before key=value secrets, so a value that is already
//     redacted is left alone.
//   - Emails run before bare stack hosts, so an address at a stack domain is
//     reported as an email.
//   - IPv6 runs before IPv4, so an IPv4-mapped address (::ffff:10.0.0.1) and
//     a zone suffix (fe80::1%en0) are replaced whole.
//   - Quoted secret values are replaced up to the closing quote, so a
//     passphrase with spaces goes in one piece.
//
//nolint:gochecknoglobals // compiled once, read-only
var scrubRules = []scrubRule{
	{re: regexp.MustCompile(`(?i)\bhttps?://[^\s"'<>` + "`" + `]+`), repl: "<redacted:url>"},
	{re: regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]*://)[^\s/@:]+:[^\s/@]*@`), repl: "${1}<redacted:userinfo>@"},
	// Digest and custom schemes can include spaces and quoted parameters.
	{re: regexp.MustCompile(`(?i)(\bauthorization"?[ \t]*[:=][ \t]*)(?:"(?:[^"\\\r\n]|\\.)*"|'(?:[^'\\\r\n]|\\.)*'|[^\r\n]+)`), repl: "${1}<redacted:auth>"},
	{re: regexp.MustCompile(`(?i)\b(bearer|basic)(\s+)([A-Za-z0-9\-._~+/]{8,}=*)`), replace: redactAuthScheme},
	// Consume the rest of an unquoted line since a cookie list can contain spaces.
	{re: regexp.MustCompile(`(?i)\b((?:set-)?cookie"?\s*[:=]\s*)(?:"(?:[^"\\]|\\.)*"|[^\r\n"]+)`), repl: "${1}<redacted:secret>"},
	{re: regexp.MustCompile(`((?:^|\s)-u\s+|--user[\s=]+)"?[^\s:"]+:[^\s"]+"?`), repl: "${1}<redacted:userinfo>"},
	{re: regexp.MustCompile(`\beyJrIjoi[A-Za-z0-9+/=]+`), repl: "<redacted:token>"},
	{re: regexp.MustCompile(`\beyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]*`), repl: "<redacted:token>"},
	{re: regexp.MustCompile(`\b(?:glc_|glsa[_-])[A-Za-z0-9+/=_-]{8,}`), repl: "<redacted:token>"},
	{re: regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{16,}|github_pat_[A-Za-z0-9_]{16,})`), repl: "<redacted:token>"},
	{re: regexp.MustCompile(`\bxox[abpr]-[A-Za-z0-9-]{8,}`), repl: "<redacted:token>"},
	{re: regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`), repl: "<redacted:token>"},
	{re: regexp.MustCompile(`(?i)(` + secretKey + `"?\s*[:=]\s*)"(?:[^"\\]|\\.)*"`), repl: `${1}"<redacted:secret>"`},
	{re: regexp.MustCompile(`(?i)(` + secretKey + `"?\s*[:=]\s*)'(?:[^'\\]|\\.)*'`), repl: `${1}'<redacted:secret>'`},
	{re: regexp.MustCompile(`(?i)(` + secretKey + `"?\s*[:=]\s*"?)([^\s"',;&<]+)`), repl: "${1}<redacted:secret>"},
	{re: regexp.MustCompile(`(?i)(--` + secretKey + `\s+)"(?:[^"\\]|\\.)*"`), repl: `${1}"<redacted:secret>"`},
	{re: regexp.MustCompile(`(?i)(--` + secretKey + `\s+)'(?:[^'\\]|\\.)*'`), repl: `${1}'<redacted:secret>'`},
	{re: regexp.MustCompile(`(?i)(--` + secretKey + `\s+)([^\s"',;&<-][^\s"',;&<]*)`), repl: "${1}<redacted:secret>"},
	{re: regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*\.[A-Za-z]{2,}`), repl: "<redacted:email>"},
	{re: regexp.MustCompile(`(?i)\b(?:[a-z0-9-]+\.)+grafana(?:-dev|-ops)?\.net\b`), repl: "<redacted:host>"},
	{re: regexp.MustCompile(`(?i)(?:[0-9a-f]{0,4}:){2,7}(?:(?:\d{1,3}\.){3}\d{1,3}|[0-9a-f]{0,4})(?:%[0-9a-z_.-]+)?`), replace: redactIPv6},
	{re: regexp.MustCompile(`\b(?:(?:25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)\.){3}(?:25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)\b`), repl: "<redacted:ip>"},
	{re: regexp.MustCompile(`[A-Za-z]:\\{1,2}Users\\{1,2}[^\\\s"':,;]+\\{1,2}`), repl: "~/"},
	{re: regexp.MustCompile(`[A-Za-z]:\\{1,2}Users\\{1,2}[^\\\s"':,;]+`), repl: "~"},
	{re: regexp.MustCompile(`(?:/Users|/home)/[^/\s"':,;]+`), repl: "~"},
}

// secretFieldName matches a --field key that names a secret. Keys and
// values are scrubbed separately, so key=value rules never see the pair.
var secretFieldName = regexp.MustCompile(`(?i)^(?:[a-z0-9_.-]*(?:cookie|auth|credential|session)[a-z0-9_.-]*|` + secretKey + `)$`)

// secretKey matches a key name that holds a secret, with any prefix or suffix
// (GRAFANA_TOKEN, cloud-token, access_token, db_password).
//
//nolint:gosec // G101: a pattern for recognising secret key names, not a credential
const secretKey = `[a-z0-9_.-]*(?:token|secret|passwd|password|api[_-]?key|access[_-]?key|private[_-]?key)[a-z0-9_-]*`

// redactAuthScheme redacts a Bearer or Basic credential. The credential must
// look like one, with a digit, base64 punctuation or an uppercase letter after
// the first, so prose such as "basic authentication" is left alone.
func redactAuthScheme(match string) string {
	fields := strings.Fields(match)
	if len(fields) != 2 || !looksLikeCredential(fields[1]) {
		return match
	}
	return fields[0] + " <redacted:auth>"
}

func looksLikeCredential(s string) bool {
	if strings.ContainsAny(s, "0123456789+/=_-.~") {
		return true
	}
	return len(s) > 1 && strings.ToLower(s[1:]) != s[1:]
}

// redactIPv6 redacts a candidate only when it parses as an IPv6 address, so
// clock times and MAC addresses survive. Hex fragments such as d::de in std::deque
// can still look like valid addresses.
func redactIPv6(match string) string {
	// "addr:2001:db8::1" yields the candidate ":2001:db8::1". Keep the
	// separator and check the address after it.
	if strings.HasPrefix(match, ":") && !strings.HasPrefix(match, "::") {
		if r := redactIPv6(match[1:]); r != match[1:] {
			return ":" + r
		}
		return match
	}
	// Check the address without its zone, but return the match untouched when
	// it is not one, so text like 12:30:45%2B01 keeps its tail.
	addr, _, _ := strings.Cut(match, "%")
	if net.ParseIP(addr) == nil {
		return match
	}
	groups := 0
	for g := range strings.SplitSeq(addr, ":") {
		if g != "" {
			groups++
		}
	}
	if groups == 0 || (groups < 2 && !strings.HasPrefix(addr, "::")) {
		return match
	}
	return "<redacted:ip>"
}

// Scrub replaces anything in s that could identify a person, an organisation,
// a stack, or a credential with a <redacted:KIND> placeholder, and home
// directory paths with ~. It is applied to every key and value before
// feedback is printed by --dry-run or sent.
func Scrub(s string) string {
	for _, rule := range scrubRules {
		if rule.replace != nil {
			s = rule.re.ReplaceAllStringFunc(s, rule.replace)
			continue
		}
		s = rule.re.ReplaceAllString(s, rule.repl)
	}
	return s
}

// ScrubField scrubs one --field pair. When the key names a secret the whole
// value is replaced.
func ScrubField(key, value string) (string, string) {
	if secretFieldName.MatchString(strings.TrimSpace(key)) {
		return Scrub(key), "<redacted:secret>"
	}
	return Scrub(key), Scrub(value)
}
