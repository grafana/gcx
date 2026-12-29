package server_test

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/resources"
	"github.com/grafana/gcx/internal/server"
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

func TestServerProxyWithExecAuthStripsBrowserAuthorization(t *testing.T) {
	seen := make(chan string, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- r.Header.Get("Authorization")
	}))
	defer upstream.Close()

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr, ok := listener.Addr().(*net.TCPAddr)
	require.True(t, ok)
	port := addr.Port
	listener.Close()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	srv := server.New(server.Config{ListenAddr: "127.0.0.1", Port: port, NoColor: true}, &config.Context{
		Name: "test",
		Grafana: &config.GrafanaConfig{
			Server:     upstream.URL,
			StackID:    12345,
			AuthMethod: "exec",
			Exec: &config.ExecConfig{
				Command:         os.Args[0],
				Args:            []string{"-test.run=^TestExecHelperProcess$", "--", t.Name()},
				InteractiveMode: "Never",
				Env: []config.ExecEnvVar{
					{Name: "GCX_EXEC_HELPER", Value: "1"},
					{Name: "GCX_EXEC_HELPER_TOKEN", Value: "minted-proxy"},
				},
			},
		},
	}, resources.NewResources())
	done := make(chan error, 1)
	go func() { done <- srv.Start(ctx) }()
	defer func() {
		cancel()
		select {
		case err := <-done:
			require.NoError(t, err)
		case <-time.After(3 * time.Second):
			t.Error("shutdown timeout")
		}
	}()

	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	for range 100 {
		var resp *http.Response
		resp, err = http.Get(base + "/") //nolint:noctx // readiness probe
		if err == nil {
			resp.Body.Close()
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	require.NoError(t, err)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/ds/query", strings.NewReader(`{"queries":[]}`))
	require.NoError(t, err)
	req.Header.Set("Origin", base)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer browser-supplied")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	resp.Body.Close()

	select {
	case header := <-seen:
		assert.Equal(t, "Bearer minted-proxy", header)
	case <-time.After(2 * time.Second):
		t.Fatal("request was not forwarded to Grafana")
	}
}
