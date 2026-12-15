package docsindex_test

import (
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/docsindex"
	"github.com/grafana/gcx/internal/gcxerrors"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/mcp-doc-server/pkg/grafanadocs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testIndex(t *testing.T) *grafanadocs.Index {
	t.Helper()
	const fixture = `# Grafana documentation

## Grafana Tempo Documentation
- [TraceQL](https://grafana.com/docs/tempo/latest/traceql.md): Query traces with TraceQL.
- [Configuration](https://grafana.com/docs/tempo/latest/configuration.md): Configure Tempo with these settings.

## Grafana Loki Documentation
- [LogQL](https://grafana.com/docs/loki/latest/query.md): Query logs with LogQL.
`
	idx, err := grafanadocs.LoadIndexFromReader(strings.NewReader(fixture))
	require.NoError(t, err)
	return idx
}

func TestResolveShorthand(t *testing.T) {
	idx := testIndex(t)

	tests := []struct {
		name    string
		input   string
		product string
		wantURL string
		wantErr string
	}{
		{
			name:    "shorthand resolves to top hit",
			input:   "traceql",
			wantURL: "https://grafana.com/docs/tempo/latest/traceql.md",
		},
		{
			name:    "product filter scopes resolution",
			input:   "query",
			product: "loki",
			wantURL: "https://grafana.com/docs/loki/latest/query.md",
		},
		{
			name:    "no match returns error with guidance",
			input:   "zzzznotathing",
			wantErr: `no page in the docs index matches any word in "zzzznotathing"`,
		},
		{
			name:    "no match suggests list-links",
			input:   "zzzznotathing",
			wantErr: "gcx docs list-links",
		},
		{
			name:    "no match in product names the product",
			input:   "zzzznotathing",
			product: "tempo",
			wantErr: `no "tempo" page in the docs index matches "zzzznotathing"`,
		},
		{
			name:    "match in another product suggests searching every product",
			input:   "logql",
			product: "tempo",
			wantErr: "Search all products: gcx docs search logql",
		},
		{
			name:    "single-quote in the suggested search is safely quoted",
			input:   "logql it's",
			product: "tempo",
			wantErr: cmdio.ShellCommand([]string{"gcx", "docs", "search", "logql it's"}),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := docsindex.ResolveShorthand(idx, tt.input, tt.product)
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantURL, got)
		})
	}
}

func TestResolveShorthandNoMatchIsResourceNotFound(t *testing.T) {
	idx := &grafanadocs.Index{}
	_, err := docsindex.ResolveShorthand(idx, "zzzznotathing", "")
	var detailed *gcxerrors.DetailedError
	require.ErrorAs(t, err, &detailed)
	assert.Equal(t, gcxerrors.SummaryResourceNotFound, detailed.Summary)
}

func TestResolveShorthandNoMatchSeparatesDashQuery(t *testing.T) {
	_, err := docsindex.ResolveShorthand(testIndex(t), "-logql", "tempo")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "gcx docs search -- -logql")
}

func TestResolveShorthandNoMatchSkipsEmptySearch(t *testing.T) {
	// A search for words no page matches would come back empty too, so it
	// is not suggested, with or without a product filter.
	for _, product := range []string{"", "tempo"} {
		_, err := docsindex.ResolveShorthand(testIndex(t), "zzzznotathing", product)
		require.Error(t, err)
		assert.NotContains(t, err.Error(), "gcx docs search", "product %q", product)
	}
}

func TestResolveShorthandNoMatchKeepsProductOutOfCommands(t *testing.T) {
	_, err := docsindex.ResolveShorthand(testIndex(t), "logql", "o'reilly")
	var detailed *gcxerrors.DetailedError
	require.ErrorAs(t, err, &detailed)
	assert.Contains(t, detailed.Details, `"o'reilly"`)
	for _, s := range detailed.Suggestions {
		assert.NotContains(t, s, "reilly", "the product a search missed in isn't repeated in a command")
	}
}
