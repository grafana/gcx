package athena

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/agent"
	dsquery "github.com/grafana/gcx/internal/datasources/query"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFilterAndLimit(t *testing.T) {
	items := []string{"a1", "a2", "a3", "b1"}

	t.Run("limit 0 is unbounded and complete", func(t *testing.T) {
		got, r := filterAndLimit(items, "", 0)
		assert.Equal(t, items, got)
		assert.False(t, r.Truncated())
	})

	t.Run("under the limit is complete", func(t *testing.T) {
		got, r := filterAndLimit(items, "", 4)
		assert.Equal(t, items, got)
		assert.False(t, r.Truncated())
	})

	t.Run("filter applies before the limit", func(t *testing.T) {
		got, r := filterAndLimit(items, "A", 3)
		assert.Equal(t, []string{"a1", "a2", "a3"}, got)
		assert.False(t, r.Truncated(), "exactly limit matches is not truncation")
	})

	t.Run("truncation records the post-filter total", func(t *testing.T) {
		got, r := filterAndLimit(items, "a", 2)
		assert.Equal(t, []string{"a1", "a2"}, got)
		assert.True(t, r.Truncated())
		assert.Equal(t, 2, r.Returned())
		require.NotNil(t, r.Total())
		assert.Equal(t, 3, *r.Total(), "total counts filtered matches, not the raw listing")
	})
}

func newTestIO(t *testing.T, outputFormat string) (*cmdio.Options, *pflag.FlagSet) {
	t.Helper()
	flags := pflag.NewFlagSet("t", pflag.ContinueOnError)
	opts := &cmdio.Options{}
	cmdio.RegisterCSV(opts)
	dsquery.RegisterCodecs(opts, false)
	opts.BindFlags(flags)
	flags.String("filter", "", "")
	flags.String("region", "", "")
	require.NoError(t, flags.Parse([]string{"--filter", "a", "--region", "us-east-1"}))
	opts.OutputFormat = outputFormat
	require.NoError(t, opts.Validate())
	return opts, flags
}

func TestEncodeStringList(t *testing.T) {
	argv := []string{"gcx", "datasources", "athena", "list-tables", "--filter", "a", "--limit", "1"}
	items, r := filterAndLimit([]string{"a", "ab", "ac", "b"}, "a", 1)
	require.True(t, r.Truncated())

	t.Run("truncated json envelope and hint", func(t *testing.T) {
		opts, flags := newTestIO(t, "json")
		var out, errw bytes.Buffer
		require.NoError(t, encodeStringList(&out, &errw, opts, flags, argv, items, "TABLE", r))

		var got struct {
			Type          string `json:"type"`
			SchemaVersion string `json:"schema_version"`
			Metadata      struct {
				Truncated bool `json:"truncated"`
				Counts    struct {
					Returned int `json:"returned"`
					Total    int `json:"total"`
				} `json:"counts"`
				Filters struct {
					Applied   map[string]any `json:"applied"`
					Available []string       `json:"available"`
				} `json:"filters"`
				Next     string   `json:"next"`
				Warnings []string `json:"warnings"`
			} `json:"metadata"`
			Items []struct {
				Name string `json:"name"`
			} `json:"items"`
		}
		require.NoError(t, json.Unmarshal(out.Bytes(), &got))
		assert.Equal(t, "gcx.list", got.Type)
		assert.Equal(t, "1", got.SchemaVersion)
		require.Len(t, got.Items, 1)
		assert.Equal(t, "a", got.Items[0].Name)
		assert.True(t, got.Metadata.Truncated)
		assert.Equal(t, 1, got.Metadata.Counts.Returned)
		assert.Equal(t, 3, got.Metadata.Counts.Total)
		assert.Equal(t, map[string]any{"--filter": "a"}, got.Metadata.Filters.Applied, "scope flags are not filters")
		assert.Equal(t, []string{"--filter"}, got.Metadata.Filters.Available)
		assert.Equal(t, "gcx datasources athena list-tables --filter a --limit 0", got.Metadata.Next)
		assert.Contains(t, errw.String(), "gcx datasources athena list-tables --filter a --limit 0")
		assert.NotContains(t, errw.String(), "SUBSTRING")
	})

	t.Run("yaml keeps the envelope key order", func(t *testing.T) {
		opts, flags := newTestIO(t, "yaml")
		var out, errw bytes.Buffer
		require.NoError(t, encodeStringList(&out, &errw, opts, flags, argv, items, "TABLE", r))
		s := out.String()
		assert.True(t, strings.HasPrefix(s, "type: gcx.list\nschema_version: \"1\"\nmetadata:\n"), s)
		assert.Less(t, strings.Index(s, "\nmetadata:"), strings.Index(s, "\nitems:"))
		assert.Contains(t, s, "- name: a")
	})

	t.Run("table and csv stay the plain list", func(t *testing.T) {
		opts, flags := newTestIO(t, "table")
		var out, errw bytes.Buffer
		require.NoError(t, encodeStringList(&out, &errw, opts, flags, argv, items, "TABLE", r))
		assert.Contains(t, out.String(), "TABLE")
		assert.NotContains(t, out.String(), "gcx.list")

		opts, flags = newTestIO(t, "csv")
		out.Reset()
		require.NoError(t, encodeStringList(&out, &errw, opts, flags, argv, items, "TABLE", r))
		assert.Equal(t, "table\na\n", out.String())
	})

	t.Run("complete listing is untruncated and has no hint", func(t *testing.T) {
		opts, flags := newTestIO(t, "json")
		_, complete := filterAndLimit([]string{"a"}, "", 0)
		var out, errw bytes.Buffer
		require.NoError(t, encodeStringList(&out, &errw, opts, flags, argv, []string{"a"}, "TABLE", complete))
		assert.NotContains(t, out.String(), "list_meta")
		assert.Contains(t, out.String(), `"truncated": false`)
		assert.Empty(t, errw.String())
	})

	t.Run("agent mode hint command is runnable", func(t *testing.T) {
		prev := agent.IsAgentMode()
		agent.SetFlag(true)
		t.Cleanup(func() { agent.SetFlag(prev) })
		opts, flags := newTestIO(t, "json")
		var out, errw bytes.Buffer
		require.NoError(t, encodeStringList(&out, &errw, opts, flags, argv, items, "TABLE", r))
		assert.Contains(t, errw.String(), `"class":"hint"`)
		assert.Contains(t, errw.String(), `"command":"gcx datasources athena list-tables --filter a --limit 0"`)
	})
}
