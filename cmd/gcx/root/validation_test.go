package root_test

import (
	"strings"
	"testing"

	"github.com/grafana/gcx/cmd/gcx/fail"
	"github.com/grafana/gcx/cmd/gcx/root"
	"github.com/grafana/gcx/internal/agent"
	"github.com/grafana/gcx/internal/gcxerrors"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/providers"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newAgentsTestRoot(t *testing.T) *cobra.Command {
	t.Helper()

	showCmd := &cobra.Command{
		Use:         "show",
		Short:       "Show agents.",
		Annotations: map[string]string{agent.AnnotationLLMHint: "Use to inspect a single agent."},
		RunE:        func(_ *cobra.Command, _ []string) error { return nil },
	}
	versionsCmd := &cobra.Command{
		Use:     "versions",
		Aliases: []string{"revisions"},
		Short:   "List versions.",
		RunE:    func(_ *cobra.Command, _ []string) error { return nil },
	}
	agentsCmd := &cobra.Command{Use: "agents", Short: "Query agents."}
	agentsCmd.AddCommand(showCmd, versionsCmd)

	aio11yCmd := &cobra.Command{Use: "aio11y", Short: "Manage AI Observability."}
	aio11yCmd.AddCommand(agentsCmd)

	return root.NewCommandForTest("v0.0.0-test", []providers.Provider{
		&mockProvider{name: "aio11y", commands: []*cobra.Command{aio11yCmd}},
	})
}

func asUsageError(t *testing.T, err error) *fail.UsageError {
	t.Helper()
	usageErr := &fail.UsageError{}
	require.ErrorAs(t, err, &usageErr)
	return usageErr
}

func TestValidateArgs_UnknownSubcommandSuggestsClosestMatch(t *testing.T) {
	rootCmd := newAgentsTestRoot(t)

	group, _, err := rootCmd.Find([]string{"aio11y", "agents"})
	require.NoError(t, err)
	group.SuggestionsMinimumDistance = 2

	err = root.ValidateArgs(rootCmd, []string{"aio11y", "agents", "shwo"})
	require.Error(t, err)
	require.ErrorContains(t, err, `unknown command "shwo" for "gcx aio11y agents"`)
	require.ErrorContains(t, err, "Did you mean this?")
	require.ErrorContains(t, err, "show")

	usageErr := asUsageError(t, err)
	assert.Equal(t, []string{
		"Did you mean 'gcx aio11y agents show'?",
		"Run 'gcx aio11y agents --help' for full usage and examples",
	}, usageErr.Suggestions)
	require.Len(t, usageErr.Corrections, 1)
	assert.Equal(t, gcxerrors.Correction{
		Command: "gcx aio11y agents show",
		Hint:    "Use to inspect a single agent.",
	}, usageErr.Corrections[0])
}

func TestValidateArgs_CorrectionReattachesTrailingArgs(t *testing.T) {
	rootCmd := newAgentsTestRoot(t)

	err := root.ValidateArgs(rootCmd, []string{"aio11y", "agents", "shwo", "my-agent"})
	require.Error(t, err)

	usageErr := asUsageError(t, err)
	require.Len(t, usageErr.Corrections, 1)
	assert.Equal(t, "gcx aio11y agents show my-agent", usageErr.Corrections[0].Command)
}

func TestValidateArgs_CorrectionQuotesSpacedTrailingArgs(t *testing.T) {
	rootCmd := newAgentsTestRoot(t)

	err := root.ValidateArgs(rootCmd, []string{"aio11y", "agents", "shwo", "my agent"})
	require.Error(t, err)

	usageErr := asUsageError(t, err)
	require.Len(t, usageErr.Corrections, 1)
	assert.Equal(t, cmdio.ShellCommand([]string{"gcx", "aio11y", "agents", "show", "my agent"}), usageErr.Corrections[0].Command)
}

func TestValidateArgs_CorrectionPreservesContextAndLeafFlag(t *testing.T) {
	for _, tt := range []struct {
		args []string
		want string
	}{
		{[]string{"--context", "staging", "aio11y", "agents", "shwo", "my-agent", "--output", "json"}, "gcx --context staging aio11y agents show my-agent --output json"},
		{[]string{"--context", "staging", "aio11y", "agents", "--output", "json", "shwo", "my-agent"}, "gcx --context staging aio11y agents --output json show my-agent"},
	} {
		rootCmd := newAgentsTestRoot(t)
		for _, area := range rootCmd.Commands() {
			if area.Name() != "aio11y" {
				continue
			}
			for _, group := range area.Commands() {
				if group.Name() != "agents" {
					continue
				}
				for _, leaf := range group.Commands() {
					if leaf.Name() == "show" {
						leaf.Flags().String("output", "", "Output format")
					}
				}
			}
		}
		err := root.ValidateArgs(rootCmd, tt.args)
		usageErr := asUsageError(t, err)
		require.Len(t, usageErr.Corrections, 1)
		assert.Equal(t, tt.want, usageErr.Corrections[0].Command)
	}
}

func TestValidateArgs_SuggestsViaAlias(t *testing.T) {
	rootCmd := newAgentsTestRoot(t)

	err := root.ValidateArgs(rootCmd, []string{"aio11y", "agents", "revisons"})
	require.Error(t, err)

	usageErr := asUsageError(t, err)
	require.Len(t, usageErr.Corrections, 1)
	// The alias matched, but the correction uses the canonical name.
	assert.Equal(t, "gcx aio11y agents versions", usageErr.Corrections[0].Command)
}

func TestValidateArgs_NoMatchKeepsGenericError(t *testing.T) {
	rootCmd := newAgentsTestRoot(t)

	err := root.ValidateArgs(rootCmd, []string{"aio11y", "agents", "kubectl"})
	require.Error(t, err)
	require.NotContains(t, err.Error(), "Did you mean this?")
	require.ErrorContains(t, err, "Available Commands:")

	usageErr := asUsageError(t, err)
	assert.Empty(t, usageErr.Corrections)
	assert.Equal(t, []string{"Run 'gcx aio11y agents --help' for full usage and examples"}, usageErr.Suggestions)
}

func TestValidateArgs_DoesNotCorrectLeafFlagValue(t *testing.T) {
	for _, tt := range []struct {
		name       string
		args       []string
		correction string
	}{
		{"unrelated token", []string{"--limit", "5", "xyzzy"}, ""},
		{"later positional", []string{"--limit", "5", "xyzzy", "lst"}, ""},
		{"nearby flag value", []string{"--limit", "lst", "xyzzy"}, ""},
		{"command typo", []string{"--limit", "5", "lst"}, "gcx dashboards --limit 5 list"},
		{"equals form", []string{"--limit=5", "lst"}, "gcx dashboards --limit=5 list"},
		{"short flag", []string{"-l", "lst", "xyzzy"}, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rootCmd := &cobra.Command{Use: "gcx"}
			group := &cobra.Command{Use: "dashboards"}
			list := &cobra.Command{Use: "list", Aliases: []string{"ls"}, Run: func(_ *cobra.Command, _ []string) {}}
			list.Flags().IntP("limit", "l", 0, "Maximum results")
			group.AddCommand(list)
			group.AddCommand(&cobra.Command{Use: "delete", Aliases: []string{"rm"}, Run: func(_ *cobra.Command, _ []string) {}})
			rootCmd.AddCommand(group)

			args := append([]string{"dashboards"}, tt.args...)
			err := root.ValidateArgs(rootCmd, args)
			if tt.correction == "" {
				require.NoError(t, err)
				rootCmd.SetArgs(args)
				flag, _, _ := strings.Cut(tt.args[0], "=")
				require.ErrorContains(t, rootCmd.Execute(), flag)
				return
			}

			usage := asUsageError(t, err)
			require.ErrorContains(t, err, `unknown command "lst"`)
			require.NotEmpty(t, usage.Corrections)
			assert.Equal(t, tt.correction, usage.Corrections[0].Command)
		})
	}
}
