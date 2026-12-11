package root_test

import (
	"testing"

	"github.com/grafana/gcx/cmd/gcx/root"
	"github.com/grafana/gcx/internal/datasources"
	"github.com/grafana/gcx/internal/providers"
	"github.com/grafana/gcx/internal/testutils"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRootPersistentPreRunRunsOncePerGroup guards #2003: the root command sets
// cobra.EnableTraverseRunHooks, so the root PersistentPreRun (terminal
// detection, agent mode, logging, --context threading) runs exactly once for
// every command, and group commands must not forward the root hook by hand —
// a leftover forward would run it twice, which this test catches as a count
// of 2.
//
// The probe leaf is synthetic, so every group runs with its real wiring and
// flags without needing credentials or network. "metrics" stands in for
// internal/signals.Command, shared by the metrics, logs, traces, and profiles
// groups. For "datasources" the probe sits under the first registered kind,
// where the removed forward lived.
func TestRootPersistentPreRunRunsOncePerGroup(t *testing.T) {
	// Isolate config discovery: the root and assistant hooks load config.
	testutils.SandboxConfigEnv(t)
	// Keep the root hook's PersistentPostRun from reaching the update
	// notifier (network) when tests run on a TTY.
	t.Setenv("GCX_NO_UPDATE_NOTIFIER", "1")

	rootCmd := root.NewCommandForTest("v0.0.0-test", providers.All())

	hookCalls := 0
	rootHook := rootCmd.PersistentPreRun
	rootCmd.PersistentPreRun = func(cmd *cobra.Command, args []string) {
		hookCalls++
		rootHook(cmd, args)
	}

	groups := []string{
		"datasources",          // cmd/gcx/datasources
		"resources",            // cmd/gcx/resources
		"setup",                // cmd/gcx/setup
		"agento11y",            // internal/providers/agento11y
		"alert",                // internal/providers/alert
		"appo11y",              // internal/providers/appo11y
		"assistant",            // internal/providers/assistant (PersistentPreRunE)
		"dashboards",           // internal/providers/dashboards
		"dbo11y",               // internal/providers/dbo11y
		"synthetic-monitoring", // internal/providers/synth
		"metrics",              // internal/signals (also logs, traces, profiles)
	}
	for _, group := range groups {
		t.Run(group, func(t *testing.T) {
			// The datasources forward sat on each per-kind subcommand, not on
			// the group, so its probe runs under the first registered kind.
			path := []string{group}
			if group == "datasources" {
				kinds := datasources.AllProviders()
				require.NotEmpty(t, kinds)
				path = append(path, kinds[0].Kind())
			}

			parent, _, err := rootCmd.Find(path)
			require.NoError(t, err)
			require.Equal(t, path[len(path)-1], parent.Name())

			parent.AddCommand(&cobra.Command{
				Use:   "hook-probe",
				Short: "Root PersistentPreRun probe",
				RunE:  func(*cobra.Command, []string) error { return nil },
			})

			rootCmd.SetArgs(append(path, "hook-probe"))
			before := hookCalls
			require.NoError(t, rootCmd.Execute())
			assert.Equal(t, 1, hookCalls-before, "root PersistentPreRun must run exactly once for %s", group)
		})
	}
}
