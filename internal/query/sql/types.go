// Package sql holds the shared building blocks for SQL-style Grafana datasources
// (postgres, mysql, ClickHouse, Athena) that query via Grafana's unified
// datasource query API and render row-oriented results. The common response shape, table formatting,
// response parsing, LIMIT clamping, and the raw-SQL request body live here.
// Dialect packages keep their schema discovery and LIMIT bail rules, and build
// their own request body when the plugin needs more than BuildRawQueryBody
// models: a non-string "format" (ClickHouse, Athena) or extra fields such as
// Athena's connectionArgs.
package sql

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// QueryResponse holds the parsed row-oriented result of a SQL datasource query.
type QueryResponse struct {
	Columns []Column `json:"columns"`
	Rows    [][]any  `json:"rows"`

	// Notices carries warning/error-severity notices the datasource plugin
	// attached to the result (e.g. "Results have been limited to N ..."). It is
	// surfaced to the user out-of-band (stderr) and excluded from serialized
	// output so it never pollutes the `-o json`/`-o yaml` data document.
	Notices []string `json:"-"`
}

// Column describes a result column.
type Column struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

var limitClauseRe = regexp.MustCompile(`(?i)\bLIMIT\s+(\d+)\s*$`)

// EnforceLimit ensures the SQL has a trailing LIMIT clause within bounds and
// reports whether the emitted row cap is lower than what was requested — an
// existing LIMIT capped down to maxLimit, or a requested limit above maxLimit
// applied as the injected default — so callers can warn the user instead of
// truncating silently.
// If limit is 0, enforcement is disabled (pass-through). The bail predicate
// lets each dialect opt out for statements where appending a LIMIT is invalid
// or unwanted (SHOW/DESCRIBE/EXPLAIN, LIMIT … OFFSET, dialect-specific clauses).
func EnforceLimit(sql string, limit, maxLimit int, bail func(string) bool) (string, bool) {
	if limit == 0 {
		return sql, false
	}

	if bail != nil && bail(sql) {
		return sql, false
	}

	trimmed := strings.TrimRight(sql, "; \t\r\n")
	suffix := sql[len(trimmed):]

	if m := limitClauseRe.FindStringSubmatchIndex(trimmed); m != nil {
		existing, _ := strconv.Atoi(trimmed[m[2]:m[3]])
		if existing > maxLimit {
			return trimmed[:m[2]] + strconv.Itoa(maxLimit) + trimmed[m[3]:] + suffix, true
		}
		return sql, false
	}

	capped := limit > maxLimit
	if capped {
		limit = maxLimit
	}
	return trimmed + " LIMIT " + strconv.Itoa(limit) + suffix, capped
}

// EffectiveLimit clamps a requested --limit to maxLimit. It returns 0 when
// limit <= 0, meaning row-count enforcement is disabled.
func EffectiveLimit(limit, maxLimit int) int {
	if limit <= 0 {
		return 0
	}
	if limit > maxLimit {
		return maxLimit
	}
	return limit
}

// EnforceLimitSentinel injects "LIMIT eff+1" so the caller can detect
// truncation, where eff = min(limit, maxLimit). It returns the SQL to execute,
// the effective row cap to display to the user (eff), and whether gcx injected
// a fresh sentinel cap. When capped is true, run the query and pass the
// response to (*QueryResponse).Truncate(eff): if it reports rows were
// dropped, warn the user with TruncationHint. When capped is false
// (enforcement disabled, statement bailed, or a user-supplied LIMIT within
// maxLimit was respected) the caller must not truncate or warn — the row
// count already reflects the user's own intent.
//
// A user-supplied LIMIT that itself exceeds maxLimit is also sentineled
// (maxLimit+1, eff reported as maxLimit) rather than clamped to an exact
// maxLimit and reported as uncapped: the caller can only tell the user their
// own LIMIT was lowered by actually detecting the dropped rows, not by
// assuming a high literal always means more rows existed.
//
// Deliberately independent of EnforceLimit rather than sharing its internals:
// the two report a fresh-injection bool with different meanings (EnforceLimit's
// covers an existing-LIMIT clamp too; this one only covers a fresh sentinel
// inject), and EnforceLimit's callers (mysql, postgres) already ship on the
// simpler contract. Coupling them through one low-level helper would risk
// silently changing that shipped behavior for an unrelated caller's benefit.
func EnforceLimitSentinel(sql string, limit, maxLimit int, bail func(string) bool) (string, int, bool) {
	eff := EffectiveLimit(limit, maxLimit)
	if eff == 0 {
		return sql, 0, false
	}
	if bail != nil && bail(sql) {
		return sql, eff, false
	}

	trimmed := strings.TrimRight(sql, "; \t\r\n")
	suffix := sql[len(trimmed):]

	if m := limitClauseRe.FindStringSubmatchIndex(trimmed); m != nil {
		existing, _ := strconv.Atoi(trimmed[m[2]:m[3]])
		if existing > maxLimit {
			// The user's own LIMIT exceeds the ceiling, so maxLimit — not the
			// --limit flag's eff — is the cap actually in effect here. Sentinel
			// it (maxLimit+1) like the fresh-inject path below, rather than
			// clamping to an exact maxLimit, so the caller's Truncate+warn can
			// tell whether the query really had more rows than the ceiling
			// allows instead of assuming it silently.
			return trimmed[:m[2]] + strconv.Itoa(maxLimit+1) + trimmed[m[3]:] + suffix, maxLimit, true
		}
		return sql, eff, false
	}

	return trimmed + " LIMIT " + strconv.Itoa(eff+1) + suffix, eff, true
}

// Truncate drops rows beyond eff (the sentinel and any surplus fetched via an
// eff+1 cap) and reports whether any rows were dropped, i.e. more rows matched
// than are being shown. eff <= 0 is a no-op.
func (r *QueryResponse) Truncate(eff int) bool {
	if eff <= 0 || len(r.Rows) <= eff {
		return false
	}
	r.Rows = r.Rows[:eff]
	return true
}

// TruncationHint is the stderr message shown when gcx's row cap dropped rows.
// It is dialect-agnostic (applies to both LIMIT and TOP datasources). Phrased
// as two complete, period-terminated sentences — matching the style of the
// server-side "Results have been limited to N because ..." plugin notices
// this hint is often shown alongside (see SurfaceRowLimits) — rather than one
// long dash-joined clause.
func TruncationHint(shown, maxLimit int) string {
	return fmt.Sprintf("showing the first %d rows; more rows match. Raise --limit (max %d), pass --limit 0 to remove the cap, or add your own row limit to the query.", shown, maxLimit)
}

// LineCommentSyntax describes the lexical rules EndsInLineComment applies.
type LineCommentSyntax struct {
	// Hash treats "#" as a line comment marker in addition to "--".
	Hash bool
	// Quotes lists the quote characters that delimit string literals and
	// quoted identifiers (e.g. "'\"`").
	Quotes string
	// BackslashEscapes lets a backslash escape the next character inside a
	// quoted literal.
	BackslashEscapes bool
	// NewlineOnly ends a line comment only at "\n"; by default a bare "\r"
	// ends it too.
	NewlineOnly bool
}

// EndsInLineComment reports whether the statement ends inside a `--` (or `#`)
// line comment, so that a bare "LIMIT n" suffix would land in the comment and
// be dropped. Comment markers inside quoted literals (WHERE c = '#fff',
// LIKE '%--%') and inside block comments do not count. A line comment ends at
// "\n" or, unless NewlineOnly is set, a bare "\r". Trailing semicolons and
// whitespace are ignored.
func EndsInLineComment(sql string, syn LineCommentSyntax) bool {
	s := strings.TrimRight(sql, "; \t\r\n")
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case strings.IndexByte(syn.Quotes, c) >= 0:
			i++
			for i < len(s) && s[i] != c {
				if syn.BackslashEscapes && s[i] == '\\' {
					i++
				}
				i++
			}
			i++ // closing quote; a doubled quote reopens as an adjacent literal
		case c == '/' && i+1 < len(s) && s[i+1] == '*':
			end := strings.Index(s[i+2:], "*/")
			if end < 0 {
				return false // unterminated block comment: not a line comment
			}
			i += end + 4
		case (c == '-' && i+1 < len(s) && s[i+1] == '-') || (syn.Hash && c == '#'):
			eol := "\r\n"
			if syn.NewlineOnly {
				eol = "\n"
			}
			nl := strings.IndexAny(s[i:], eol)
			if nl < 0 {
				return true
			}
			i += nl + 1
		default:
			i++
		}
	}
	return false
}
