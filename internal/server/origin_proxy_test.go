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
	srv := server.New(server.Config{ListenAddr: "127.0.0.1", Port: port, NoColor: true}, &config.Context{Name: "audit", Grafana: &config.GrafanaConfig{Server: upstream.URL, AuthMethod: "token", APIToken: "dummy-stack-token", StackID: 12345}}, resources.NewResources())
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
	var resp *http.Response
	for range 100 {
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("http://127.0.0.1:%d/api/ds/query", port), strings.NewReader(`{"queries":[]}`))
		req.Header.Set("Origin", "https://external.invalid")
		req.Header.Set("Content-Type", "text/plain")
		resp, err = http.DefaultClient.Do(req)
		if err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("unexpected response %d", resp.StatusCode)
	}
	select {
	case header := <-seen:
		t.Fatalf("cross-origin request reached upstream with Authorization %q", header)
	default:
	}

	t.Log("cross-origin text/plain POST rejected before credentialed upstream")
}
