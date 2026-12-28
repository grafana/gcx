package output_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/agent"
	"github.com/grafana/gcx/internal/format"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/yaml"
)

type pageRow struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
}

func testArgv() []string {
	return []string{"gcx", "things", "list", "--filter", "x", "--limit", "2", "-o", "json"}
}

func newPageFlags() *pflag.FlagSet {
	f := pflag.NewFlagSet("t", pflag.ContinueOnError)
	f.String("filter", "", "")
	f.String("schema", "", "")
	f.Int("limit", 50, "")
	return f
}

func newListIO(t *testing.T, args ...string) *cmdio.Options {
	t.Helper()
	agent.SetFlag(false)
	t.Cleanup(func() { agent.SetFlag(false) })
	opts := &cmdio.Options{}
	flags := newPageFlags()
	opts.BindFlags(flags)
	require.NoError(t, flags.Parse(args))
	require.NoError(t, opts.Validate())
	return opts
}

func TestListResultPopulationRules(t *testing.T) {
	five := []string{"a", "b", "c", "d", "e"}
	tests := []struct {
		name          string
		result        func() cmdio.ListResult
		opt           cmdio.ListOptions
		truncated     bool
		returned      int
		total         *int
		requested     *int
		hardcap       *int
		next          *string
		nextIsGeneric bool
	}{
		{
			name:     "complete, bounded",
			result:   func() cmdio.ListResult { _, r := cmdio.CompleteList(five, 10); return r },
			returned: 5, total: new(5), requested: new(10),
		},
		{
			name:     "complete, unbounded",
			result:   func() cmdio.ListResult { _, r := cmdio.CompleteList(five, 0); return r },
			returned: 5, total: new(5),
		},
		{
			name:      "truncated, total observed",
			result:    func() cmdio.ListResult { _, r := cmdio.CompleteList(five, 2); return r },
			truncated: true, returned: 2, total: new(5), requested: new(2),
			next: new("gcx things list --filter x -o json --limit 0"),
		},
		{
			name:      "truncated, total unknown",
			result:    func() cmdio.ListResult { _, r := cmdio.OverFetchedList(five, 2); return r },
			truncated: true, returned: 2, requested: new(2),
			next: new("gcx things list --filter x -o json --limit 4"),
		},
		{
			name:     "over-fetched complete",
			result:   func() cmdio.ListResult { _, r := cmdio.OverFetchedList(five, 5); return r },
			returned: 5, total: new(5), requested: new(5),
		},
		{
			name:      "truncated, returned zero",
			result:    func() cmdio.ListResult { return cmdio.PagedList(0, 10, true, 0) },
			truncated: true, returned: 0, requested: new(10),
		},
		{
			name:      "cap was the bound (limit zero)",
			result:    func() cmdio.ListResult { return cmdio.PagedList(1000, 0, true, 1000) },
			truncated: true, returned: 1000, hardcap: new(1000),
		},
		{
			name:      "cap was the bound (limit above cap)",
			result:    func() cmdio.ListResult { return cmdio.PagedList(1000, 5000, true, 1000) },
			truncated: true, returned: 1000, requested: new(5000), hardcap: new(1000),
		},
		{
			name:      "limit below cap is the bound",
			result:    func() cmdio.ListResult { return cmdio.PagedList(10, 10, true, 1000) },
			truncated: true, returned: 10, requested: new(10),
			next: new("gcx things list --filter x -o json --limit 20"),
		},
		{
			name:     "paged complete",
			result:   func() cmdio.ListResult { return cmdio.PagedList(3, 10, false, 1000) },
			returned: 3, total: new(3), requested: new(10),
		},
		{
			name:      "truncated list with no limit and no next",
			result:    func() cmdio.ListResult { return cmdio.TruncatedList(7, nil) },
			truncated: true, returned: 7,
		},
		{
			name:      "truncated list with cap",
			result:    func() cmdio.ListResult { return cmdio.TruncatedList(100, new(100)) },
			truncated: true, returned: 100, hardcap: new(100),
		},
		{
			name:      "WithTotal on a truncated page",
			result:    func() cmdio.ListResult { return cmdio.PagedList(2, 2, true, 0).WithTotal(9) },
			truncated: true, returned: 2, total: new(9), requested: new(2),
			next: new("gcx things list --filter x -o json --limit 0"),
		},
		{
			name:      "WithTotal keeps the cap",
			result:    func() cmdio.ListResult { return cmdio.PagedList(5, 0, true, 5).WithTotal(9) },
			truncated: true, returned: 5, total: new(9), hardcap: new(5),
		},
		{
			name:      "WithTotal below returned is dropped",
			result:    func() cmdio.ListResult { return cmdio.PagedList(5, 5, true, 0).WithTotal(3) },
			truncated: true, returned: 5, requested: new(5),
			next: new("gcx things list --filter x -o json --limit 10"),
		},
		{
			name:      "WithTotal equal to returned is dropped",
			result:    func() cmdio.ListResult { return cmdio.PagedList(5, 5, true, 0).WithTotal(5) },
			truncated: true, returned: 5, requested: new(5),
			next: new("gcx things list --filter x -o json --limit 10"),
		},
		{
			name:      "Next override on a hardcap page is kept",
			result:    func() cmdio.ListResult { return cmdio.PagedList(5, 0, true, 5) },
			opt:       cmdio.ListOptions{Next: func(cmdio.ListResult) *string { return new("gcx x --limit 5 --offset 5") }},
			truncated: true, returned: 5, hardcap: new(5),
			next: new("gcx x --limit 5 --offset 5"),
		},
		{
			name:      "Next override on a TruncatedList page is kept",
			result:    func() cmdio.ListResult { return cmdio.TruncatedList(7, nil) },
			opt:       cmdio.ListOptions{Next: func(cmdio.ListResult) *string { return new("custom") }},
			truncated: true, returned: 7,
			next: new("custom"),
		},
		{
			name:     "WithTotal on a complete page is a no-op",
			result:   func() cmdio.ListResult { return cmdio.PagedList(5, 10, false, 0).WithTotal(99) },
			returned: 5, total: new(5), requested: new(10),
		},
		{
			name:      "empty argv gives no next",
			result:    func() cmdio.ListResult { _, r := cmdio.CompleteList(five, 2); return r },
			opt:       cmdio.ListOptions{Argv: []string{}},
			truncated: true, returned: 2, total: new(5), requested: new(2),
		},
		{
			name:      "Next override",
			result:    func() cmdio.ListResult { _, r := cmdio.CompleteList(five, 2); return r },
			opt:       cmdio.ListOptions{Next: func(r cmdio.ListResult) *string { return new("custom") }},
			truncated: true, returned: 2, total: new(5), requested: new(2),
			next: new("custom"),
		},
		{
			name:      "Next override may return nil",
			result:    func() cmdio.ListResult { _, r := cmdio.CompleteList(five, 2); return r },
			opt:       cmdio.ListOptions{Next: func(cmdio.ListResult) *string { return nil }},
			truncated: true, returned: 2, total: new(5), requested: new(2),
		},
		{
			name:      "limit= form is stripped",
			result:    func() cmdio.ListResult { _, r := cmdio.CompleteList(five, 2); return r },
			opt:       cmdio.ListOptions{Argv: []string{"gcx", "x", "--limit=2"}},
			truncated: true, returned: 2, total: new(5), requested: new(2),
			next: new("gcx x --limit 0"),
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			opt := tc.opt
			if opt.Argv == nil {
				opt.Argv = testArgv()
			}
			p := cmdio.NewListPage([]string{"x"}, tc.result(), newPageFlags(), opt)
			m := p.Metadata
			assert.Equal(t, tc.truncated, m.Truncated)
			assert.Equal(t, tc.returned, m.Counts.Returned)
			assert.Equal(t, tc.total, m.Counts.Total)
			assert.Equal(t, tc.requested, m.Limits.Requested)
			assert.Equal(t, tc.hardcap, m.Limits.HardCap)
			assert.Equal(t, tc.next, m.Next)
			assert.NotNil(t, m.Warnings)
			assert.Equal(t, "gcx.list", p.Type)
			assert.Equal(t, "1", p.SchemaVersion)
		})
	}
}

func TestListResultAccessors(t *testing.T) {
	r := cmdio.PagedList(5, 0, true, 5).WithTotal(9)
	assert.True(t, r.Truncated())
	assert.Equal(t, 5, r.Returned())
	assert.Equal(t, new(9), r.Total())
	assert.Equal(t, new(5), r.Cap())
	assert.Nil(t, r.Requested())
}

func TestListResultWithRequested(t *testing.T) {
	// A server cut the page short while the user asked for --limit 5.
	r := cmdio.TruncatedList(3, nil).WithRequested(5)
	assert.True(t, r.Truncated())
	assert.Equal(t, new(5), r.Requested())
	m := cmdio.NewListMetadata(r, newPageFlags(), cmdio.ListOptions{Argv: testArgv()})
	assert.Equal(t, new(5), m.Limits.Requested)
	assert.Nil(t, m.Next, "a server-cut page still has no generic next")

	assert.Nil(t, cmdio.TruncatedList(3, nil).WithRequested(0).Requested(), "unbounded stays null")

	_, complete := cmdio.CompleteList([]string{"a"}, 5)
	assert.Equal(t, complete.Requested(), complete.WithRequested(9).Requested(), "no-op outside TruncatedList")
}

func TestNewListPageCountsComeFromResult(t *testing.T) {
	p := cmdio.NewListPage([]string{"a"}, cmdio.TruncatedList(40, nil), newPageFlags(), cmdio.ListOptions{Argv: testArgv()})
	assert.Equal(t, 40, p.Metadata.Counts.Returned)
	assert.Len(t, p.Items, 1)
}

func TestNewListPageNilItemsRenderAsEmptyArray(t *testing.T) {
	var items []pageRow
	_, r := cmdio.CompleteList(items, 5)
	p := cmdio.NewListPage(items, r, newPageFlags(), cmdio.ListOptions{})
	require.NotNil(t, p.Items)
	b, err := json.Marshal(p)
	require.NoError(t, err)
	assert.Contains(t, string(b), `"items":[]`)
	assert.Contains(t, string(b), `"warnings":[]`)
	assert.Contains(t, string(b), `"applied":{}`)
	assert.Contains(t, string(b), `"available":[]`)
}

func TestListFilterFlagTypo(t *testing.T) {
	assert.PanicsWithValue(t,
		"output: ListOptions.FilterFlags names --fliter, which is not a flag of this command",
		func() {
			cmdio.NewListPage([]string{}, cmdio.TruncatedList(0, nil), newPageFlags(), cmdio.ListOptions{FilterFlags: []string{"fliter"}})
		})
	assert.Panics(t, func() {
		cmdio.NewListMetadata(cmdio.TruncatedList(0, nil), nil, cmdio.ListOptions{FilterFlags: []string{"filter"}})
	})
}

func TestListFiltersApplied(t *testing.T) {
	f := pflag.NewFlagSet("t", pflag.ContinueOnError)
	f.String("s", "", "")
	f.Int("i", 0, "")
	f.Int64("i64", 0, "")
	f.Uint("u", 0, "")
	f.Float64("f", 0, "")
	f.Bool("b", false, "")
	f.CountP("c", "c", "")
	f.Duration("d", 0, "")
	f.StringSlice("ss", nil, "")
	f.StringArray("sa", nil, "")
	f.IntSlice("is", nil, "")
	f.StringToString("sts", nil, "")
	f.IP("ip", nil, "")
	f.String("unset", "", "")
	f.String("default", "", "")
	require.NoError(t, f.Parse([]string{
		"--s=v", "--i=3", "--i64=4", "--u=5", "--f=1.5", "--b", "-c", "-c", "--d=90s",
		"--ss=a,b", "--sa=x", "--sa=y", "--is=1,2", "--sts=k=v,a=b", "--ip=10.0.0.1",
	}))
	names := []string{"s", "i", "i64", "u", "f", "b", "c", "d", "ss", "sa", "is", "sts", "ip", "unset"}
	m := cmdio.NewListMetadata(cmdio.TruncatedList(0, nil), f, cmdio.ListOptions{
		FilterFlags: names,
		Applied:     map[string]any{"--default": "all", "--s": "override"},
	})
	assert.Equal(t, map[string]any{
		"--s":       "override",
		"--i":       int64(3),
		"--i64":     int64(4),
		"--u":       uint64(5),
		"--f":       1.5,
		"--b":       true,
		"--c":       int64(2),
		"--d":       "1m30s",
		"--ss":      []string{"a", "b"},
		"--sa":      []string{"x", "y"},
		"--is":      []int{1, 2},
		"--sts":     map[string]string{"k": "v", "a": "b"},
		"--ip":      "10.0.0.1",
		"--default": "all",
	}, m.Filters.Applied)
	assert.Equal(t, []string{"--b", "--c", "--d", "--f", "--i", "--i64", "--ip", "--is", "--s", "--sa", "--ss", "--sts", "--u", "--unset"}, m.Filters.Available)
}

func TestListMetadataWarningsAndContext(t *testing.T) {
	m := cmdio.NewListMetadata(cmdio.TruncatedList(1, nil), newPageFlags(), cmdio.ListOptions{
		Warnings: []string{"partial"}, Context: map[string]any{"pageId": "p1"},
	})
	assert.Equal(t, []string{"partial"}, m.Warnings)
	assert.Equal(t, map[string]any{"pageId": "p1"}, m.Context)

	empty := cmdio.NewListMetadata(cmdio.TruncatedList(1, nil), newPageFlags(), cmdio.ListOptions{})
	assert.NotNil(t, empty.Context)
	b, err := json.Marshal(empty)
	require.NoError(t, err)
	assert.Contains(t, string(b), `"context":{}`)

	var buf bytes.Buffer
	opts := newListIO(t, "-o", "yaml")
	require.NoError(t, cmdio.EncodeList(opts, &buf, cmdio.ListPage[pageRow]{}, nil))
	assert.Contains(t, buf.String(), "context: {}")
}

func newTruncatedPage(t *testing.T) cmdio.ListPage[pageRow] {
	t.Helper()
	items, r := cmdio.CompleteList([]pageRow{{"a", "k1"}, {"b", "k2"}, {"c", "k3"}}, 2)
	f := newPageFlags()
	require.NoError(t, f.Parse([]string{"--filter", "x"}))
	return cmdio.NewListPage(items, r, f, cmdio.ListOptions{FilterFlags: []string{"filter", "schema"}, Argv: []string{"gcx", "things", "list", "--filter", "x", "--limit", "2"}})
}

func TestEncodeListJSONWireShape(t *testing.T) {
	opts := newListIO(t, "-o", "json")
	var buf bytes.Buffer
	require.NoError(t, cmdio.EncodeList(opts, &buf, newTruncatedPage(t), nil))

	var raw map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(buf.Bytes(), &raw))
	assert.Len(t, raw, 4)
	// Key order.
	s := buf.String()
	assert.Less(t, strings.Index(s, `"type"`), strings.Index(s, `"schema_version"`))
	assert.Less(t, strings.Index(s, `"schema_version"`), strings.Index(s, `"metadata"`))
	assert.Less(t, strings.Index(s, `"metadata"`), strings.Index(s, `"items"`))

	var got struct {
		Type     string `json:"type"`
		Metadata struct {
			Truncated bool `json:"truncated"`
			Limits    struct {
				Requested *int `json:"requested"`
				Hardcap   *int `json:"hardcap"`
			} `json:"limits"`
			Counts struct {
				Returned int  `json:"returned"`
				Total    *int `json:"total"`
			} `json:"counts"`
			Filters struct {
				Applied   map[string]any `json:"applied"`
				Available []string       `json:"available"`
			} `json:"filters"`
			Next     *string  `json:"next"`
			Warnings []string `json:"warnings"`
		} `json:"metadata"`
		Items []pageRow `json:"items"`
	}
	require.NoError(t, json.Unmarshal(buf.Bytes(), &got))
	assert.Equal(t, "gcx.list", got.Type)
	assert.True(t, got.Metadata.Truncated)
	assert.Equal(t, 2, *got.Metadata.Limits.Requested)
	assert.Nil(t, got.Metadata.Limits.Hardcap)
	assert.Equal(t, 3, *got.Metadata.Counts.Total)
	assert.Equal(t, map[string]any{"--filter": "x"}, got.Metadata.Filters.Applied)
	assert.Equal(t, []string{"--filter", "--schema"}, got.Metadata.Filters.Available)
	assert.Equal(t, "gcx things list --filter x --limit 0", *got.Metadata.Next)
	assert.Empty(t, got.Metadata.Warnings)
	assert.Len(t, got.Items, 2)
	assert.Contains(t, s, `"hardcap": null`)
}

func TestEncodeListEmptyPageJSON(t *testing.T) {
	opts := newListIO(t, "-o", "json")
	items, r := cmdio.CompleteList([]pageRow{}, 5)
	var buf bytes.Buffer
	require.NoError(t, cmdio.EncodeList(opts, &buf, cmdio.NewListPage(items, r, newPageFlags(), cmdio.ListOptions{}), nil))
	s := buf.String()
	assert.Contains(t, s, `"items": []`)
	assert.Contains(t, s, `"next": null`)
	assert.Contains(t, s, `"total": 0`)
}

func TestEncodeListYAMLKeyOrder(t *testing.T) {
	opts := newListIO(t, "-o", "yaml")
	var buf bytes.Buffer
	require.NoError(t, cmdio.EncodeList(opts, &buf, newTruncatedPage(t), nil))
	out := buf.String()
	assertYAMLTopLevelOrder(t, out)
	assert.Contains(t, out, "schema_version: \"1\"")
	assert.Contains(t, out, "hardcap: null")
	assert.Contains(t, out, "next: gcx things list --filter x --limit 0")
	assert.Contains(t, out, "warnings: []")
	assert.Contains(t, out, "applied:\n      --filter: x")
}

// assertYAMLTopLevelOrder checks the top-level keys appear as type,
// schema_version, metadata, items.
func assertYAMLTopLevelOrder(t *testing.T, out string) {
	t.Helper()
	var keys []string
	for line := range strings.SplitSeq(out, "\n") {
		if line != "" && line[0] != ' ' && line[0] != '-' {
			keys = append(keys, strings.SplitN(line, ":", 2)[0])
		}
	}
	assert.Equal(t, []string{"type", "schema_version", "metadata", "items"}, keys, out)
}

func TestEncodeListYAMLNilItemsAreEmptyArray(t *testing.T) {
	opts := newListIO(t, "-o", "yaml")
	var buf bytes.Buffer
	require.NoError(t, cmdio.EncodeList(opts, &buf, cmdio.ListPage[pageRow]{}, nil))
	assert.Contains(t, buf.String(), "items: []")
	assert.Contains(t, buf.String(), "type: gcx.list")
}

func TestEncodeListSendsDisplayToHumanFormats(t *testing.T) {
	type wrapper struct{ Rows []pageRow }
	adapter := cmdio.TableAdapter[wrapper, pageRow]{
		Table: cmdio.Table[pageRow]{Columns: []cmdio.Column[pageRow]{{Header: "NAME", Content: func(r pageRow) string { return r.Name }}}},
		Rows:  func(w wrapper) ([]pageRow, error) { return w.Rows, nil },
	}
	page := newTruncatedPage(t)
	for _, name := range []string{"table", "wide", "text"} {
		t.Run(name, func(t *testing.T) {
			opts := newListIO(t)
			opts.RegisterCustomCodec(name, adapter.Codec(name))
			opts.OutputFormat = name
			var buf bytes.Buffer
			require.NoError(t, cmdio.EncodeList(opts, &buf, page, wrapper{Rows: page.Items}))
			assert.Contains(t, buf.String(), "NAME")
			assert.Contains(t, buf.String(), "a")
			assert.NotContains(t, buf.String(), "gcx.list")
		})
	}
}

func TestEncodeListNilDisplayUsesItems(t *testing.T) {
	tbl := cmdio.Table[pageRow]{Columns: []cmdio.Column[pageRow]{{Header: "NAME", Content: func(r pageRow) string { return r.Name }}}}
	opts := newListIO(t)
	opts.RegisterCustomCodec("table", tbl.Codec("table"))
	opts.OutputFormat = "table"
	var buf bytes.Buffer
	require.NoError(t, cmdio.EncodeList(opts, &buf, newTruncatedPage(t), nil))
	assert.Contains(t, buf.String(), "NAME")
}

func TestEncodeListJSONFieldSelectionKeepsEnvelope(t *testing.T) {
	opts := newListIO(t, "--json", "name")
	var buf bytes.Buffer
	require.NoError(t, cmdio.EncodeList(opts, &buf, newTruncatedPage(t), nil))
	var got map[string]any
	require.NoError(t, json.Unmarshal(buf.Bytes(), &got))
	assert.Equal(t, "gcx.list", got["type"])
	assert.Equal(t, "1", got["schema_version"])
	assert.Contains(t, got, "metadata")
	assert.Equal(t, []any{map[string]any{"name": "a"}, map[string]any{"name": "b"}}, got["items"])

	opts = newListIO(t, "--json", "name,kind")
	buf.Reset()
	require.NoError(t, cmdio.EncodeList(opts, &buf, newTruncatedPage(t), nil))
	require.NoError(t, json.Unmarshal(buf.Bytes(), &got))
	assert.Equal(t, "gcx.list", got["type"])
	assert.Contains(t, got, "metadata")
	assert.Contains(t, got, "schema_version")
}

func TestEncodeListJQSeesWholeEnvelope(t *testing.T) {
	opts := newListIO(t, "--jq", ".metadata.counts.returned")
	var buf bytes.Buffer
	require.NoError(t, cmdio.EncodeList(opts, &buf, newTruncatedPage(t), nil))
	assert.Equal(t, "2", strings.TrimSpace(buf.String()))
}

func TestEncodeListDiscovery(t *testing.T) {
	discover := func(t *testing.T, encode func(*cmdio.Options, *bytes.Buffer) error) []string {
		t.Helper()
		opts := newListIO(t, "--json", "list")
		var buf bytes.Buffer
		require.NoError(t, encode(opts, &buf))
		return strings.Fields(buf.String())
	}
	t.Run("non-empty", func(t *testing.T) {
		page := newTruncatedPage(t)
		got := discover(t, func(o *cmdio.Options, b *bytes.Buffer) error { return cmdio.EncodeList(o, b, page, nil) })
		assert.Equal(t, []string{"kind", "name"}, got)
	})
	t.Run("empty reflectable", func(t *testing.T) {
		page := cmdio.NewListPage([]pageRow{}, cmdio.TruncatedList(0, nil), newPageFlags(), cmdio.ListOptions{})
		got := discover(t, func(o *cmdio.Options, b *bytes.Buffer) error { return cmdio.EncodeList(o, b, page, nil) })
		assert.ElementsMatch(t, []string{"kind", "name"}, got)
	})
	t.Run("empty unreflectable", func(t *testing.T) {
		page := cmdio.NewListPage([]map[string]any{}, cmdio.TruncatedList(0, nil), newPageFlags(), cmdio.ListOptions{})
		got := discover(t, func(o *cmdio.Options, b *bytes.Buffer) error { return cmdio.EncodeList(o, b, page, nil) })
		assert.Empty(t, got, "must not list type, schema_version or metadata.*")
	})
	t.Run("non-empty maps", func(t *testing.T) {
		page := cmdio.NewListPage([]map[string]any{{"a": 1}}, cmdio.TruncatedList(1, nil), newPageFlags(), cmdio.ListOptions{})
		got := discover(t, func(o *cmdio.Options, b *bytes.Buffer) error { return cmdio.EncodeList(o, b, page, nil) })
		assert.Equal(t, []string{"a"}, got)
	})
}

func TestEncodeListAgentSpillCountsReturned(t *testing.T) {
	t.Setenv("GCX_AGENT_SPILL_BYTES", "50")
	setSpillTempDir(t, t.TempDir())
	opts := newListIO(t, "-o", "agents")
	var buf bytes.Buffer
	items := []pageRow{{"a", "k1"}, {"b", "k2"}}
	page := cmdio.NewListPage(items, cmdio.TruncatedList(40, nil), newPageFlags(), cmdio.ListOptions{})
	require.NoError(t, cmdio.EncodeList(opts, &buf, page, nil))

	var summary map[string]any
	require.NoError(t, json.Unmarshal(buf.Bytes(), &summary))
	require.Contains(t, summary, "spilled_to")
	// A spill counts the items it wrote, whatever unit counts.returned uses.
	assert.EqualValues(t, len(page.Items), summary["total_items"])
	assert.NotEqual(t, page.Metadata.Counts.Returned, len(page.Items))
	preview, ok := summary["preview_sample"].([]any)
	require.True(t, ok)
	assert.Len(t, preview, 2)
}

func TestEncodeListAgentsInline(t *testing.T) {
	opts := newListIO(t, "-o", "agents")
	var buf bytes.Buffer
	require.NoError(t, cmdio.EncodeList(opts, &buf, newTruncatedPage(t), nil))
	var got map[string]any
	require.NoError(t, json.Unmarshal(buf.Bytes(), &got))
	assert.Equal(t, "gcx.list", got["type"])
}

func TestListPageImplementsListEnvelope(t *testing.T) {
	var _ cmdio.ListEnvelope = cmdio.ListPage[pageRow]{}
	assert.Equal(t, "items", cmdio.ListPage[pageRow]{}.ListItemsKey())
	assert.True(t, cmdio.IsListPage(cmdio.ListPage[pageRow]{}))
	assert.True(t, cmdio.IsListPage(&cmdio.ListPage[pageRow]{}))
	assert.False(t, cmdio.IsListPage(map[string]any{}))
}

func TestEmitListPageHint(t *testing.T) {
	filters := []string{"--a", "--b"}
	mk := func(truncated bool, returned int, total *int, hardcap *int, next *string, avail []string) cmdio.ListMetadata {
		return cmdio.ListMetadata{
			Truncated: truncated,
			Limits:    cmdio.ListLimits{HardCap: hardcap},
			Counts:    cmdio.ListCounts{Returned: returned, Total: total},
			Filters:   cmdio.ListFilters{Available: avail},
			Next:      next,
		}
	}
	next := new("gcx x list --limit 0")
	tests := []struct {
		name    string
		m       cmdio.ListMetadata
		tty     string
		summary string // agent summary
		command string
	}{
		{"complete", mk(false, 5, new(5), nil, nil, filters), "", "", ""},
		{
			"total known, filters", mk(true, 5, new(9), nil, next, filters),
			"hint: showing first 5 of 9. Narrow with --a or --b, or see all with: gcx x list --limit 0\n",
			"showing first 5 of 9. Narrow with --a or --b", *next,
		},
		{
			"total known, no filters", mk(true, 5, new(9), nil, next, nil),
			"hint: showing first 5 of 9. See all with: gcx x list --limit 0\n",
			"showing first 5 of 9", *next,
		},
		{
			"total unknown, filters", mk(true, 5, nil, nil, next, filters),
			"hint: showing first 5; more results are available. Narrow with --a or --b, or see more with: gcx x list --limit 0\n",
			"showing first 5; more results are available. Narrow with --a or --b", *next,
		},
		{
			"total unknown, no filters", mk(true, 5, nil, nil, next, nil),
			"hint: showing first 5; more results are available. See more with: gcx x list --limit 0\n",
			"showing first 5; more results are available", *next,
		},
		{
			"cap, filters", mk(true, 1000, nil, new(1000), nil, filters),
			"hint: showing 1000, the most gcx fetches here. Narrow with --a or --b.\n",
			"showing 1000, the most gcx fetches here. Narrow with --a or --b.", "",
		},
		{
			"cap, no filters", mk(true, 1000, nil, new(1000), nil, nil),
			"hint: showing 1000, the most gcx fetches here; results were cut.\n",
			"showing 1000, the most gcx fetches here; results were cut.", "",
		},
		{
			"cap, filters, next override", mk(true, 1000, nil, new(1000), next, filters),
			"hint: showing 1000, the most gcx fetches here. Narrow with --a or --b, or see more with: gcx x list --limit 0\n",
			"showing 1000, the most gcx fetches here. Narrow with --a or --b.", *next,
		},
		{
			"cap, no filters, next override", mk(true, 1000, nil, new(1000), next, nil),
			"hint: showing 1000, the most gcx fetches here; results were cut. See more with: gcx x list --limit 0\n",
			"showing 1000, the most gcx fetches here; results were cut.", *next,
		},
		{
			"cap with observed total", mk(true, 1000, new(4000), new(1000), nil, nil),
			"hint: showing 1000, the most gcx fetches here; results were cut.\n",
			"showing 1000, the most gcx fetches here; results were cut.", "",
		},
		{
			"total known, no next", mk(true, 5, new(9), nil, nil, nil),
			"hint: showing first 5 of 9.\n", "showing first 5 of 9.", "",
		},
		{
			"total known, no next, filters", mk(true, 5, new(9), nil, nil, filters),
			"hint: showing first 5 of 9. Narrow with --a or --b.\n", "showing first 5 of 9. Narrow with --a or --b.", "",
		},
		{
			"no cap, no next", mk(true, 5, nil, nil, nil, nil),
			"hint: showing first 5; more results are available.\n", "showing first 5; more results are available.", "",
		},
		{
			"no cap, no next, filters", mk(true, 5, nil, nil, nil, []string{"--a", "--b", "--c"}),
			"hint: showing first 5; more results are available. Narrow with --a, --b or --c.\n",
			"showing first 5; more results are available. Narrow with --a, --b or --c.", "",
		},
		{
			"zero returned", mk(true, 0, nil, nil, nil, nil),
			"hint: no results returned; more results are available.\n", "no results returned; more results are available.", "",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			agent.SetFlag(false)
			t.Cleanup(func() { agent.SetFlag(false) })
			var buf bytes.Buffer
			cmdio.EmitListPageHint(&buf, tc.m, cmdio.ListOptions{})
			assert.Equal(t, tc.tty, buf.String())

			agent.SetFlag(true)
			buf.Reset()
			cmdio.EmitListPageHint(&buf, tc.m, cmdio.ListOptions{})
			if tc.tty == "" {
				assert.Empty(t, buf.String())
				return
			}
			var ev map[string]any
			require.NoError(t, json.Unmarshal(buf.Bytes(), &ev))
			assert.Equal(t, "hint", ev["class"])
			assert.Equal(t, tc.summary, ev["summary"])
			if tc.command == "" {
				assert.NotContains(t, ev, "command")
			} else {
				assert.Equal(t, tc.command, ev["command"])
			}
		})
	}
}

func TestEmitListPageHintOverrideAndDiscovery(t *testing.T) {
	agent.SetFlag(false)
	m := cmdio.ListMetadata{Truncated: true, Next: new("gcx y"), Counts: cmdio.ListCounts{Returned: 3}}
	var buf bytes.Buffer
	cmdio.EmitListPageHint(&buf, m, cmdio.ListOptions{Hint: func(cmdio.ListMetadata) (string, bool) { return "custom. See more with", true }})
	assert.Equal(t, "hint: custom. See more with: gcx y\n", buf.String())

	buf.Reset()
	cmdio.EmitListPageHint(&buf, m, cmdio.ListOptions{Hint: func(cmdio.ListMetadata) (string, bool) { return "", false }})
	assert.Contains(t, buf.String(), "showing first 3")

	opts := newListIO(t, "--json", "list")
	buf.Reset()
	opts.EmitListPageHint(&buf, m, cmdio.ListOptions{})
	assert.Empty(t, buf.String(), "no hint under --json list")
}

type yamlBase struct {
	ID string `json:"id"`
}

type yamlStamp struct{ v string }

func (s yamlStamp) MarshalText() ([]byte, error) { return []byte("ts:" + s.v), nil }

// yamlItem has an untagged field, an embedded struct, a string with \r\n and
// a TextMarshaler: the shapes goccy would encode differently from JSON.
type yamlItem struct {
	yamlBase

	RootServiceName string
	Note            string    `json:"note"`
	Stamp           yamlStamp `json:"stamp"`
}

func TestEncodeListYAMLItemsMatchDefaultCodec(t *testing.T) {
	items := []yamlItem{
		{yamlBase{"i1"}, "svc", "line1\r\nline2: x", yamlStamp{"1"}},
		{yamlBase{"i2"}, "svc2", "plain", yamlStamp{"2"}},
	}
	_, r := cmdio.CompleteList(items, 5)
	page := cmdio.NewListPage(items, r, newPageFlags(), cmdio.ListOptions{})

	opts := newListIO(t, "-o", "yaml")
	var got bytes.Buffer
	require.NoError(t, cmdio.EncodeList(opts, &got, page, nil))
	assertYAMLTopLevelOrder(t, got.String())
	assert.Contains(t, got.String(), "RootServiceName: svc")
	assert.NotContains(t, got.String(), "rootservicename")

	var want bytes.Buffer
	require.NoError(t, format.NewYAMLCodec().Encode(&want, items))
	var gotDoc struct {
		Items any `json:"items"`
	}
	require.NoError(t, yaml.Unmarshal(got.Bytes(), &gotDoc))
	var wantItems any
	require.NoError(t, yaml.Unmarshal(want.Bytes(), &wantItems))
	assert.Equal(t, wantItems, gotDoc.Items)

	list, ok := wantItems.([]any)
	require.True(t, ok)
	first, ok := list[0].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "line1\r\nline2: x", first["note"])
	assert.Equal(t, "i1", first["id"])
	assert.Equal(t, "ts:1", first["stamp"])

	// The whole document equals the default codec's output once sorted.
	var defaultOut bytes.Buffer
	require.NoError(t, format.NewYAMLCodec().Encode(&defaultOut, page))
	var a, b any
	require.NoError(t, yaml.Unmarshal(got.Bytes(), &a))
	require.NoError(t, yaml.Unmarshal(defaultOut.Bytes(), &b))
	assert.Equal(t, b, a)
}
