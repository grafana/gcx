package docs //nolint:testpackage // white-box tests call newDocsCommand without exported test constructors.

import (
	"testing"

	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/stretchr/testify/require"
)

func TestGet_InvalidFlagsAreUsageErrors(t *testing.T) {
	for name, args := range map[string][]string{
		"negative offset": {"get", "https://grafana.com/docs/x/", "--offset", "-1"},
		"blank section":   {"get", "https://grafana.com/docs/x/", "--section", " "},
		"blank product":   {"get", "traceql", "--product", " "},
		"schemeless host": {"get", "grafana.com/docs/tempo/latest/"},
		"schemeless www":  {"get", "www.grafana.com/docs/tempo/latest/"},
		"docs path":       {"get", "/docs/tempo/latest/"},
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
	require.Equal(t, "pass the full URL: https://grafana.com/docs/tempo/latest/", usage.Suggestions[0])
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
