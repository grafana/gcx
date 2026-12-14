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
		"blank product":   {"get", "https://grafana.com/docs/x/", "--product", " "},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := testCommand(t, nil, nil, args...)
			require.Error(t, err)
			var usage *gcxerrors.UsageError
			require.ErrorAs(t, err, &usage, "want usage error (exit 2)")
		})
	}
}
