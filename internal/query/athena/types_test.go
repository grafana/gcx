package athena_test

import (
	"testing"

	"github.com/grafana/gcx/internal/query/athena"
	"github.com/stretchr/testify/assert"
)

func TestEnforceLimit(t *testing.T) {
	tests := []struct {
		name     string
		sql      string
		limit    int
		maxLimit int
		want     string
	}{
		{name: "appends default limit", sql: "SELECT * FROM events", limit: 100, maxLimit: 1000, want: "SELECT * FROM events LIMIT 100"},
		{name: "caps existing limit", sql: "SELECT * FROM events LIMIT 5000", limit: 100, maxLimit: 1000, want: "SELECT * FROM events LIMIT 1000"},
		{name: "preserves small limit", sql: "SELECT * FROM events LIMIT 50", limit: 100, maxLimit: 1000, want: "SELECT * FROM events LIMIT 50"},
		{name: "skips SHOW", sql: "SHOW DATABASES", limit: 100, maxLimit: 1000, want: "SHOW DATABASES"},
		{name: "skips DESCRIBE", sql: "DESCRIBE my_table", limit: 100, maxLimit: 1000, want: "DESCRIBE my_table"},
		{name: "skips show lowercase", sql: "show tables", limit: 100, maxLimit: 1000, want: "show tables"},
		{name: "bails on LIMIT OFFSET", sql: "SELECT * FROM events LIMIT 100 OFFSET 10", limit: 100, maxLimit: 1000, want: "SELECT * FROM events LIMIT 100 OFFSET 10"},
		{name: "bails on LIMIT ALL OFFSET", sql: "SELECT * FROM events LIMIT ALL OFFSET 5", limit: 100, maxLimit: 1000, want: "SELECT * FROM events LIMIT ALL OFFSET 5"},
		{name: "case insensitive limit detection", sql: "SELECT * FROM events limit 50", limit: 100, maxLimit: 1000, want: "SELECT * FROM events limit 50"},
		{name: "bails on EXPLAIN", sql: "EXPLAIN SELECT * FROM events", limit: 100, maxLimit: 1000, want: "EXPLAIN SELECT * FROM events"},
		{name: "bails on EXPLAIN ANALYZE", sql: "EXPLAIN ANALYZE SELECT * FROM events", limit: 100, maxLimit: 1000, want: "EXPLAIN ANALYZE SELECT * FROM events"},
		{name: "bails on lowercase explain", sql: "explain select * from events", limit: 100, maxLimit: 1000, want: "explain select * from events"},
		{name: "disabled when zero", sql: "SELECT * FROM events", limit: 0, maxLimit: 1000, want: "SELECT * FROM events"},
		{name: "strips trailing semicolon", sql: "SELECT * FROM events;", limit: 100, maxLimit: 1000, want: "SELECT * FROM events LIMIT 100;"},
		{name: "appends limit before CRLF", sql: "SELECT 1;\r\n", limit: 100, maxLimit: 1000, want: "SELECT 1 LIMIT 100;\r\n"},
		{name: "bails on trailing line comment", sql: "SELECT 1 -- note", limit: 100, maxLimit: 1000, want: "SELECT 1 -- note"},
		{name: "bails on trailing line comment before LF", sql: "SELECT 1 -- note\n", limit: 100, maxLimit: 1000, want: "SELECT 1 -- note\n"},
		{name: "bails on trailing line comment before CRLF", sql: "SELECT 1 -- note\r\n", limit: 100, maxLimit: 1000, want: "SELECT 1 -- note\r\n"},
		{name: "appends limit when dashes are inside a string literal", sql: "SELECT * FROM t WHERE c LIKE '%--%'", limit: 100, maxLimit: 1000, want: "SELECT * FROM t WHERE c LIKE '%--%' LIMIT 100"},
		{name: "appends limit when dashes are inside a quoted identifier", sql: `SELECT "a--b" FROM t`, limit: 100, maxLimit: 1000, want: `SELECT "a--b" FROM t LIMIT 100`},
		{name: "appends limit when hash is inside a string literal", sql: "SELECT * FROM t WHERE c = '#fff'", limit: 100, maxLimit: 1000, want: "SELECT * FROM t WHERE c = '#fff' LIMIT 100"},
		{name: "bails on comment after string literal", sql: "SELECT '--' -- note", limit: 100, maxLimit: 1000, want: "SELECT '--' -- note"},
		{name: "bails on comment containing a quote", sql: "SELECT 1 -- don't", limit: 100, maxLimit: 1000, want: "SELECT 1 -- don't"},
		{name: "keeps limit when comment is on an earlier line", sql: "-- note\r\nSELECT 1\r\n", limit: 100, maxLimit: 1000, want: "-- note\r\nSELECT 1 LIMIT 100\r\n"},
		{name: "bails on LIMIT OFFSET before CRLF", sql: "SELECT 1 LIMIT 10 OFFSET 5;\r\n", limit: 100, maxLimit: 1000, want: "SELECT 1 LIMIT 10 OFFSET 5;\r\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := athena.EnforceLimit(tt.sql, tt.limit, tt.maxLimit)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestFilterNames(t *testing.T) {
	names := []string{"Events", "user_events", "users", "100%_done", "a_b", "axb", `back\slash`, "it's", "ITS"}

	tests := []struct {
		name   string
		filter string
		want   []string
	}{
		{"empty filter keeps everything", "", names},
		{"case-insensitive on both sides", "EVENTS", []string{"Events", "user_events"}},
		{"percent is literal", "%", []string{"100%_done"}},
		{"underscore is literal, not single-char wildcard", "a_b", []string{"a_b"}},
		{"backslash is literal", `\`, []string{`back\slash`}},
		{"single quote is literal", "'", []string{"it's"}},
		{"no match returns empty", "zzz", []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, athena.FilterNames(names, tt.filter))
		})
	}
}
