package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRequestOrigin(t *testing.T) {
	tests := []struct {
		name, listen, host, origin string
		allowed                    bool
	}{
		{"same origin", "127.0.0.1", "127.0.0.1:8080", "http://127.0.0.1:8080", true},
		{"no origin", "127.0.0.1", "localhost:8080", "", true},
		{"external origin", "127.0.0.1", "127.0.0.1:8080", "https://external.invalid", false},
		{"other local port", "127.0.0.1", "127.0.0.1:8080", "http://127.0.0.1:9000", false},
		{"rebound host", "127.0.0.1", "external.invalid:8080", "http://external.invalid:8080", false},
		{"rebound host without origin", "127.0.0.1", "external.invalid:8080", "", false},
		{"configured hostname", "dev.local", "dev.local:8080", "http://dev.local:8080", true},
		{"wildcard IP", "0.0.0.0", "192.0.2.1:8080", "http://192.0.2.1:8080", true},
		{"wildcard rebound hostname", "0.0.0.0", "external.invalid:8080", "http://external.invalid:8080", false},
		{"bracketed IPv6 bind", "[2001:db8::1]", "[2001:db8::1]:8080", "http://[2001:db8::1]:8080", true},
		{"bracketed wildcard bind", "[::]", "[2001:db8::1]:8080", "http://[2001:db8::1]:8080", true},
		{"IPv6 default HTTP port", "[::1]", "[::1]", "http://[::1]", true},
		{"IPv6 nonloopback default HTTP port", "[2001:db8::1]", "[2001:db8::1]", "http://[2001:db8::1]", true},
		{"normalised IPv6 address", "[2001:0db8::1]", "[2001:db8::1]:8080", "http://[2001:db8::1]:8080", true},
		{"expanded IPv6 wildcard", "[0:0:0:0:0:0:0:0]", "[2001:db8::1]:8080", "http://[2001:db8::1]:8080", true},
		{"IPv6 loopback", "::1", "[::1]:8080", "http://[::1]:8080", true},
		{"null origin", "127.0.0.1", "localhost:8080", "null", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			called := false
			handler := checkRequestOrigin(tt.listen)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true; w.WriteHeader(http.StatusNoContent) }))
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+tt.host+"/api/ds/query", nil)
			req.Header.Set("Content-Type", "text/plain")
			if tt.origin != "" {
				req.Header.Set("Origin", tt.origin)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if called != tt.allowed {
				t.Fatalf("forwarded = %v, want %v, response %d", called, tt.allowed, rec.Code)
			}
		})
	}
}
