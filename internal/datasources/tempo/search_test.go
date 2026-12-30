package tempo_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/grafana/gcx/internal/datasources/tempo"
	"github.com/grafana/gcx/internal/providers"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestQueryCmd_PadTraceIDsFlag(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bootdata", "/apis/iam.grafana.app/v0alpha1/whoami":
			http.Error(w, `{"message":"not a cloud stack"}`, http.StatusNotFound)
		case "/api/datasources/proxy/uid/tempo-uid/api/search":
			w.Header().Set("Content-Type", "application/json")
			_, err := w.Write([]byte(`{"traces":[{"traceID":"abc123","rootServiceName":"svc","rootTraceName":"op","startTimeUnixNano":"1","durationMs":10}]}`))
			assert.NoError(t, err)
		default:
			t.Fatalf("unexpected request path: %s", r.URL.Path)
		}
	}))
	defer srv.Close()

	loader := &providers.ConfigLoader{}
	loader.SetConfigFile(writeTempoTestConfig(t, `
contexts:
  default:
    grafana:
      server: "`+srv.URL+`"
      token: "test-token"
      org-id: 1
      tls:
        insecure-skip-verify: true
    datasources:
      tempo: tempo-uid
current-context: default
`))

	// Default: the ID is printed exactly as Tempo returned it.
	stdout, _, err := execTempoCmd(tempo.QueryCmd(loader), []string{"query", "-o", "json", `{}`})
	require.NoError(t, err)
	assert.Contains(t, stdout, `"traceID": "abc123"`)

	// --pad-trace-ids opts in to the 32-character form.
	stdout, _, err = execTempoCmd(tempo.QueryCmd(loader), []string{"query", "--pad-trace-ids", "-o", "json", `{}`})
	require.NoError(t, err)
	assert.Contains(t, stdout, `"traceID": "00000000000000000000000000abc123"`)
}
