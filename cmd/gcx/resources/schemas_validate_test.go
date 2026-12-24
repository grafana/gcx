package resources //nolint:testpackage // runs the real list-types command

import (
	"io"
	"path/filepath"
	"testing"

	cmdconfig "github.com/grafana/gcx/cmd/gcx/config"
	"github.com/stretchr/testify/require"
)

// list-types must validate its output flags before loading config, or --jq and
// --json are silently ignored.
func TestListTypes_ValidatesOutputFlags(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"invalid jq", []string{"--jq", "["}, "invalid --jq expression"},
		{"jq with yaml", []string{"--jq", ".", "-o", "yaml"}, "--jq requires JSON output"},
		{"jq with json fields", []string{"--jq", ".", "--json", "kind"}, "--jq and --json cannot be used together"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("GCX_AGENT_MODE", "false")
			cmd := listTypesCmd(&cmdconfig.Options{ConfigFile: filepath.Join(t.TempDir(), "missing.yaml")})
			cmd.SetArgs(tt.args)
			cmd.SetOut(io.Discard)
			cmd.SetErr(io.Discard)

			err := cmd.Execute()

			require.ErrorContains(t, err, tt.want)
		})
	}
}
