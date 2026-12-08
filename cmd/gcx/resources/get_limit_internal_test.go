package resources

import (
	"errors"
	"testing"

	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/spf13/pflag"
)

func TestGetValidateNegativeLimitIsUsageError(t *testing.T) {
	opts := &getOpts{}
	opts.setup(pflag.NewFlagSet("get", pflag.ContinueOnError))
	opts.Limit = -1

	err := opts.Validate()
	if !isUsageError(err) {
		t.Fatalf("expected a usage error (exit 2), got %T: %v", err, err)
	}
}

func isUsageError(err error) bool {
	_, ok := errors.AsType[*gcxerrors.UsageError](err)
	return ok
}
