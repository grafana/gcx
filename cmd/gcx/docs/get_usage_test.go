package docs //nolint:testpackage // white-box tests call newDocsCommand without exported test constructors.

import (
	"context"
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/gcxerrors"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/mcp-doc-server/pkg/grafanadocs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGet_InvalidFlagsAreUsageErrors(t *testing.T) {
	for name, args := range map[string][]string{
		"negative offset":               {"get", "https://grafana.com/docs/x/", "--offset", "-1"},
		"blank section":                 {"get", "https://grafana.com/docs/x/", "--section", " "},
		"blank product":                 {"get", "traceql", "--product", " "},
		"schemeless host":               {"get", "grafana.com/docs/tempo/latest/"},
		"schemeless www":                {"get", "www.grafana.com/docs/tempo/latest/"},
		"docs path":                     {"get", "/docs/tempo/latest/"},
		"docs path, no leading slash":   {"get", "docs/tempo/latest/"},
		"non-docs grafana.com page":     {"get", "grafana.com/pricing"},
		"bare grafana.com":              {"get", "grafana.com"},
		"schemeless URL, blank product": {"get", "grafana.com/docs/tempo/latest/", "--product", ""},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := testCommand(t, nil, nil, args...)
			require.Error(t, err)
			var usage *gcxerrors.UsageError
			require.ErrorAs(t, err, &usage, "want usage error (exit 2)")
		})
	}
}

func TestSchemelessURLSuggestsFullURL(t *testing.T) {
	_, _, err := testCommand(t, nil, nil, "get", "www.grafana.com/docs/tempo/latest/")
	var usage *gcxerrors.UsageError
	require.ErrorAs(t, err, &usage)
	require.Len(t, usage.Suggestions, 1)
	require.Equal(t, "Use the full URL: gcx docs get https://grafana.com/docs/tempo/latest/", usage.Suggestions[0])
}

func TestBlankProductIgnoredForFullURL(t *testing.T) {
	disableAgentMode(t)
	for _, sub := range []string{"get", "outline"} {
		t.Run(sub, func(t *testing.T) {
			_, _, err := testCommand(t, loadTestIndex(t), okDoc(), sub, "https://grafana.com/docs/tempo/latest/", "--product", "")
			require.NoError(t, err, "--product is ignored for a full URL, so a blank value is not an error")
		})
	}
}

func TestSchemelessURLCases(t *testing.T) {
	for _, tc := range []struct {
		in   string
		kind urlKind
		url  string
	}{
		{"grafana.com/docs/tempo/latest/", docsPage, "https://grafana.com/docs/tempo/latest/"},
		{"WWW.Grafana.com/DOCS/tempo/latest/", docsPage, "https://grafana.com/docs/tempo/latest/"},
		{"/docs/tempo/latest/", docsPage, "https://grafana.com/docs/tempo/latest/"},
		{"docs/tempo/latest/", docsPage, "https://grafana.com/docs/tempo/latest/"},
		{"/docs//tempo/latest/", docsPage, "https://grafana.com/docs/tempo/latest/"},
		{" /docs/tempo/latest/ ", docsPage, "https://grafana.com/docs/tempo/latest/"},
		{"https:/grafana.com/docs/tempo/latest/", docsPage, "https://grafana.com/docs/tempo/latest/"},
		{"HTTPS:grafana.com/docs/tempo/latest/", docsPage, "https://grafana.com/docs/tempo/latest/"},
		{"http:/www.grafana.com/docs/tempo/latest/", docsPage, "https://grafana.com/docs/tempo/latest/"},
		{"//grafana.com/docs/tempo/latest/", docsPage, "https://grafana.com/docs/tempo/latest/"},
		{"grafana.com:443/docs/tempo/latest/", docsPage, "https://grafana.com/docs/tempo/latest/"},
		{"https:/grafana.com:8443/docs/tempo/latest/", docsPage, "https://grafana.com/docs/tempo/latest/"},
		{"grafana.com/docs", docsRoot, ""},
		{"www.grafana.com/docs/?x=1", docsRoot, ""},
		{"/docs", docsRoot, ""},
		{"/docs#top", docsRoot, ""},
		{"docs/", docsRoot, ""},
		{"/docs//", docsRoot, ""},
		{"grafana.com/docs//?x", docsRoot, ""},
		{"grafana.com/pricing", notDocs, ""},
		{"grafana.com/documentation", notDocs, ""},
		{"grafana.com", notDocs, ""},
		{"Grafana.com/", notDocs, ""},
		{"www.grafana.com?x=1", notDocs, ""},
		{"grafana.com:", notDocs, ""},
		{"https:/grafana.com/pricing", notDocs, ""},
		{"https:/evil.com/docs/tempo/", otherHost, ""},
		{"//evil.com/docs/tempo/", otherHost, ""},
	} {
		got, kind := schemelessURL(tc.in)
		assert.Equal(t, tc.kind, kind, tc.in)
		assert.Equal(t, tc.url, got, tc.in)
	}
	for _, query := range []string{"traceql", "tempo docs", "grafana.community", "grafana.com.example/docs/x", "grafana.com:abc/docs/x", "https proxy", "httpserver: config", "documentation", "docs", "/documentation", "/tempo/latest/"} {
		_, kind := schemelessURL(query)
		assert.Equal(t, notURL, kind, query)
	}
}

func TestBlankProductWithSchemelessURLShowsURLError(t *testing.T) {
	_, _, err := testCommand(t, nil, nil, "get", "grafana.com/docs/tempo/latest/", "--product", "")
	var usage *gcxerrors.UsageError
	require.ErrorAs(t, err, &usage)
	assert.Contains(t, usage.Message, "isn't a full URL")
}

func TestNonDocsGrafanaPageIsRejected(t *testing.T) {
	_, _, err := testCommand(t, nil, nil, "get", "grafana.com/pricing")
	var usage *gcxerrors.UsageError
	require.ErrorAs(t, err, &usage)
	assert.Contains(t, usage.Message, "isn't a documentation page")
	require.Len(t, usage.Suggestions, 1)
	assert.Contains(t, usage.Suggestions[0], "gcx docs list-links")
}

func TestFullURLsFetchDocRefusesAreUsageErrors(t *testing.T) {
	fetchCalled := func(ctx context.Context, u string) (*grafanadocs.Doc, error) {
		t.Errorf("fetch called for %s; the URL should be rejected first", u)
		return okDoc()(ctx, u)
	}
	listLinks := []string{"gcx", "docs", "list-links"}
	listProducts := []string{"gcx", "docs", "list-products"}
	getURL := func(u string) []string { return []string{"gcx", "docs", "get", u} }
	for _, tc := range []struct {
		in, message string
		command     []string
	}{
		{"https://evil.com/docs/x", "isn't a grafana.com documentation page", listLinks},
		{"https://grafana.com/pricing", "isn't a documentation page", listLinks},
		{"https://grafana.com/docs/", "is the documentation home page", listProducts},
		{"https://grafana.com/docs//", "is the documentation home page", listProducts},
		{"http://grafana.com/docs/tempo/latest/", "isn't an https://grafana.com URL", getURL("https://grafana.com/docs/tempo/latest/")},
		{"https://www.grafana.com/docs/tempo/latest/?x=1", "isn't an https://grafana.com URL", getURL("https://grafana.com/docs/tempo/latest/?x=1")},
		{"https://Grafana.com:443/DOCS/tempo/latest/", "isn't an https://grafana.com URL", getURL("https://grafana.com/docs/tempo/latest/")},
		{"ftp://grafana.com/docs/tempo/", "isn't an https://grafana.com URL", getURL("https://grafana.com/docs/tempo/")},
	} {
		t.Run(tc.in, func(t *testing.T) {
			_, _, err := testCommand(t, nil, fetchCalled, "get", tc.in)
			var usage *gcxerrors.UsageError
			require.ErrorAs(t, err, &usage, "want usage error (exit 2)")
			assert.Contains(t, usage.Message, tc.message)
			require.Len(t, usage.Suggestions, 1)
			assert.True(t, strings.HasSuffix(usage.Suggestions[0], ": "+cmdio.ShellCommand(tc.command)), usage.Suggestions[0])
		})
	}
}

func TestValidFullURLIsFetched(t *testing.T) {
	disableAgentMode(t)
	_, _, err := testCommand(t, nil, okDoc(), "get", "https://grafana.com/docs/tempo/latest/?x=1#top")
	require.NoError(t, err)
}
