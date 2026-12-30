package flow_test

import (
	"testing"

	"github.com/grafana/gcx/internal/datasources/onboard/flow"
)

func TestHealthy(t *testing.T) {
	t.Parallel()
	tests := map[string]bool{"OK": true, "ok": true, "Ok": true, "ERROR": false, "": false, "okay": false}
	for status, want := range tests {
		if got := flow.Healthy(status); got != want {
			t.Errorf("Healthy(%q) = %v, want %v", status, got, want)
		}
	}
}
