package auth_test

import (
	"testing"

	"github.com/grafana/gcx/internal/auth"
	"github.com/stretchr/testify/assert"
)

// The `gcx login` cloud followup requests DefaultGCOMScopes directly, so this
// pins the full scope set gcx needs across all commands - not just stacks.
// Fleet Management is absent on purpose: it reaches its API through the
// collector app plugin proxy on the stack, so it needs no grafana.com scope.
func TestDefaultGCOMScopes(t *testing.T) {
	want := []string{
		"profile",
		"stacks:read", "stacks:write", "stacks:delete",
		"accesspolicies:read", "accesspolicies:write", "accesspolicies:delete",
		"metrics:write",
		"logs:write",
		"traces:write",
	}
	assert.Equal(t, want, auth.DefaultGCOMScopes())

	// Callers may mutate their copy (e.g. Cobra flag defaults); a fresh slice
	// must be returned each call.
	got := auth.DefaultGCOMScopes()
	got[0] = "mutated"
	assert.Equal(t, want, auth.DefaultGCOMScopes())
}
