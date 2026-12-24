package datasources

import (
	"errors"
	"testing"

	"github.com/grafana/gcx/internal/gcxerrors"
)

func TestMissingFilenameIsUsageError(t *testing.T) {
	tests := map[string]func() error{
		"create": func() error { return (&createOpts{}).Validate() },
		"update": func() error { return (&updateOpts{}).Validate() },
	}
	for name, validate := range tests {
		t.Run(name, func(t *testing.T) {
			err := validate()
			if !isUsageError(err) {
				t.Fatalf("expected a usage error (exit 2), got %T: %v", err, err)
			}
		})
	}
}

func isUsageError(err error) bool {
	_, ok := errors.AsType[*gcxerrors.UsageError](err)
	return ok
}
