package grafana_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"

	"github.com/grafana/gcx/internal/config"
	servergrafana "github.com/grafana/gcx/internal/server/grafana"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestExecHelperProcess is the credential helper re-executed by the exec
// tests; it is a no-op in a normal test run.
func TestExecHelperProcess(t *testing.T) {
	if os.Getenv("GCX_EXEC_HELPER") != "1" {
		return
	}
	fmt.Fprintf(os.Stdout, `{"apiVersion":"client.authentication.k8s.io/v1","kind":"ExecCredential","status":{"token":%q}}`,
		os.Getenv("GCX_EXEC_HELPER_TOKEN"))
	os.Exit(0)
}

func execGrafana(t *testing.T, server, token string) *config.GrafanaConfig {
	t.Helper()
	return &config.GrafanaConfig{
		Server:     server,
		StackID:    12345,
		AuthMethod: "exec",
		Exec: &config.ExecConfig{
			Command:         os.Args[0],
			Args:            []string{"-test.run=^TestExecHelperProcess$", "--", t.Name()},
			InteractiveMode: "Never",
			Env: []config.ExecEnvVar{
				{Name: "GCX_EXEC_HELPER", Value: "1"},
				{Name: "GCX_EXEC_HELPER_TOKEN", Value: token},
			},
		},
	}
}

func TestAuthenticateAndProxyHandlerExecReplacesBrowserAuthorization(t *testing.T) {
	var got atomic.Value
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.Store(r.Header.Get("Authorization"))
		_, _ = w.Write([]byte("proxied"))
	}))
	t.Cleanup(upstream.Close)

	handler := servergrafana.AuthenticateAndProxyHandler(&config.Context{Name: "exec", Grafana: execGrafana(t, upstream.URL, "minted-html")})
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/example", nil)
	req.Header.Set("Authorization", "Bearer browser-supplied")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)

	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	assert.Equal(t, "Bearer minted-html", got.Load())
}

func TestAuthenticateAndProxyHandlerExecDoesNotLeakAcrossOrigins(t *testing.T) {
	var thirdPartyHits atomic.Int32
	var thirdPartyAuth atomic.Value
	thirdPartyAuth.Store("")
	thirdParty := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		thirdPartyHits.Add(1)
		thirdPartyAuth.Store(r.Header.Get("Authorization"))
	}))
	t.Cleanup(thirdParty.Close)
	var upstreamAuth atomic.Value
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamAuth.Store(r.Header.Get("Authorization"))
		http.Redirect(w, r, thirdParty.URL+"/landing", http.StatusFound)
	}))
	t.Cleanup(upstream.Close)

	handler := servergrafana.AuthenticateAndProxyHandler(&config.Context{Name: "exec", Grafana: execGrafana(t, upstream.URL, "minted-leak")})
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/example", nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)

	assert.Equal(t, http.StatusOK, response.Code, response.Body.String())
	assert.Equal(t, "Bearer minted-leak", upstreamAuth.Load(), "the exec helper must have minted a token for the origin")
	assert.EqualValues(t, 1, thirdPartyHits.Load(), "the redirect is followed, without credentials")
	assert.Empty(t, thirdPartyAuth.Load(), "the exec token must not reach another origin")
}
