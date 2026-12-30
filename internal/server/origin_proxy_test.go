package server_test

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/resources"
	"github.com/grafana/gcx/internal/server"
)

func TestServerRejectsCrossOriginCredentialedProxy(t *testing.T) {
	seen := make(chan string, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr, ok := listener.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatalf("unexpected listener address type %T", listener.Addr())
	}
	port := addr.Port
	listener.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	gctx := &config.Context{Name: "test", Grafana: &config.GrafanaConfig{Server: upstream.URL, AuthMethod: "token", APIToken: "dummy-stack-token", StackID: 12345}}
	restCfg, err := gctx.ToRESTConfig(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	srv, err := server.New(server.Config{ListenAddr: "127.0.0.1", Port: port, NoColor: true}, gctx, resources.NewResources(), restCfg)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- srv.Start(ctx) }()
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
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
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name, method, path string
		headers            map[string]string
		forwarded          bool
	}{
		{"cross-origin text/plain POST", http.MethodPost, "/api/ds/query", map[string]string{"Origin": "https://external.invalid", "Content-Type": "text/plain"}, false},
		{"cross-site GET without Origin", http.MethodGet, "/api/datasources/proxy/1/x", map[string]string{"Sec-Fetch-Site": "cross-site"}, false},
		{"same-origin POST", http.MethodPost, "/api/ds/query", map[string]string{"Origin": base, "Content-Type": "application/json"}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, err := http.NewRequestWithContext(ctx, tt.method, base+tt.path, strings.NewReader(`{"queries":[]}`))
			if err != nil {
				t.Fatal(err)
			}
			for k, v := range tt.headers {
				req.Header.Set(k, v)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			select {
			case header := <-seen:
				if !tt.forwarded {
					t.Fatalf("request reached upstream with Authorization %q", header)
				}
				if header != "Bearer dummy-stack-token" {
					t.Fatalf("upstream Authorization = %q", header)
				}
			case <-time.After(100 * time.Millisecond):
				if tt.forwarded {
					t.Fatalf("request not forwarded, response %d", resp.StatusCode)
				}
				if resp.StatusCode != http.StatusForbidden {
					t.Fatalf("unexpected response %d", resp.StatusCode)
				}
			}
		})
	}
}
