package fleet //nolint:testpackage // Tests unexported Fleet command constructors.

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPipelineListEncodesEmptyResultAsEmptyArray(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, pathListPipelines) {
			writeContractJSON(t, w, map[string]any{"pipelines": []map[string]any{}})
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(server.Close)

	for _, format := range []string{"json", "yaml"} {
		t.Run(format, func(t *testing.T) {
			cmd := (&fleetHelper{loader: &fakeRESTLoader{url: server.URL}}).newPipelineListCommand()
			var stdout bytes.Buffer
			cmd.SetOut(&stdout)
			cmd.SetArgs([]string{"-o", format})
			require.NoError(t, cmd.Execute())

			assert.Equal(t, "[]", strings.TrimSpace(stdout.String()))
		})
	}
}
