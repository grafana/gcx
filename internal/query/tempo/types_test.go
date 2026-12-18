package tempo_test

import (
	"encoding/json"
	"testing"

	"github.com/grafana/gcx/internal/query/tempo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// BaselineResult is only the display value of the table, wide and csv codecs;
// json and yaml output is the gcx.list envelope, so the wrapper carries no
// list metadata of its own.
func TestBaselineResultCarriesNoListMetadata(t *testing.T) {
	result := &tempo.BaselineResult{
		SeedTraceID: "seed",
		Candidates:  []tempo.BaselineCandidate{{TraceID: "candidate-a"}},
	}

	payload, err := json.Marshal(result)
	require.NoError(t, err)
	assert.NotContains(t, string(payload), "list_meta")
	assert.Contains(t, string(payload), `"candidates"`)
}
