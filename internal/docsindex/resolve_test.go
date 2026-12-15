package docsindex_test

import (
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/docsindex"
	"github.com/grafana/gcx/internal/gcxerrors"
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
			wantErr: "no matching page found",
		},
		{
			name:    "no match with product includes product in hint",
			input:   "zzzznotathing",
			product: "tempo",
			wantErr: "gcx docs search --product tempo zzzznotathing",
		},
		{
			name:    "no match with product suggests list-products",
			input:   "zzzznotathing",
			product: "tempo",
			wantErr: "gcx docs list-products",
		},
		{
			name:    "no match with single-quote in input is safely quoted",
			input:   "it's a trap",
			wantErr: `'it'\''s a trap'`,
		},
		{
			name:    "no match with single-quote in product is safely quoted",
			input:   "zzzznotathing",
			product: "o'reilly",
			wantErr: `--product 'o'\''reilly'`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, _, err := docsindex.ResolveShorthand(idx, tt.input, tt.product)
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
	_, _, err := docsindex.ResolveShorthand(idx, "zzzznotathing", "")
	var detailed *gcxerrors.DetailedError
	require.ErrorAs(t, err, &detailed)
	assert.Equal(t, gcxerrors.SummaryResourceNotFound, detailed.Summary)
}

func TestResolveShorthandReturnsRunnerUps(t *testing.T) {
	t.Run("runner-ups exclude the top hit", func(t *testing.T) {
		got, alts, err := docsindex.ResolveShorthand(testIndex(t), "query", "")
		require.NoError(t, err)
		require.Len(t, alts, 1, "the fixture has two pages whose description mentions query")
		assert.NotEqual(t, got, alts[0].URL)
	})

	t.Run("runner-ups are capped", func(t *testing.T) {
		const fixture = `# Grafana documentation

## Grafana Tempo Documentation
- [Tempo one](https://grafana.com/docs/tempo/latest/one.md): Tempo page.
- [Tempo two](https://grafana.com/docs/tempo/latest/two.md): Tempo page.
- [Tempo three](https://grafana.com/docs/tempo/latest/three.md): Tempo page.
- [Tempo four](https://grafana.com/docs/tempo/latest/four.md): Tempo page.
- [Tempo five](https://grafana.com/docs/tempo/latest/five.md): Tempo page.
`
		idx, err := grafanadocs.LoadIndexFromReader(strings.NewReader(fixture))
		require.NoError(t, err)
		_, alts, err := docsindex.ResolveShorthand(idx, "tempo", "")
		require.NoError(t, err)
		assert.Len(t, alts, docsindex.Alternatives)
	})

	t.Run("a single match has no runner-ups", func(t *testing.T) {
		_, alts, err := docsindex.ResolveShorthand(testIndex(t), "logql", "")
		require.NoError(t, err)
		assert.Empty(t, alts)
	})
}

func TestResolveShorthandDropsDuplicateRunnerUps(t *testing.T) {
	const fixture = `# Grafana documentation

## Grafana Tempo Documentation
- [Tempo one](https://grafana.com/docs/tempo/latest/one.md): Tempo page.
- [Tempo two](https://grafana.com/docs/tempo/latest/two.md): Tempo page.

## Grafana Cloud Documentation
- [Tempo one](https://grafana.com/docs/tempo/latest/one.md): Tempo page.
- [Tempo two](https://grafana.com/docs/tempo/latest/two.md): Tempo page.
- [Tempo three](https://grafana.com/docs/tempo/latest/three.md): Tempo page.
`
	idx, err := grafanadocs.LoadIndexFromReader(strings.NewReader(fixture))
	require.NoError(t, err)
	top, alts, err := docsindex.ResolveShorthand(idx, "tempo", "")
	require.NoError(t, err)
	seen := map[string]bool{top: true}
	for _, a := range alts {
		assert.False(t, seen[a.URL], "runner-up repeats a page already offered: %s", a.URL)
		seen[a.URL] = true
	}
	assert.Len(t, alts, docsindex.Alternatives, "duplicates are skipped, not counted")
}
