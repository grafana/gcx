package agento11yhttp

import (
	"fmt"

	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/spf13/cobra"
)

// ValidateLimit rejects a negative --limit with a usage error (exit code 2).
// Zero is accepted; list commands document it as "no limit" or "backend
// default". Call it before building a client so a bad flag never reaches the
// API.
func ValidateLimit[T ~int | ~int64](cmd *cobra.Command, limit T) error {
	if limit < 0 {
		return gcxerrors.NewCommandUsageError(cmd, fmt.Sprintf("invalid --limit %d: must be 0 or greater", limit), nil)
	}
	return nil
}
