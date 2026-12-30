package testutils

import (
	"encoding/json"
	"strings"
	"testing"

	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/stretchr/testify/require"
)

// AssertWideColumnsInJSON checks that every column shown in -o wide has a
// matching top-level JSON key on row, unless listed in allowlist.
// The allowlist is shrink-only: if an allowlisted column now exists in JSON,
// the test fails so the entry gets removed.
func AssertWideColumnsInJSON[T any](t *testing.T, table cmdio.Table[T], row T, allowlist map[string]bool) {
	t.Helper()

	raw, err := json.Marshal(row)
	require.NoError(t, err)

	var fields map[string]any
	require.NoError(t, json.Unmarshal(raw, &fields))

	for _, col := range table.Columns {
		if col.Visible == cmdio.NarrowOnly {
			continue
		}

		key := strings.ToLower(strings.ReplaceAll(col.Header, " ", "_"))
		_, inJSON := fields[key]
		allowed := allowlist[key]

		if !inJSON && !allowed {
			t.Errorf("wide column %q expects JSON key %q, but it is missing (add to JSON or allowlist)", col.Header, key)
		}
		if inJSON && allowed {
			t.Errorf("wide column %q now has JSON key %q; remove %q from the allowlist", col.Header, key, key)
		}
	}
}

