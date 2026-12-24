package docs //nolint:testpackage // white-box tests call newDocsCommand without exported test constructors.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/gcxerrors"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/mcp-doc-server/pkg/grafanadocs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sampleDoc is a small markdown fixture with a predictable heading layout
// used by both get and outline tests.
const sampleDoc = `# Doc Title

## Alpha

First section text.

## Beta

Second section text.
`

// okDoc returns a fetcher that always serves sampleDoc for the requested URL,
// so the get/outline success paths run without any network access.
func okDoc() docFetcher {
	return func(_ context.Context, u string) (*grafanadocs.Doc, error) {
		return &grafanadocs.Doc{URL: u, Content: []byte(sampleDoc)}, nil
	}
}

func schemeRejectingFetcher() docFetcher {
	return func(ctx context.Context, u string) (*grafanadocs.Doc, error) {
		if !strings.HasPrefix(u, "https://") {
			scheme, _, _ := strings.Cut(u, "://")
			return nil, fmt.Errorf("grafanadocs: rejected scheme %q (only https allowed)", scheme)
		}
		return okDoc()(ctx, u)
	}
}

func TestGetCommandSuccess(t *testing.T) {
	disableAgentMode(t)
	const url = "https://grafana.com/docs/tempo/latest/"

	t.Run("offset/limit paging returns a bounded range", func(t *testing.T) {
		stdout, _, err := testCommand(t, nil, okDoc(), "get", url, "--offset", "0", "--limit", "3", "-o", "json")
		require.NoError(t, err)

		var res struct {
			Content       string `json:"content"`
			URL           string `json:"url"`
			TotalLines    int    `json:"total_lines"`
			ReturnedRange [2]int `json:"returned_range"`
		}
		require.NoError(t, json.Unmarshal([]byte(stdout), &res))
		assert.Equal(t, url, res.URL)
		assert.Equal(t, [2]int{1, 3}, res.ReturnedRange)
		assert.Equal(t, 10, res.TotalLines)
		assert.Contains(t, res.Content, "# Doc Title")
		assert.Contains(t, res.Content, "## Alpha")
		assert.NotContains(t, res.Content, "## Beta")
	})

	t.Run("section extraction returns only that section", func(t *testing.T) {
		stdout, _, err := testCommand(t, nil, okDoc(), "get", url, "--section", "Alpha", "-o", "json")
		require.NoError(t, err)

		var res struct {
			Content       string `json:"content"`
			ReturnedRange [2]int `json:"returned_range"`
		}
		require.NoError(t, json.Unmarshal([]byte(stdout), &res))
		assert.Equal(t, [2]int{3, 6}, res.ReturnedRange)
		assert.Contains(t, res.Content, "## Alpha")
		assert.Contains(t, res.Content, "First section text.")
		assert.NotContains(t, res.Content, "## Beta")
	})

	t.Run("missing section is a helpful error", func(t *testing.T) {
		_, _, err := testCommand(t, nil, okDoc(), "get", url, "--section", "Nonexistent")
		require.Error(t, err)
		var detailed *gcxerrors.DetailedError
		require.ErrorAs(t, err, &detailed)
		assert.Equal(t, gcxerrors.SummaryResourceNotFound, detailed.Summary)
		assert.Contains(t, detailed.Details, url+` has no heading "Nonexistent"`)
		require.Len(t, detailed.Suggestions, 1)
		assert.Contains(t, detailed.Suggestions[0], "gcx docs outline "+url)
	})

	t.Run("negative limit uses the default cap", func(t *testing.T) {
		stdoutNeg, _, err := testCommand(t, nil, okDoc(), "get", url, "--limit", "-1", "-o", "json")
		require.NoError(t, err)
		stdoutZero, _, err := testCommand(t, nil, okDoc(), "get", url, "--limit", "0", "-o", "json")
		require.NoError(t, err)

		var neg, zero struct {
			Content       string `json:"content"`
			TotalLines    int    `json:"total_lines"`
			ReturnedRange [2]int `json:"returned_range"`
		}
		require.NoError(t, json.Unmarshal([]byte(stdoutNeg), &neg))
		require.NoError(t, json.Unmarshal([]byte(stdoutZero), &zero))
		assert.Equal(t, zero.ReturnedRange, neg.ReturnedRange)
		assert.Equal(t, zero.TotalLines, neg.TotalLines)
		assert.Equal(t, zero.Content, neg.Content)
		assert.Equal(t, [2]int{1, 10}, neg.ReturnedRange)
	})
}

func TestGetPartialityHint(t *testing.T) {
	const url = "https://grafana.com/docs/tempo/latest/"

	t.Run("partial page emits a hint", func(t *testing.T) {
		disableAgentMode(t)
		_, stderr, err := testCommand(t, nil, okDoc(), "get", url, "--offset", "0", "--limit", "3")
		require.NoError(t, err)
		assert.Contains(t, stderr, "showing lines 1-3 of 10")
		assert.Contains(t, stderr, "gcx docs get "+url+" --offset 3 --limit 3\n")
	})

	t.Run("caller URL with shell characters is single-quoted", func(t *testing.T) {
		disableAgentMode(t)
		const risky = "https://grafana.com/docs/tempo/latest/?a=$(touch /tmp/x)"
		_, stderr, err := testCommand(t, nil, okDoc(), "get", risky, "--limit", "3")
		require.NoError(t, err)
		assert.Contains(t, stderr, "'"+risky+"'")
		assert.NotContains(t, stderr, `"`+risky+`"`)
	})

	t.Run("full page emits no hint", func(t *testing.T) {
		disableAgentMode(t)
		_, stderr, err := testCommand(t, nil, okDoc(), "get", url, "--limit", "100")
		require.NoError(t, err)
		assert.Empty(t, stderr)
	})

	t.Run("section extraction emits no hint", func(t *testing.T) {
		disableAgentMode(t)
		_, stderr, err := testCommand(t, nil, okDoc(), "get", url, "--section", "Alpha")
		require.NoError(t, err)
		assert.Empty(t, stderr)
	})

	t.Run("agent mode emits a JSONL hint", func(t *testing.T) {
		enableAgentMode(t)
		_, stderr, err := testCommand(t, nil, okDoc(), "get", url, "--offset", "0", "--limit", "3", "-o", "text")
		require.NoError(t, err)
		assert.Contains(t, stderr, `"class":"hint"`)
		assert.Contains(t, stderr, "showing lines 1-3 of 10")
		assert.True(t, strings.HasPrefix(strings.TrimSpace(stderr), "{"), "agent-mode hint must be JSONL")
	})
}

func TestGetShorthandResolution(t *testing.T) {
	disableAgentMode(t)
	idx := loadTestIndex(t)

	t.Run("shorthand resolves and fetches", func(t *testing.T) {
		stdout, stderr, err := testCommand(t, idx, okDoc(), "get", "clustering", "-o", "json")
		require.NoError(t, err)

		var res struct {
			URL string `json:"url"`
		}
		require.NoError(t, json.Unmarshal([]byte(stdout), &res))
		assert.Contains(t, res.URL, "clustering")
		assert.Contains(t, stderr, `resolved "clustering"`)
		assert.Contains(t, stderr, res.URL)
	})

	t.Run("full URL skips shorthand and emits no resolution hint", func(t *testing.T) {
		const url = "https://grafana.com/docs/tempo/latest/"
		_, stderr, err := testCommand(t, idx, okDoc(), "get", url, "--limit", "100", "-o", "json")
		require.NoError(t, err)
		assert.NotContains(t, stderr, "resolved")
	})

	t.Run("http URL is a usage error, not a search", func(t *testing.T) {
		const url = "http://grafana.com/docs/tempo/latest/"
		_, _, err := testCommand(t, idx, schemeRejectingFetcher(), "get", url)
		var usage *gcxerrors.UsageError
		require.ErrorAs(t, err, &usage)
		require.Len(t, usage.Suggestions, 1)
		assert.Contains(t, usage.Suggestions[0], "gcx docs get https://grafana.com/docs/tempo/latest/")
		assert.NotContains(t, err.Error(), "docs index matches")
	})

	t.Run("product flag scopes resolution", func(t *testing.T) {
		stdout, _, err := testCommand(t, idx, okDoc(), "get", "configuration", "--product", "tempo", "-o", "json")
		require.NoError(t, err)

		var res struct {
			URL string `json:"url"`
		}
		require.NoError(t, json.Unmarshal([]byte(stdout), &res))
		assert.Contains(t, res.URL, "configuration")
		assert.Contains(t, res.URL, "tempo")
	})

	t.Run("product filter excludes non-matching products", func(t *testing.T) {
		// sample-index has Configuration under Tempo only; agent product must not match.
		_, _, err := testCommand(t, idx, okDoc(), "get", "configuration", "--product", "agent")
		require.Error(t, err)
		assert.Contains(t, err.Error(), `no "agent" page in the docs index`)
		assert.Contains(t, err.Error(), "gcx docs list-products")
	})

	t.Run("no match gives guidance", func(t *testing.T) {
		_, _, err := testCommand(t, idx, okDoc(), "get", "zzzznotathing")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "no page in the docs index matches")
	})
}

// TestFetchErrorIsCleaned asserts that a grafanadocs error surfaced by get is
// rewritten into product-facing language: the URL is added for context and the
// internal "grafanadocs:" package prefix is stripped. This exercises the
// cleanFetchErr helper end-to-end through the command.
func TestFetchErrorIsCleaned(t *testing.T) {
	disableAgentMode(t)
	const url = "https://grafana.com/docs/tempo/latest/missing/"
	fetch := func(_ context.Context, _ string) (*grafanadocs.Doc, error) {
		return nil, fmt.Errorf("grafanadocs: doc returned %d", 404)
	}

	_, _, err := testCommand(t, nil, fetch, "get", url)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "fetching "+url)
	assert.Contains(t, err.Error(), "doc returned 404")
	assert.NotContains(t, err.Error(), "grafanadocs:")
}

func TestSectionNotFoundQuotesURL(t *testing.T) {
	disableAgentMode(t)
	const risky = "https://grafana.com/docs/tempo/latest/?a=$(touch /tmp/x)"
	_, _, err := testCommand(t, nil, okDoc(), "get", risky, "--section", "Nope")
	require.Error(t, err)
	assert.Contains(t, err.Error(), cmdio.ShellCommand([]string{"gcx", "docs", "outline", risky}))
	assert.NotContains(t, err.Error(), `"`+risky+`"`, "double quotes leave $(...) live in a POSIX shell")
}
