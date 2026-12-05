package config_test

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	authlib "github.com/grafana/authlib/types"
	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/httputils"
	"github.com/grafana/gcx/internal/logs"
	"github.com/grafana/gcx/internal/retry"
	"github.com/grafana/grafana-app-sdk/logging"
)

func TestNewNamespacedRESTConfig_PropagatesTLSConfig(t *testing.T) {
	bootdataServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer bootdataServer.Close()

	certData := []byte("cert-pem-data")
	keyData := []byte("key-pem-data")
	caData := []byte("ca-pem-data")

	ctx := config.Context{
		Grafana: &config.GrafanaConfig{
			Server:  bootdataServer.URL,
			StackID: 1,
			TLS: &config.TLS{
				CertData:   certData,
				KeyData:    keyData,
				CAData:     caData,
				Insecure:   true,
				ServerName: "custom-sni.example.com",
				NextProtos: []string{"http/1.1"},
			},
		},
	}

	restCfg, err := config.NewNamespacedRESTConfig(t.Context(), ctx)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	tls := restCfg.TLSClientConfig
	if string(tls.CertData) != string(certData) {
		t.Fatalf("CertData not propagated: got %q", tls.CertData)
	}
	if string(tls.KeyData) != string(keyData) {
		t.Fatalf("KeyData not propagated: got %q", tls.KeyData)
	}
	if string(tls.CAData) != string(caData) {
		t.Fatalf("CAData not propagated: got %q", tls.CAData)
	}
	if !tls.Insecure {
		t.Fatal("Insecure not propagated")
	}
	if tls.ServerName != "custom-sni.example.com" {
		t.Fatalf("ServerName not propagated: got %q", tls.ServerName)
	}
	if len(tls.NextProtos) != 1 || tls.NextProtos[0] != "http/1.1" {
		t.Fatalf("NextProtos not propagated: got %v", tls.NextProtos)
	}
}

func TestNewNamespacedRESTConfig_NilTLSLeavesDefaults(t *testing.T) {
	bootdataServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer bootdataServer.Close()

	ctx := config.Context{
		Grafana: &config.GrafanaConfig{
			Server:  bootdataServer.URL,
			StackID: 1,
		},
	}

	restCfg, err := config.NewNamespacedRESTConfig(t.Context(), ctx)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	tls := restCfg.TLSClientConfig
	if len(tls.CertData) != 0 || len(tls.KeyData) != 0 || len(tls.CAData) != 0 {
		t.Fatal("expected empty TLS data when no TLS config is set")
	}
	if tls.Insecure {
		t.Fatal("expected Insecure to be false by default")
	}
}

func TestNewNamespacedRESTConfig_ConfiguredStackIDSkipsBootdata(t *testing.T) {
	var hits int
	bootdataServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits++
		_ = json.NewEncoder(w).Encode(map[string]any{
			"settings": map[string]any{
				"namespace": "stacks-98765",
			},
		})
	}))
	defer bootdataServer.Close()

	ctx := config.Context{
		Grafana: &config.GrafanaConfig{
			Server:  bootdataServer.URL + "/grafana",
			StackID: 12345,
		},
	}

	restCfg, _ := config.NewNamespacedRESTConfig(t.Context(), ctx)

	// A configured StackID is authoritative: no /bootdata round-trip is made and
	// the namespace reflects the configured stack, not the server's response.
	if hits != 0 {
		t.Fatalf("expected no bootdata requests, got %d", hits)
	}
	if got, want := restCfg.Namespace, authlib.CloudNamespaceFormatter(12345); got != want {
		t.Fatalf("expected namespace %s, got %s", want, got)
	}
}

// The payload dump must be the innermost layer of the chain that WrapTransport
// builds, so it shows every header an outer layer adds. auth.RefreshTransport
// adds the OAuth bearer token, so its presence in the dump proves the order.
func TestNewNamespacedRESTConfig_PayloadDumpIsInnermost(t *testing.T) {
	const reqBody = `{"name":"primary-rotation"}`
	const respBody = `{"id":"S123"}`

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(respBody))
	}))
	defer server.Close()

	var logged bytes.Buffer
	level := new(slog.LevelVar)
	level.Set(slog.LevelDebug)
	logger := logging.NewSLogLogger(logs.NewHandler(&logged, &logs.Options{Level: level}))
	ctx := httputils.WithPayloadLogging(logging.Context(t.Context(), logger), true)

	restCfg, err := config.NewNamespacedRESTConfig(ctx, config.Context{
		Grafana: &config.GrafanaConfig{
			Server:              server.URL,
			ProxyEndpoint:       server.URL,
			OAuthToken:          "gat_test",
			OAuthRefreshToken:   "gar_test",
			OAuthTokenExpiresAt: time.Now().Add(2 * time.Hour).Format(time.RFC3339),
			StackID:             12345,
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if restCfg.WrapTransport == nil {
		t.Fatal("expected WrapTransport to be set")
	}

	client := &http.Client{Transport: restCfg.WrapTransport(http.DefaultTransport)}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/test", strings.NewReader(reqBody))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	defer resp.Body.Close()
	if _, err := io.ReadAll(resp.Body); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	want := []string{
		"http request dump",
		reqBody,
		"Authorization: Bearer gat_test",
		httputils.CallerIDHeader + ": " + httputils.CallerIDValue,
		"http response dump",
		respBody,
	}
	for _, w := range want {
		if !strings.Contains(logged.String(), w) {
			t.Errorf("log is missing %q\ngot:\n%s", w, logged.String())
		}
	}
}

func TestNamespacedRESTConfig_StackID(t *testing.T) {
	cases := []struct {
		namespace string
		want      int64
	}{
		{"stacks-12345", 12345},
		{"org-5", 0},   // on-prem org namespace: not a stack
		{"default", 0}, // org-1
		{"", 0},        // unresolved
		{"garbage", 0},
	}
	for _, tc := range cases {
		rc := config.NamespacedRESTConfig{Namespace: tc.namespace}
		if got := rc.StackID(); got != tc.want {
			t.Errorf("StackID() for namespace %q = %d, want %d", tc.namespace, got, tc.want)
		}
	}
}

func TestNewNamespacedRESTConfig_DiscoversAndCachesStackID(t *testing.T) {
	var hits int
	whoamiServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if r.URL.Path != "/apis/iam.grafana.app/v0alpha1/whoami" {
			t.Errorf("unexpected discovery request: %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		if got := r.Header.Get("Authorization"); got != "Bearer test-token" {
			t.Errorf("whoami must carry the configured token, got %q", got)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"namespace": "stacks-77777"})
	}))
	defer whoamiServer.Close()

	// No StackID/OrgID configured: the stack ID is discovered via whoami.
	ctx := config.Context{
		Grafana: &config.GrafanaConfig{Server: whoamiServer.URL, APIToken: "test-token"},
	}

	for i := range 2 {
		restCfg, _ := config.NewNamespacedRESTConfig(t.Context(), ctx)
		if got, want := restCfg.Namespace, authlib.CloudNamespaceFormatter(77777); got != want {
			t.Fatalf("call %d: expected namespace %s, got %s", i, want, got)
		}
	}

	// The second build reuses the cached discovery instead of hitting the server.
	if hits != 1 {
		t.Fatalf("expected exactly 1 bootdata request (cached thereafter), got %d", hits)
	}
}

func TestNewNamespacedRESTConfig_FallsBackOnBootdataError(t *testing.T) {
	bootdataServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer bootdataServer.Close()

	ctx := config.Context{
		Grafana: &config.GrafanaConfig{
			Server:  bootdataServer.URL,
			StackID: 555,
		},
	}

	restCfg, _ := config.NewNamespacedRESTConfig(t.Context(), ctx)

	if got, want := restCfg.Namespace, authlib.CloudNamespaceFormatter(555); got != want {
		t.Fatalf("expected namespace %s, got %s", want, got)
	}
}

func TestNewNamespacedRESTConfig_FallsBackWhenBootdataNotStack(t *testing.T) {
	bootdataServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"settings": map[string]any{
				"namespace": "grafana",
			},
		})
	}))
	defer bootdataServer.Close()

	ctx := config.Context{
		Grafana: &config.GrafanaConfig{
			Server:  bootdataServer.URL,
			StackID: 42,
		},
	}

	restCfg, _ := config.NewNamespacedRESTConfig(t.Context(), ctx)

	if got, want := restCfg.Namespace, authlib.CloudNamespaceFormatter(42); got != want {
		t.Fatalf("expected namespace %s, got %s", want, got)
	}
}

func TestNewNamespacedRESTConfig_TrimsTrailingSlash(t *testing.T) {
	bootdataServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer bootdataServer.Close()

	ctx := config.Context{
		Grafana: &config.GrafanaConfig{
			Server:  bootdataServer.URL + "/",
			StackID: 1,
		},
	}

	restCfg, _ := config.NewNamespacedRESTConfig(t.Context(), ctx)

	if restCfg.Host != bootdataServer.URL {
		t.Fatalf("expected trailing slash to be trimmed: got %q, want %q", restCfg.Host, bootdataServer.URL)
	}
}

func TestNewNamespacedRESTConfig_OAuthProxyTrimsTrailingSlash(t *testing.T) {
	ctx := config.Context{
		Grafana: &config.GrafanaConfig{
			Server:        "https://mystack.grafana.net",
			ProxyEndpoint: "https://mystack.grafana.net/a/grafana-assistant-app/",
			OAuthToken:    "gat_test-token",
			StackID:       123,
		},
	}

	restCfg, _ := config.NewNamespacedRESTConfig(t.Context(), ctx)

	expectedHost := "https://mystack.grafana.net/a/grafana-assistant-app/api/cli/v1/proxy"
	if restCfg.Host != expectedHost {
		t.Fatalf("expected Host %q, got %q", expectedHost, restCfg.Host)
	}
}

func TestNamespacedRESTConfig_IsOAuthProxy(t *testing.T) {
	t.Run("true when OAuth configured", func(t *testing.T) {
		ctx := config.Context{
			Grafana: &config.GrafanaConfig{
				Server:        "https://mystack.grafana.net",
				ProxyEndpoint: "https://mystack.grafana.net/a/grafana-assistant-app",
				OAuthToken:    "gat_test-token",
				StackID:       123,
			},
		}
		restCfg, _ := config.NewNamespacedRESTConfig(t.Context(), ctx)
		if !restCfg.IsOAuthProxy() {
			t.Fatal("expected IsOAuthProxy() to return true for OAuth config")
		}
	})

	t.Run("false when token auth", func(t *testing.T) {
		ctx := config.Context{
			Grafana: &config.GrafanaConfig{
				Server:   "https://mystack.grafana.net",
				APIToken: "glsa_test-token",
				StackID:  123,
			},
		}
		restCfg, _ := config.NewNamespacedRESTConfig(t.Context(), ctx)
		if restCfg.IsOAuthProxy() {
			t.Fatal("expected IsOAuthProxy() to return false for token auth config")
		}
	})
}

func TestNewNamespacedRESTConfig_OAuthProxySetsHost(t *testing.T) {
	ctx := config.Context{
		Grafana: &config.GrafanaConfig{
			Server:        "https://mystack.grafana.net",
			ProxyEndpoint: "https://mystack.grafana.net/a/grafana-assistant-app",
			OAuthToken:    "gat_test-token",
			StackID:       123,
		},
	}

	restCfg, _ := config.NewNamespacedRESTConfig(t.Context(), ctx)

	expectedHost := "https://mystack.grafana.net/a/grafana-assistant-app/api/cli/v1/proxy"
	if restCfg.Host != expectedHost {
		t.Fatalf("expected Host %q, got %q", expectedHost, restCfg.Host)
	}
}

func TestNamespacedRESTConfig_SetOnRefresh(t *testing.T) {
	refreshServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/cli/v1/auth/refresh" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"token":              "gat_new",
					"expires_at":         time.Now().Add(1 * time.Hour).Format(time.RFC3339),
					"refresh_token":      "gar_new",
					"refresh_expires_at": time.Now().Add(24 * time.Hour).Format(time.RFC3339),
				},
			})
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer refreshServer.Close()

	ctx := config.Context{
		Grafana: &config.GrafanaConfig{
			Server:              refreshServer.URL,
			ProxyEndpoint:       refreshServer.URL,
			OAuthToken:          "gat_expiring",
			OAuthRefreshToken:   "gar_old",
			OAuthTokenExpiresAt: time.Now().Add(1 * time.Minute).Format(time.RFC3339),
			StackID:             123,
		},
	}

	restCfg, _ := config.NewNamespacedRESTConfig(t.Context(), ctx)

	var callbackCalled bool
	restCfg.SetOnRefresh(func(previousRefreshToken, token, refreshToken, expiresAt, refreshExpiresAt string) error {
		if previousRefreshToken != "gar_old" {
			t.Fatalf("expected previous refresh token %q, got %q", "gar_old", previousRefreshToken)
		}
		callbackCalled = true
		return nil
	})

	// Make a request to trigger the refresh.
	if restCfg.WrapTransport == nil {
		t.Fatal("expected WrapTransport to be set for OAuth proxy mode")
	}
	rt := restCfg.WrapTransport(http.DefaultTransport)
	callerRT, ok := rt.(*httputils.CallerIDTransport)
	if !ok {
		t.Fatalf("expected outermost transport to be *httputils.CallerIDTransport, got %T", rt)
	}
	retryRT, ok := callerRT.Base.(*retry.Transport)
	if !ok {
		t.Fatalf("expected CallerIDTransport.Base to be *retry.Transport, got %T", callerRT.Base)
	}
	if _, ok := retryRT.Base.(*httputils.LoggingRoundTripper); !ok {
		t.Fatalf("expected retry.Transport.Base to be *httputils.LoggingRoundTripper, got %T", retryRT.Base)
	}

	client := &http.Client{Transport: rt}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, refreshServer.URL+"/test", nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	defer resp.Body.Close()

	if !callbackCalled {
		t.Fatal("expected OnRefresh callback to be called after token refresh")
	}
}

// Configured headers must be present on the outgoing request.
func TestNewNamespacedRESTConfig_CustomHeadersSent(t *testing.T) {
	const tenant = "acme"
	const token = "secret-token"
	var mu sync.Mutex
	var got map[string]string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = map[string]string{
			"X-Tenant":     r.Header.Get("X-Tenant"),
			"X-Auth-Token": r.Header.Get("X-Auth-Token"),
		}
		mu.Unlock()
	}))
	defer server.Close()

	restCfg, err := config.NewNamespacedRESTConfig(t.Context(), config.Context{
		Grafana: &config.GrafanaConfig{
			Server:   server.URL,
			StackID:  99999,
			APIToken: "glsa_test",
			Headers:  map[string]string{"X-Tenant": tenant, "X-Auth-Token": token},
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	client := &http.Client{Transport: restCfg.WrapTransport(http.DefaultTransport)}
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/test", nil)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	defer resp.Body.Close()

	mu.Lock()
	defer mu.Unlock()
	if got["X-Tenant"] != tenant || got["X-Auth-Token"] != token {
		t.Fatalf("expected custom headers on the request, got %#v", got)
	}
}

// A stack with no configured headers must not gain any custom header on the
// wire — no regression for existing configs.
func TestNewNamespacedRESTConfig_NoHeadersAddsNothing(t *testing.T) {
	var got string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("X-Tenant")
	}))
	defer server.Close()

	restCfg, err := config.NewNamespacedRESTConfig(t.Context(), config.Context{
		Grafana: &config.GrafanaConfig{
			Server:   server.URL,
			StackID:  99999,
			APIToken: "glsa_test",
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	client := &http.Client{Transport: restCfg.WrapTransport(http.DefaultTransport)}
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/test", nil)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	defer resp.Body.Close()

	if got != "" {
		t.Fatalf("expected no X-Tenant header without configured headers, got %q", got)
	}
}

// The custom header must be added outside the payload dump layer so a debug
// dump shows it on the wire, alongside the caller-id header.
func TestNewNamespacedRESTConfig_PayloadDumpShowsCustomHeaders(t *testing.T) {
	const tenant = "acme"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	var logged bytes.Buffer
	level := new(slog.LevelVar)
	level.Set(slog.LevelDebug)
	logger := logging.NewSLogLogger(logs.NewHandler(&logged, &logs.Options{Level: level}))
	ctx := httputils.WithPayloadLogging(logging.Context(t.Context(), logger), true)

	restCfg, err := config.NewNamespacedRESTConfig(ctx, config.Context{
		Grafana: &config.GrafanaConfig{
			Server:   server.URL,
			StackID:  12345,
			APIToken: "glsa_test",
			Headers:  map[string]string{"X-Tenant": tenant},
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	client := &http.Client{Transport: restCfg.WrapTransport(http.DefaultTransport)}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/test", nil)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	defer resp.Body.Close()

	want := "X-Tenant: " + tenant
	if !strings.Contains(logged.String(), want) {
		t.Errorf("payload dump is missing %q\ngot:\n%s", want, logged.String())
	}
}

// Headers are per-stack auth to a specific Grafana server and must never leak
// to unrelated hosts: rest.HTTPClientFor applies WrapTransport to every URL
// (e.g. Cloud product endpoints reachable through the same rest.Config).
func TestNewNamespacedRESTConfig_CustomHeadersNotSentToOtherHosts(t *testing.T) {
	var got string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("X-Tenant")
	}))
	defer other.Close()

	grafana := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer grafana.Close()

	restCfg, err := config.NewNamespacedRESTConfig(t.Context(), config.Context{
		Grafana: &config.GrafanaConfig{
			Server:   grafana.URL,
			StackID:  99999,
			APIToken: "glsa_test",
			Headers:  map[string]string{"X-Tenant": "acme"},
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	client := &http.Client{Transport: restCfg.WrapTransport(http.DefaultTransport)}
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, other.URL+"/external", nil)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	resp.Body.Close()

	if got != "" {
		t.Fatalf("custom header leaked to a non-Grafana host, got %q", got)
	}
}

// The OAuth proxy refresh POST is constructed inside auth.RefreshTransport and
// sent through its base chain, so configured headers must be applied inside
// that chain or a gateway that requires the header rejects the refresh.
func TestNewNamespacedRESTConfig_OAuthRefreshSendsCustomHeaders(t *testing.T) {
	const tenant = "acme"
	var mu sync.Mutex
	var refreshHeader string

	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/auth/refresh") {
			mu.Lock()
			refreshHeader = r.Header.Get("X-Tenant")
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"token":              "gat_new",
					"expires_at":         "2099-01-01T00:00:00Z",
					"refresh_token":      "gar_new",
					"refresh_expires_at": "2099-02-01T00:00:00Z",
				},
			})
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer proxy.Close()

	restCfg, err := config.NewNamespacedRESTConfig(t.Context(), config.Context{
		Grafana: &config.GrafanaConfig{
			Server:              proxy.URL,
			ProxyEndpoint:       proxy.URL,
			StackID:             1,
			OAuthToken:          "gat_expired",
			OAuthRefreshToken:   "gar_expired",
			OAuthTokenExpiresAt: time.Now().Add(-time.Minute).Format(time.RFC3339),
			Headers:             map[string]string{"X-Tenant": tenant},
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	client := &http.Client{Transport: restCfg.WrapTransport(http.DefaultTransport)}
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, proxy.URL+"/resource", nil)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	resp.Body.Close()

	mu.Lock()
	defer mu.Unlock()
	if refreshHeader != tenant {
		t.Fatalf("OAuth refresh request missing custom header, got %q", refreshHeader)
	}
}

// In OAuth proxy mode every request is routed through the exchange-chosen
// proxy endpoint, never directly to the server. Configured headers are a
// credential for the server's gateway, so a proxy sharing the server authority
// (in front of the same gateway) still receives them, but a proxy on a
// different authority — a separate backend the exchange named, not the
// configured gateway — must not.
func TestNewNamespacedRESTConfig_OAuthProxyHeaderScoping(t *testing.T) {
	const tenant = "acme"

	t.Run("proxy on the server authority receives the headers", func(t *testing.T) {
		var mu sync.Mutex
		var got string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			got = r.Header.Get("X-Tenant")
			w.WriteHeader(http.StatusOK)
		}))
		defer server.Close()

		restCfg, err := config.NewNamespacedRESTConfig(t.Context(), config.Context{
			Grafana: &config.GrafanaConfig{
				Server:              server.URL,
				ProxyEndpoint:       server.URL,
				StackID:             1,
				OAuthToken:          "gat_test",
				OAuthRefreshToken:   "gar_test",
				OAuthTokenExpiresAt: time.Now().Add(2 * time.Hour).Format(time.RFC3339),
				Headers:             map[string]string{"X-Tenant": tenant},
			},
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		client := &http.Client{Transport: restCfg.WrapTransport(http.DefaultTransport)}
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/resource", nil)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		resp.Body.Close()

		mu.Lock()
		defer mu.Unlock()
		if got != tenant {
			t.Fatalf("same-authority OAuth proxy missing custom header, got %q", got)
		}
	})

	t.Run("proxy on a different authority never receives them", func(t *testing.T) {
		var mu sync.Mutex
		var got string
		proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			got = r.Header.Get("X-Tenant")
			w.WriteHeader(http.StatusOK)
		}))
		defer proxy.Close()
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
		defer server.Close()

		restCfg, err := config.NewNamespacedRESTConfig(t.Context(), config.Context{
			Grafana: &config.GrafanaConfig{
				Server:              server.URL,
				ProxyEndpoint:       proxy.URL,
				StackID:             1,
				OAuthToken:          "gat_test",
				OAuthRefreshToken:   "gar_test",
				OAuthTokenExpiresAt: time.Now().Add(2 * time.Hour).Format(time.RFC3339),
				Headers:             map[string]string{"X-Tenant": tenant},
			},
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		client := &http.Client{Transport: restCfg.WrapTransport(http.DefaultTransport)}
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, proxy.URL+"/resource", nil)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		resp.Body.Close()

		mu.Lock()
		defer mu.Unlock()
		if got != "" {
			t.Fatalf("different-authority OAuth proxy received custom header %q", got)
		}
	})
}

// The /bootdata stack-ID discovery request must also carry configured headers:
// with a gateway in front of Grafana, discovery fails without them.
func TestNewNamespacedRESTConfig_DiscoverySendsCustomHeaders(t *testing.T) {
	const tenant = "acme"
	var mu sync.Mutex
	var bootdataHeader string

	bootdata := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/bootdata") {
			mu.Lock()
			bootdataHeader = r.Header.Get("X-Tenant")
			mu.Unlock()
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"settings": map[string]any{
				"namespace": "stacks-12345",
			},
		})
	}))
	defer bootdata.Close()

	// No StackID configured: forces /bootdata discovery inside
	// NewNamespacedRESTConfig via resolveNamespace.
	restCfg, err := config.NewNamespacedRESTConfig(t.Context(), config.Context{
		Grafana: &config.GrafanaConfig{
			Server:   bootdata.URL,
			APIToken: "glsa_test",
			Headers:  map[string]string{"X-Tenant": tenant},
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if restCfg.Namespace != "stacks-12345" {
		t.Fatalf("expected namespace stacks-12345, got %q", restCfg.Namespace)
	}

	mu.Lock()
	defer mu.Unlock()
	if bootdataHeader != tenant {
		t.Fatalf("/bootdata discovery request missing custom header, got %q", bootdataHeader)
	}
}
