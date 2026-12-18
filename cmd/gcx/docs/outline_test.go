package docs //nolint:testpackage // white-box tests call newDocsCommand without exported test constructors.

import (
	"encoding/json"
	"testing"

	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/mcp-doc-server/pkg/grafanadocs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOutlineCommandSuccess(t *testing.T) {
	disableAgentMode(t)
	const url = "https://grafana.com/docs/tempo/latest/"

	stdout, _, err := testCommand(t, loadTestIndex(t), okDoc(), "outline", url, "-o", "json")
	require.NoError(t, err)

	var res struct {
		URL      string `json:"url"`
		Headings []struct {
			Level int    `json:"level"`
			Text  string `json:"text"`
			Line  int    `json:"line"`
		} `json:"headings"`
	}
	require.NoError(t, json.Unmarshal([]byte(stdout), &res))
	assert.Equal(t, url, res.URL)
	require.Len(t, res.Headings, 3)
	assert.Equal(t, "Doc Title", res.Headings[0].Text)
	assert.Equal(t, 1, res.Headings[0].Level)
	assert.Equal(t, "Alpha", res.Headings[1].Text)
	assert.Equal(t, "Beta", res.Headings[2].Text)
}

func TestOutlineShorthandResolution(t *testing.T) {
	disableAgentMode(t)
	idx := loadTestIndex(t)

	t.Run("shorthand resolves and shows outline", func(t *testing.T) {
		stdout, stderr, err := testCommand(t, idx, okDoc(), "outline", "clustering", "-o", "json")
		require.NoError(t, err)

		var res struct {
			URL      string `json:"url"`
			Headings []struct {
				Text string `json:"text"`
			} `json:"headings"`
		}
		require.NoError(t, json.Unmarshal([]byte(stdout), &res))
		assert.Contains(t, res.URL, "clustering")
		require.NotEmpty(t, res.Headings)
		assert.Contains(t, stderr, `resolved "clustering"`)
	})

	t.Run("shorthand with product scopes resolution", func(t *testing.T) {
		stdout, _, err := testCommand(t, idx, okDoc(), "outline", "configuration", "--product", "tempo", "-o", "json")
		require.NoError(t, err)

		var res struct {
			URL string `json:"url"`
		}
		require.NoError(t, json.Unmarshal([]byte(stdout), &res))
		assert.Contains(t, res.URL, "configuration")
		assert.Contains(t, res.URL, "tempo")
	})

	t.Run("product filter excludes non-matching products", func(t *testing.T) {
		_, _, err := testCommand(t, idx, okDoc(), "outline", "configuration", "--product", "agent")
		require.Error(t, err)
		assert.Contains(t, err.Error(), `no "agent" page in the docs index`)
	})

	t.Run("no match gives guidance", func(t *testing.T) {
		_, _, err := testCommand(t, idx, okDoc(), "outline", "zzzznotathing")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "no page in the docs index matches")
	})
}

func TestOutlineChildPages(t *testing.T) {
	disableAgentMode(t)
	idx := loadTestIndex(t)

	t.Run("directory page includes child pages", func(t *testing.T) {
		// The sample index has tempo/latest.md as parent with configuration.md as child.
		stdout, _, err := testCommand(t, idx, okDoc(), "outline", "https://grafana.com/docs/tempo/latest.md", "-o", "json")
		require.NoError(t, err)

		var res struct {
			URL        string `json:"url"`
			ChildPages []struct {
				Title string `json:"title"`
				URL   string `json:"url"`
			} `json:"child_pages"`
		}
		require.NoError(t, json.Unmarshal([]byte(stdout), &res))
		require.NotEmpty(t, res.ChildPages, "directory page should have child pages")
		assert.Equal(t, "Configuration", res.ChildPages[0].Title)
		assert.Contains(t, res.ChildPages[0].URL, "configuration")
	})

	t.Run("leaf page has no child pages", func(t *testing.T) {
		stdout, _, err := testCommand(t, idx, okDoc(), "outline", "https://grafana.com/docs/tempo/latest/configuration.md", "-o", "json")
		require.NoError(t, err)

		var res struct {
			ChildPages []struct{} `json:"child_pages"`
		}
		require.NoError(t, json.Unmarshal([]byte(stdout), &res))
		assert.NotNil(t, res.ChildPages, "child_pages must serialize as [] not null")
		assert.Empty(t, res.ChildPages, "leaf page should have no child pages")
	})
}

func TestFindChildPages(t *testing.T) {
	idx := &grafanadocs.Index{Entries: []grafanadocs.Entry{
		{Title: "Root", URL: "https://grafana.com/docs/tempo/latest.md"},
		{Title: "Config", URL: "https://grafana.com/docs/tempo/latest/configuration.md"},
		{Title: "Nested", URL: "https://grafana.com/docs/tempo/latest/configuration/manifest.md"},
		{Title: "Sibling", URL: "https://grafana.com/docs/tempo/latest-other.md"},
	}}

	for name, in := range map[string]string{
		"trailing slash":         "https://grafana.com/docs/tempo/latest/",
		"md suffix":              "https://grafana.com/docs/tempo/latest.md",
		"fragment":               "https://grafana.com/docs/tempo/latest/#overview",
		"query":                  "https://grafana.com/docs/tempo/latest/?x=1",
		"extra trailing slashes": "https://grafana.com/docs/tempo/latest//",
		"bare question mark":     "https://grafana.com/docs/tempo/latest/?",
	} {
		t.Run(name, func(t *testing.T) {
			got := findChildPages(idx, in)
			require.Len(t, got, 1, "only direct children, not nested or sibling pages")
			assert.Equal(t, "Config", got[0].Title)
		})
	}
}

func TestOutlineTextOutputListsChildPages(t *testing.T) {
	disableAgentMode(t)
	stdout, _, err := testCommand(t, loadTestIndex(t), okDoc(), "outline", "https://grafana.com/docs/tempo/latest.md")
	require.NoError(t, err)
	assert.Contains(t, stdout, "HEADING")
	assert.Contains(t, stdout, "TITLE")
	assert.Contains(t, stdout, "https://grafana.com/docs/tempo/latest/configuration.md")
}

func TestOutlineIndexLoadErrorKeepsHeadings(t *testing.T) {
	disableAgentMode(t)
	t.Setenv("DOCS_INDEX_URL", "http://127.0.0.1:1/llms-full.txt") // not https: rejected before any network call
	stdout, stderr, err := testCommand(t, nil, okDoc(), "outline", "https://grafana.com/docs/tempo/latest/", "-o", "json")
	require.NoError(t, err, "a page that was fetched is still outlined when the index can't be loaded")

	var res struct {
		Headings   []struct{} `json:"headings"`
		ChildPages []struct{} `json:"child_pages"`
	}
	require.NoError(t, json.Unmarshal([]byte(stdout), &res))
	assert.Len(t, res.Headings, 3)
	assert.NotNil(t, res.ChildPages)
	assert.Empty(t, res.ChildPages)
	assert.Contains(t, stderr, "showing headings only; the docs index, which lists child pages, couldn't be loaded: rejected index URL scheme")
	assert.NotContains(t, stderr, "grafanadocs:", "the internal package prefix is stripped, as in fetch errors")
	assert.NotContains(t, stderr, "loading docs index", "the warning says that part in words")
}

func TestOutline_InvalidInputsAreUsageErrors(t *testing.T) {
	for name, args := range map[string][]string{
		"empty argument": {"outline", " "},
		"blank product":  {"outline", "traceql", "--product", " "},
		"schemeless URL": {"outline", "grafana.com/docs/tempo/latest/"},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := testCommand(t, nil, nil, args...)
			require.Error(t, err)
			var usage *gcxerrors.UsageError
			require.ErrorAs(t, err, &usage, "want usage error (exit 2)")
		})
	}
}
