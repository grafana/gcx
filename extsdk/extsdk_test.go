package extsdk_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/grafana/gcx/extsdk"
)

func TestResultErr(t *testing.T) {
	tests := []struct {
		name   string
		result extsdk.Result
		want   string
	}{
		{name: "success", result: extsdk.Result{Stdout: []byte(`{}`)}},
		{name: "error document", result: extsdk.Result{ExitCode: 4, Stdout: []byte(`{"error":{"summary":"boom","details":"it broke"}}`), Stderr: []byte("ignored")}, want: "boom: it broke"},
		{name: "stderr", result: extsdk.Result{ExitCode: 2, Stderr: []byte("Error: bad flag\n")}, want: "bad flag"},
		{name: "multi-line stderr", result: extsdk.Result{ExitCode: 2, Stderr: []byte("Error: Invalid command usage\n│\n│ unknown flag\n")}, want: "Invalid command usage"},
		{name: "no output", result: extsdk.Result{ExitCode: 1}, want: "gcx exited with status 1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.result.Err()
			if tt.want == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			var exit *extsdk.ExitError
			if !errors.As(err, &exit) {
				t.Fatalf("want *ExitError, got %v", err)
			}
			if exit.Code != tt.result.ExitCode || exit.Message != tt.want {
				t.Fatalf("got code %d message %q, want %d %q", exit.Code, exit.Message, tt.result.ExitCode, tt.want)
			}
		})
	}
}

func TestResultDecodeJSON(t *testing.T) {
	var out struct{ Version string }
	if err := (&extsdk.Result{Stdout: []byte(`{"version":"1.2.3"}`)}).DecodeJSON(&out); err != nil || out.Version != "1.2.3" {
		t.Fatalf("got %+v, %v", out, err)
	}

	// A failed command's error document must not decode as a result.
	out.Version = ""
	failed := &extsdk.Result{ExitCode: 4, Stdout: []byte(`{"error":{"summary":"boom"}}`)}
	var exit *extsdk.ExitError
	if err := failed.DecodeJSON(&out); !errors.As(err, &exit) || exit.Message != "boom" {
		t.Fatalf("want *ExitError boom, got %v", err)
	}

	if err := (&extsdk.Result{Stdout: []byte("not json")}).DecodeJSON(&out); err == nil || !strings.Contains(err.Error(), "decode gcx JSON output") {
		t.Fatalf("want decode error, got %v", err)
	}
}
