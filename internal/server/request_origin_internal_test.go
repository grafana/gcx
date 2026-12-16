package server

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/grafana/grafana-app-sdk/logging"
)

func TestRequestOrigin(t *testing.T) {
	tests := []struct {
		name, listen, host, origin, fetchSite string
		allowed                               bool
	}{
		{"same origin", "127.0.0.1", "127.0.0.1:8080", "http://127.0.0.1:8080", "", true},
		{"no origin", "127.0.0.1", "localhost:8080", "", "", true},
		{"external origin", "127.0.0.1", "127.0.0.1:8080", "https://external.invalid", "", false},
		{"other local port", "127.0.0.1", "127.0.0.1:8080", "http://127.0.0.1:9000", "", false},
		{"rebound host", "127.0.0.1", "external.invalid:8080", "http://external.invalid:8080", "", false},
		{"rebound host without origin", "127.0.0.1", "external.invalid:8080", "", "", false},
		{"configured hostname", "dev.local", "dev.local:8080", "http://dev.local:8080", "", true},
		{"wildcard IP", "0.0.0.0", "192.0.2.1:8080", "http://192.0.2.1:8080", "", true},
		{"wildcard rebound hostname", "0.0.0.0", "external.invalid:8080", "http://external.invalid:8080", "", false},
		{"bracketed IPv6 bind", "[2001:db8::1]", "[2001:db8::1]:8080", "http://[2001:db8::1]:8080", "", true},
		{"bracketed wildcard bind", "[::]", "[2001:db8::1]:8080", "http://[2001:db8::1]:8080", "", true},
		{"IPv6 default HTTP port", "[::1]", "[::1]", "http://[::1]", "", true},
		{"IPv6 nonloopback default HTTP port", "[2001:db8::1]", "[2001:db8::1]", "http://[2001:db8::1]", "", true},
		{"normalised IPv6 address", "[2001:0db8::1]", "[2001:db8::1]:8080", "http://[2001:db8::1]:8080", "", true},
		{"expanded IPv6 wildcard", "[0:0:0:0:0:0:0:0]", "[2001:db8::1]:8080", "http://[2001:db8::1]:8080", "", true},
		{"IPv6 loopback", "::1", "[::1]:8080", "http://[::1]:8080", "", true},
		{"null origin", "127.0.0.1", "localhost:8080", "null", "", false},
		{"wildcard localhost", "0.0.0.0", "localhost:8080", "http://localhost:8080", "", true},
		{"cross-site fetch without origin", "127.0.0.1", "127.0.0.1:8080", "", "cross-site", false},
		{"same-site fetch without origin", "127.0.0.1", "127.0.0.1:8080", "", "same-site", false},
		{"same-origin fetch", "127.0.0.1", "127.0.0.1:8080", "", "same-origin", true},
		{"user-initiated navigation", "127.0.0.1", "127.0.0.1:8080", "", "none", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			called := false
			handler := checkRequestOrigin(tt.listen, &logging.NoOpLogger{})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true; w.WriteHeader(http.StatusNoContent) }))
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+tt.host+"/api/ds/query", nil)
			req.Header.Set("Content-Type", "text/plain")
			if tt.origin != "" {
				req.Header.Set("Origin", tt.origin)
			}
			if tt.fetchSite != "" {
				req.Header.Set("Sec-Fetch-Site", tt.fetchSite)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if called != tt.allowed {
				t.Fatalf("forwarded = %v, want %v, response %d", called, tt.allowed, rec.Code)
			}
			if got := rec.Header().Get("Content-Security-Policy"); tt.allowed && got != "frame-ancestors 'self'" {
				t.Fatalf("Content-Security-Policy = %q", got)
			}
		})
	}
}

func TestRequestOriginPreviewNavigation(t *testing.T) {
	tests := []struct {
		name, site, mode, dest, path string
		allowed                      bool
	}{
		{"link to root", "cross-site", "navigate", "document", "/", true},
		{"link to preview page", "same-site", "navigate", "document", "/gcx/dashboard.grafana.app/v1/Dashboard/x", true},
		{"link to proxied route", "cross-site", "navigate", "document", "/d/uid/slug", false},
		{"link to preview page with a query", "cross-site", "navigate", "document", "/gcx/dashboard.grafana.app/v1/Dashboard/x?var-ds=other", false},
		{"framed preview page", "cross-site", "navigate", "iframe", "/gcx/dashboard.grafana.app/v1/Dashboard/x", false},
		{"subresource", "cross-site", "no-cors", "script", "/gcx/assets/app.js", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			called := false
			handler := checkRequestOrigin("127.0.0.1", &logging.NoOpLogger{})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true; w.WriteHeader(http.StatusNoContent) }))
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://127.0.0.1:8080"+tt.path, nil)
			req.Header.Set("Sec-Fetch-Site", tt.site)
			req.Header.Set("Sec-Fetch-Mode", tt.mode)
			req.Header.Set("Sec-Fetch-Dest", tt.dest)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if called != tt.allowed {
				t.Fatalf("forwarded = %v, want %v, response %d", called, tt.allowed, rec.Code)
			}
		})
	}
}
