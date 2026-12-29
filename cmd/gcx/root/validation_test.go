package root_test

import (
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
				usage := asUsageError(t, err)
				require.ErrorContains(t, err, `unknown command "xyzzy"`)
				assert.Empty(t, usage.Corrections)
				return
			}

			usage := asUsageError(t, err)
			require.ErrorContains(t, err, `unknown command "lst"`)
			require.NotEmpty(t, usage.Corrections)
			assert.Equal(t, tt.correction, usage.Corrections[0].Command)
		})
	}
}

func TestValidateArgs_UnknownSubcommandWithLeafFlag(t *testing.T) {
	for _, tt := range []struct {
		name    string
		args    []string
		unknown string
	}{
		{"flag after unknown command", []string{"label-values", "-d", "x", "job"}, "label-values"},
		{"flag before unknown command", []string{"-d", "foo", "bar"}, "bar"},
		{"long flag after unknown command", []string{"xyzzy", "--datasource", "x"}, "xyzzy"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rootCmd := &cobra.Command{Use: "gcx"}
			group := &cobra.Command{Use: "metrics"}
			labels := &cobra.Command{Use: "labels", Run: func(_ *cobra.Command, _ []string) {}}
			labels.Flags().StringP("datasource", "d", "", "Datasource UID")
			group.AddCommand(labels)
			rootCmd.AddCommand(group)

			err := root.ValidateArgs(rootCmd, append([]string{"metrics"}, tt.args...))
			require.ErrorContains(t, err, `unknown command "`+tt.unknown+`" for "gcx metrics"`)
			require.ErrorContains(t, err, "Available Commands:")
			assert.NotContains(t, err.Error(), "flag")
		})
	}
}

func TestValidateArgs_LeafFlagBeforeKnownCommandDefersToCobra(t *testing.T) {
	rootCmd := &cobra.Command{Use: "gcx"}
	group := &cobra.Command{Use: "metrics"}
	labels := &cobra.Command{Use: "labels", Run: func(_ *cobra.Command, _ []string) {}}
	labels.Flags().Bool("verbose", false, "Verbose output")
	group.AddCommand(labels)
	rootCmd.AddCommand(group)

	// The group cannot tell that --verbose takes no value, so "labels" looks
	// like the flag's value. Cobra's flag error is the accurate one here.
	require.NoError(t, root.ValidateArgs(rootCmd, []string{"metrics", "--verbose", "labels", "job"}))
}

func TestValidateArgs_KnownFlagValueMatchingCommandStillReportsUnknown(t *testing.T) {
	rootCmd := &cobra.Command{Use: "gcx"}
	rootCmd.PersistentFlags().String("context", "", "Context name")
	group := &cobra.Command{Use: "metrics"}
	labels := &cobra.Command{Use: "labels", Run: func(_ *cobra.Command, _ []string) {}}
	labels.Flags().StringP("datasource", "d", "", "Datasource UID")
	group.AddCommand(labels)
	rootCmd.AddCommand(group)

	// The group knows --context takes a value, so "labels" is only its value.
	err := root.ValidateArgs(rootCmd, []string{"metrics", "--context", "labels", "lables", "-d", "x"})
	require.ErrorContains(t, err, `unknown command "lables" for "gcx metrics"`)
}

func TestValidateArgs_LeafBoolFlagBeforeUnknownCommandDefersToCobra(t *testing.T) {
	for _, args := range [][]string{
		{"--include-drafts", "lst", "foo"},
		{"--include-drafts", "xyzzy", "foo"},
		{"-i", "xyzzy", "foo"},
	} {
		t.Run(args[0]+" "+args[1], func(t *testing.T) {
			rootCmd := &cobra.Command{Use: "gcx"}
			group := &cobra.Command{Use: "dashboards"}
			list := &cobra.Command{Use: "list", Run: func(_ *cobra.Command, _ []string) {}}
			list.Flags().BoolP("include-drafts", "i", false, "Include drafts")
			group.AddCommand(list)
			rootCmd.AddCommand(group)

			// A boolean leaf flag takes no value, so the next token is the
			// unknown command, not "foo". Cobra cannot run a leaf's boolean
			// flag before its command, so its flag error is the accurate one.
			require.NoError(t, root.ValidateArgs(rootCmd, append([]string{"dashboards"}, args...)))
		})
	}
}

func TestValidateArgs_UndefinedFlagBeforeKnownCommandDefersToCobra(t *testing.T) {
	rootCmd := &cobra.Command{Use: "gcx"}
	group := &cobra.Command{Use: "metrics"}
	group.AddCommand(&cobra.Command{Use: "labels", Run: func(_ *cobra.Command, _ []string) {}})
	rootCmd.AddCommand(group)

	require.NoError(t, root.ValidateArgs(rootCmd, []string{"metrics", "--verbos", "labels", "job"}))
}

func TestValidateArgs_ShorthandBundle(t *testing.T) {
	for _, tt := range []struct {
		name    string
		args    []string
		unknown string
	}{
		{"unknown letter takes the next token", []string{"-vd", "x", "labels"}, ""},
		{"known letters", []string{"-vv", "lables", "-d", "x"}, "lables"},
		{"known value letter last", []string{"-vo", "json", "lables", "-d", "x"}, "lables"},
		{"known value letter inside", []string{"-ojson", "lables", "-d", "x"}, "lables"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rootCmd := &cobra.Command{Use: "gcx"}
			rootCmd.PersistentFlags().CountP("verbose", "v", "Verbosity")
			group := &cobra.Command{Use: "metrics"}
			group.Flags().StringP("output", "o", "", "Output format")
			labels := &cobra.Command{Use: "labels", Run: func(_ *cobra.Command, _ []string) {}}
			labels.Flags().StringP("datasource", "d", "", "Datasource UID")
			group.AddCommand(labels)
			rootCmd.AddCommand(group)

			err := root.ValidateArgs(rootCmd, append([]string{"metrics"}, tt.args...))
			if tt.unknown == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, `unknown command "`+tt.unknown+`" for "gcx metrics"`)
		})
	}
}

func TestValidateArgs_HelpFlagKeepsCobraHelp(t *testing.T) {
	for _, tt := range []struct {
		name    string
		args    []string
		unknown string
	}{
		{"help before unknown tokens", []string{"--help", "xyzzy", "abcdefgh"}, ""},
		{"help after unknown command", []string{"xyzzy", "--help"}, ""},
		{"short help", []string{"-h", "xyzzy", "abc"}, ""},
		{"help after typo", []string{"lables", "--help"}, "lables"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rootCmd := &cobra.Command{Use: "gcx"}
			group := &cobra.Command{Use: "metrics"}
			group.AddCommand(&cobra.Command{Use: "labels", Run: func(_ *cobra.Command, _ []string) {}})
			rootCmd.AddCommand(group)

			err := root.ValidateArgs(rootCmd, append([]string{"metrics"}, tt.args...))
			if tt.unknown == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, `unknown command "`+tt.unknown+`" for "gcx metrics"`)
		})
	}
}

func TestValidateArgs_UnknownFlagDoesNotLeakFollowingFlagValue(t *testing.T) {
	rootCmd := &cobra.Command{Use: "gcx"}
	group := &cobra.Command{Use: "metrics"}
	labels := &cobra.Command{Use: "labels", Run: func(_ *cobra.Command, _ []string) {}}
	labels.Flags().StringP("datasource", "d", "", "Datasource UID")
	group.AddCommand(labels)
	rootCmd.AddCommand(group)

	// No command defines --bogus, so Cobra's unknown flag error is the
	// accurate one. The value of --datasource must not appear as a command.
	err := root.ValidateArgs(rootCmd, []string{"metrics", "--bogus", "--datasource", "secret-value"})
	if err != nil {
		assert.NotContains(t, err.Error(), "secret-value")
	}
	require.NoError(t, err)
}

func TestValidateArgs_NoCorrectionCobraCannotDispatch(t *testing.T) {
	rootCmd := &cobra.Command{Use: "gcx"}
	rootCmd.PersistentFlags().CountP("verbose", "v", "Verbosity")
	group := &cobra.Command{Use: "metrics"}
	group.Flags().StringP("output", "o", "", "Output format")
	labels := &cobra.Command{Use: "labels", Run: func(_ *cobra.Command, _ []string) {}}
	group.AddCommand(labels)
	rootCmd.AddCommand(group)

	// Cobra's Find does not skip the value of a shorthand bundle, so it
	// cannot dispatch "-vo json labels". The correction would fail.
	err := root.ValidateArgs(rootCmd, []string{"metrics", "-vo", "json", "lables"})
	usage := asUsageError(t, err)
	assert.Empty(t, usage.Corrections)
}

func TestValidateArgs_FlagValueThatLooksLikeFlagDefersToCobra(t *testing.T) {
	rootCmd := &cobra.Command{Use: "gcx"}
	group := &cobra.Command{Use: "metrics"}
	labels := &cobra.Command{Use: "labels", Run: func(_ *cobra.Command, _ []string) {}}
	labels.Flags().StringP("datasource", "d", "", "Datasource UID")
	group.AddCommand(labels)
	rootCmd.AddCommand(group)

	// The flag is missing its value, so the token after the next one belongs
	// to another flag. It must not be reported as an unknown command.
	err := root.ValidateArgs(rootCmd, []string{"metrics", "--datasource", "--token", "secret-value"})
	require.NoError(t, err)
}

func TestValidateArgs_CorrectsGroupTypoBeforeNestedCommand(t *testing.T) {
	rootCmd := &cobra.Command{Use: "gcx"}
	group := &cobra.Command{Use: "datasources"}
	prom := &cobra.Command{Use: "prometheus"}
	labels := &cobra.Command{Use: "labels", Run: func(_ *cobra.Command, _ []string) {}}
	labels.Flags().StringP("datasource", "d", "", "Datasource UID")
	prom.AddCommand(labels)
	group.AddCommand(prom)
	rootCmd.AddCommand(group)

	err := root.ValidateArgs(rootCmd, []string{"datasources", "prometehus", "labels", "-d", "UID"})
	usage := asUsageError(t, err)
	require.Len(t, usage.Corrections, 1)
	assert.Equal(t, "gcx datasources prometheus labels -d UID", usage.Corrections[0].Command)
}

func TestValidateArgs_AttachedLeafShorthandValueKeepsCorrection(t *testing.T) {
	rootCmd := &cobra.Command{Use: "gcx"}
	group := &cobra.Command{Use: "metrics"}
	labels := &cobra.Command{Use: "labels", Run: func(_ *cobra.Command, _ []string) {}}
	labels.Flags().StringP("datasource", "d", "", "Datasource UID")
	group.AddCommand(labels)
	rootCmd.AddCommand(group)

	err := root.ValidateArgs(rootCmd, []string{"metrics", "-dUID", "lables"})
	usage := asUsageError(t, err)
	require.Len(t, usage.Corrections, 1)
	assert.Equal(t, "gcx metrics -dUID labels", usage.Corrections[0].Command)

	// A known command is never reported as unknown.
	require.NoError(t, root.ValidateArgs(rootCmd, []string{"metrics", "-vd", "x", "labels"}))
}

func TestValidateArgs_BundleWithMissingValueDefersToCobra(t *testing.T) {
	rootCmd := &cobra.Command{Use: "gcx"}
	rootCmd.PersistentFlags().CountP("verbose", "v", "Verbosity")
	group := &cobra.Command{Use: "metrics"}
	labels := &cobra.Command{Use: "labels", Run: func(_ *cobra.Command, _ []string) {}}
	labels.Flags().StringP("datasource", "d", "", "Datasource UID")
	group.AddCommand(labels)
	rootCmd.AddCommand(group)

	require.NoError(t, root.ValidateArgs(rootCmd, []string{"metrics", "-vd", "--token", "secret-value"}))
}

func TestValidateArgs_LeafFlagValueMatchingCommandKeepsCorrection(t *testing.T) {
	rootCmd := &cobra.Command{Use: "gcx"}
	group := &cobra.Command{Use: "metrics"}
	labels := &cobra.Command{Use: "labels", Run: func(_ *cobra.Command, _ []string) {}}
	labels.Flags().StringP("datasource", "d", "", "Datasource UID")
	group.AddCommand(labels)
	rootCmd.AddCommand(group)

	// The leaf flag takes a value, so "labels" is its value, not a command.
	err := root.ValidateArgs(rootCmd, []string{"metrics", "--datasource", "labels", "lables"})
	usage := asUsageError(t, err)
	require.Len(t, usage.Corrections, 1)
	assert.Equal(t, "gcx metrics --datasource labels "+labels.Name(), usage.Corrections[0].Command)
}
