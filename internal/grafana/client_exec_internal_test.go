package grafana

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/grafana/gcx/internal/config"
	"github.com/stretchr/testify/require"
)

// TestExecHelperProcess is the credential helper the exec tests re-execute
// from the test binary; it is a no-op in a normal test run.
func TestExecHelperProcess(t *testing.T) {
	if os.Getenv("GCX_EXEC_HELPER") != "1" {
		return
	}
	fmt.Fprintf(os.Stdout, `{"apiVersion":"client.authentication.k8s.io/v1","kind":"ExecCredential","status":{"token":%q}}`,
		os.Getenv("GCX_EXEC_HELPER_TOKEN"))
	os.Exit(0)
}

func execContext(t *testing.T, server, token string) *config.Context {
	t.Helper()
	return &config.Context{
		Name: "exec",
		Grafana: &config.GrafanaConfig{
			Server:     server,
			AuthMethod: "exec",
			OrgID:      3,
			Exec: &config.ExecConfig{
				Command:         os.Args[0],
				Args:            []string{"-test.run=^TestExecHelperProcess$", "--", t.Name()},
				InteractiveMode: "Never",
				Env: []config.ExecEnvVar{
					{Name: "GCX_EXEC_HELPER", Value: "1"},
					{Name: "GCX_EXEC_HELPER_TOKEN", Value: token},
				},
			},
		},
	}
}

func TestExecAuthAttachesBearerToken(t *testing.T) {
	var auth, org, agent atomic.Value
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth.Store(r.Header.Get("Authorization"))
		org.Store(r.Header.Get(orgIDHeader))
		agent.Store(r.Header.Get("User-Agent"))
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/health":
			_, _ = w.Write([]byte(`{"version":"12.1.0"}`))
		case "/api/user":
			_, _ = w.Write([]byte(`{"id":42}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)

	t.Run("GetVersion", func(t *testing.T) {
		parsed, _, err := GetVersion(t.Context(), execContext(t, server.URL, "minted-version"))
		require.NoError(t, err)
		require.Equal(t, "12.1.0", parsed.String())
		require.Equal(t, "Bearer minted-version", auth.Load())
		require.Equal(t, "3", org.Load())
		require.NotEmpty(t, agent.Load())
	})

	t.Run("SignedInUserID", func(t *testing.T) {
		id, err := SignedInUserID(t.Context(), execContext(t, server.URL, "minted-user"))
		require.NoError(t, err)
		require.EqualValues(t, 42, id)
		require.Equal(t, "Bearer minted-user", auth.Load())
	})
}

func TestExecAuthDoesNotLeakAcrossOrigins(t *testing.T) {
	var thirdPartyHits atomic.Int32
	var thirdPartyAuth atomic.Value
	thirdPartyAuth.Store("")
	thirdParty := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		thirdPartyHits.Add(1)
		thirdPartyAuth.Store(r.Header.Get("Authorization"))
		_, _ = w.Write([]byte(`{"version":"12.1.0","id":1}`))
	}))
	t.Cleanup(thirdParty.Close)

	var originMu sync.Mutex
	var originAuth []string
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		originMu.Lock()
		originAuth = append(originAuth, r.Header.Get("Authorization"))
		originMu.Unlock()
		http.Redirect(w, r, strings.TrimSuffix(thirdParty.URL, "/")+r.URL.Path, http.StatusFound) //nolint:gosec // test server redirecting to a fixed test URL
	}))
	t.Cleanup(origin.Close)

	_, _, err := GetVersion(t.Context(), execContext(t, origin.URL, "leaky-version"))
	require.ErrorContains(t, err, "refusing redirect")
	_, err = SignedInUserID(t.Context(), execContext(t, origin.URL, "leaky-user"))
	require.ErrorContains(t, err, "refusing redirect")

	originMu.Lock()
	require.Equal(t, []string{"Bearer leaky-version", "Bearer leaky-user"}, originAuth, "the origin must receive the minted token before redirecting")
	originMu.Unlock()
	require.Zero(t, thirdPartyHits.Load(), "cross-origin redirects must not be followed")
	require.Empty(t, thirdPartyAuth.Load())
}
