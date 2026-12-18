package flow_test

import (
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/datasources/onboard/flow"
)

func TestDecodeStrict(t *testing.T) {
	t.Parallel()
	type plan struct {
		Version int `json:"version"`
	}
	tests := map[string]struct {
		in      string
		wantErr string
	}{
		"known fields":  {in: `{"version":1}`},
		"unknown field": {in: `{"version":1,"extra":true}`, wantErr: "unknown field"},
		"not json":      {in: `nope`, wantErr: "reading plan"},
		"wrong type":    {in: `{"version":"x"}`, wantErr: "reading plan"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var p plan
			err := flow.DecodeStrict([]byte(tt.in), &p)
			if tt.wantErr == "" && err != nil {
				t.Fatal(err)
			}
			if tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Errorf("error = %v, want containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestShellQuote(t *testing.T) {
	t.Parallel()
	tests := map[string]string{
		"plain":       "'plain'",
		"with space":  "'with space'",
		"rg-(prod)":   "'rg-(prod)'",
		"it's":        `'it'\''s'`,
		"$(rm -rf /)": "'$(rm -rf /)'",
		"":            "''",
	}
	for in, want := range tests {
		if got := flow.ShellQuote(in); got != want {
			t.Errorf("ShellQuote(%q) = %q, want %q", in, got, want)
		}
	}
}
