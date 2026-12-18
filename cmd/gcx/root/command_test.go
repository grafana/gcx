package root_test

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"

	claudeplugin "github.com/grafana/gcx/claude-plugin"
	"github.com/grafana/gcx/cmd/gcx/fail"
	"github.com/grafana/gcx/cmd/gcx/root"
	"github.com/grafana/gcx/internal/agent"
	internalconfig "github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/gcx/internal/providers"
	"github.com/grafana/gcx/internal/resources/adapter"
	"github.com/grafana/gcx/internal/testutils"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// mockProvider is a minimal Provider implementation for root-level tests.
type mockProvider struct {
	name     string
	commands []*cobra.Command
}

func (m *mockProvider) Name() string                               { return m.name }
func (m *mockProvider) ShortDesc() string                          { return m.name + " provider" }
func (m *mockProvider) Commands() []*cobra.Command                 { return m.commands }
func (m *mockProvider) Validate(_ map[string]string) error         { return nil }
func (m *mockProvider) ConfigKeys() []providers.ConfigKey          { return nil }
func (m *mockProvider) TypedRegistrations() []adapter.Registration { return nil }

var _ providers.Provider = (*mockProvider)(nil)

// findSubcommand returns the direct child of root whose Use equals name, or nil.
func findSubcommand(cmd *cobra.Command, name string) *cobra.Command {
	for _, sub := range cmd.Commands() {
		if sub.Use == name {
			return sub
		}
	}
	return nil
}

func TestNewCommand_ProvidersSubcommandAlwaysRegistered(t *testing.T) {
	// The "providers" meta-command must be present regardless of the provider list.
	for _, pp := range [][]providers.Provider{nil, {}} {
		rootCmd := root.NewCommandForTest("v0.0.0-test", pp)
		require.NotNil(t, findSubcommand(rootCmd, "providers"), "expected 'providers' subcommand to be registered")
	}
}

func TestNewCommand_ProviderCommandsRegistered(t *testing.T) {
	sub := &cobra.Command{Use: "slo"}
	pp := []providers.Provider{
		&mockProvider{name: "slo", commands: []*cobra.Command{sub}},
	}

	rootCmd := root.NewCommandForTest("v0.0.0-test", pp)

	assert.NotNil(t, findSubcommand(rootCmd, "slo"), "expected provider subcommand 'slo' to be registered")
}

func TestNewCommand_NilProviderSkipped(t *testing.T) {
	// A nil entry in the provider slice must not panic and must be ignored.
	require.NotPanics(t, func() {
		rootCmd := root.NewCommandForTest("v0.0.0-test", []providers.Provider{nil})
		// The nil entry contributes no subcommands.
		assert.Nil(t, findSubcommand(rootCmd, ""), "nil provider must not register any command")
	})
}

func TestNewCommand_MultipleProviders(t *testing.T) {
	sloCmd := &cobra.Command{Use: "slo"}
	oncallCmd := &cobra.Command{Use: "oncall"}
	pp := []providers.Provider{
		&mockProvider{name: "slo", commands: []*cobra.Command{sloCmd}},
		&mockProvider{name: "oncall", commands: []*cobra.Command{oncallCmd}},
	}

	rootCmd := root.NewCommandForTest("v0.0.0-test", pp)

	assert.NotNil(t, findSubcommand(rootCmd, "slo"), "expected 'slo' subcommand")
	assert.NotNil(t, findSubcommand(rootCmd, "oncall"), "expected 'oncall' subcommand")
}

func TestNewCommand_DefaultHelpAndCompletionRegistered(t *testing.T) {
	rootCmd := root.NewCommandForTest("v0.0.0-test", nil)

	var foundHelp, foundCompletion bool
	for _, sub := range rootCmd.Commands() {
		switch sub.Name() {
		case "help":
			foundHelp = true
		case "completion":
			foundCompletion = true
		}
	}

	assert.True(t, foundHelp, "expected 'help' command to be registered")
	assert.True(t, foundCompletion, "expected 'completion' command to be registered")
}

func TestValidateArgs_GroupCommandRejectsUnexpectedArgs(t *testing.T) {
	agentsCmd := &cobra.Command{Use: "agents", Short: "Query agents.", RunE: func(_ *cobra.Command, _ []string) error { return nil }}
	conversationsCmd := &cobra.Command{Use: "conversations", Short: "Query conversations.", RunE: func(_ *cobra.Command, _ []string) error { return nil }}
	agento11yCmd := &cobra.Command{Use: "agento11y", Short: "Manage Agent Observability."}
	agento11yCmd.AddCommand(agentsCmd, conversationsCmd)

	rootCmd := root.NewCommandForTest("v0.0.0-test", []providers.Provider{
		&mockProvider{name: "agento11y", commands: []*cobra.Command{agento11yCmd}},
	})

	err := root.ValidateArgs(rootCmd, []string{"agento11y", "--context", "dev", "show"})
	require.Error(t, err)
	require.ErrorContains(t, err, `unknown command "show" for "gcx agento11y"`)
	require.ErrorContains(t, err, "Usage:")
	require.ErrorContains(t, err, "Available Commands:")
	require.ErrorContains(t, err, "agents")
	require.ErrorContains(t, err, "conversations")
}

func TestValidateArgs_GroupCommandRejectsUnexpectedArgsWithLeadingRootFlags(t *testing.T) {
	agentsCmd := &cobra.Command{Use: "agents", Short: "Query agents.", RunE: func(_ *cobra.Command, _ []string) error { return nil }}
	agento11yCmd := &cobra.Command{Use: "agento11y", Short: "Manage Agent Observability."}
	agento11yCmd.AddCommand(agentsCmd)

	rootCmd := root.NewCommandForTest("v0.0.0-test", []providers.Provider{
		&mockProvider{name: "agento11y", commands: []*cobra.Command{agento11yCmd}},
	})

	err := root.ValidateArgs(rootCmd, []string{"--agent", "--context", "dev", "agento11y", "show"})
	require.Error(t, err)
	require.ErrorContains(t, err, `unknown command "show" for "gcx agento11y"`)
	require.ErrorContains(t, err, "Usage:")
	require.ErrorContains(t, err, "Available Commands:")
	require.ErrorContains(t, err, "agents")
}

func TestValidateArgs_GroupCommandWithLeadingChildFlags(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{"no flags", []string{"dashboards", "nonesuch"}},
		{"leading config", []string{"--config", "scratch.yaml", "dashboards", "nonesuch"}},
		{"leading config equals", []string{"--config=scratch.yaml", "dashboards", "nonesuch"}},
		{"config value matches command", []string{"--config", "dashboards", "dashboards", "nonesuch"}},
		{"root and child flags", []string{"--context", "dev", "--config", "scratch.yaml", "dashboards", "nonesuch"}},
		{"trailing config", []string{"dashboards", "nonesuch", "--config", "scratch.yaml"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			group := &cobra.Command{Use: "dashboards", Short: "Manage dashboards."}
			group.PersistentFlags().String("config", "", "Config file")
			group.AddCommand(&cobra.Command{Use: "list", RunE: func(_ *cobra.Command, _ []string) error { return nil }})
			cmd := root.NewCommandForTest("v0.0.0-test", []providers.Provider{&mockProvider{name: "dashboards", commands: []*cobra.Command{group}}})

			err := root.ValidateArgs(cmd, tc.args)
			require.ErrorContains(t, err, `unknown command "nonesuch" for "gcx dashboards"`)
			detail := fail.ErrorToDetailedError(err)
			require.NotNil(t, detail)
			assert.Equal(t, "Invalid command usage", detail.Summary)
			require.NotNil(t, detail.ExitCode)
			assert.Equal(t, gcxerrors.ExitUsageError, *detail.ExitCode)
		})
	}
}

func TestNewCommand_ParsingFailuresAreUsageErrors(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"unknown flag", []string{"dashboards", "get", "uid", "--nonesuch"}, "unknown flag: --nonesuch"},
		{"invalid typed flag", []string{"dashboards", "get", "uid", "--limit", "abc"}, "invalid value for --limit: expected int"},
		{"missing flag value", []string{"dashboards", "get", "uid", "--limit"}, "flag needs an argument: --limit"},
		{"missing argument", []string{"dashboards", "get"}, "accepts 1 arg(s), received 0"},
		{"extra argument", []string{"dashboards", "get", "uid", "extra"}, "accepts 1 arg(s), received 2"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ran := false
			leaf := &cobra.Command{Use: "get <uid>", Args: cobra.ExactArgs(1), RunE: func(_ *cobra.Command, _ []string) error { ran = true; return nil }}
			leaf.Flags().Int("limit", 0, "Limit")
			group := &cobra.Command{Use: "dashboards"}
			group.AddCommand(leaf)
			cmd := root.NewCommandForTest("v0.0.0-test", []providers.Provider{&mockProvider{name: "dashboards", commands: []*cobra.Command{group}}})
			cmd.SetOut(&bytes.Buffer{})
			cmd.SetErr(&bytes.Buffer{})
			cmd.SetArgs(tc.args)

			err := cmd.Execute()
			require.ErrorContains(t, err, tc.want)
			assert.False(t, ran, "usage errors must stop before running the command")
			detail := fail.ErrorToDetailedError(err)
			require.NotNil(t, detail)
			assert.Equal(t, "Invalid command usage", detail.Summary)
			require.NotNil(t, detail.ExitCode)
			assert.Equal(t, gcxerrors.ExitUsageError, *detail.ExitCode)
			assert.Contains(t, detail.Details, "Expected:")
			assert.Contains(t, detail.Details, "gcx dashboards get <uid>")
			assert.Contains(t, detail.Suggestions, "Run 'gcx dashboards get --help' for full usage and examples")
		})
	}
}

func TestNewCommand_PreservesTypedArgumentUsageError(t *testing.T) {
	want := &fail.UsageError{Message: "invalid selector", Expected: "specific selector syntax", Suggestions: []string{"custom help"}}
	leaf := &cobra.Command{Use: "validate", Args: func(_ *cobra.Command, _ []string) error { return want }, RunE: func(_ *cobra.Command, _ []string) error { return nil }}
	cmd := root.NewCommandForTest("v0.0.0-test", []providers.Provider{&mockProvider{name: "test", commands: []*cobra.Command{leaf}}})
	cmd.SetArgs([]string{"validate"})
	assert.Same(t, want, cmd.Execute())
}

func TestValidateArgs_SeparateTreePreservesRepeatableFlags(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{"before provider", []string{"--tag", "first", "--tag", "second", "--path", "a,b", "--path", "c", "dashboards", "get"}},
		{"after provider", []string{"dashboards", "--tag", "first", "--tag", "second", "--path", "a,b", "--path", "c", "get"}},
		{"after leaf", []string{"dashboards", "get", "--tag", "first", "--tag", "second", "--path", "a,b", "--path", "c"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			build := func() (*cobra.Command, *[]string, *[]string) {
				var tags, paths []string
				group := &cobra.Command{Use: "dashboards"}
				group.PersistentFlags().StringArrayVar(&tags, "tag", nil, "Tags")
				group.PersistentFlags().StringSliceVar(&paths, "path", nil, "Paths")
				group.AddCommand(&cobra.Command{Use: "get", RunE: func(_ *cobra.Command, _ []string) error { return nil }})
				cmd := root.NewCommandForTest("v0.0.0-test", []providers.Provider{&mockProvider{name: "dashboards", commands: []*cobra.Command{group}}})
				cmd.SetOut(&bytes.Buffer{})
				cmd.SetErr(&bytes.Buffer{})
				return cmd, &tags, &paths
			}
			cmd, tags, paths := build()
			validationCmd, _, _ := build()
			require.NoError(t, root.ValidateArgs(validationCmd, tc.args))
			// main also checks the execution tree itself; that must not parse flags.
			root.NeedsArgValidation(cmd, tc.args)
			assert.Empty(t, *tags, "validation must not mutate the execution tree")
			assert.Empty(t, *paths, "validation must not mutate the execution tree")
			cmd.SetArgs(tc.args)
			require.NoError(t, cmd.Execute())
			assert.Equal(t, []string{"first", "second"}, *tags)
			assert.Equal(t, []string{"a", "b", "c"}, *paths)
		})
	}
}

func TestValidateArgs_NestedGroupRejectsUnexpectedArgs(t *testing.T) {
	showCmd := &cobra.Command{Use: "show", Short: "Show agents.", RunE: func(_ *cobra.Command, _ []string) error { return nil }}
	versionsCmd := &cobra.Command{Use: "versions", Short: "List versions.", RunE: func(_ *cobra.Command, _ []string) error { return nil }}
	agentsCmd := &cobra.Command{Use: "agents", Short: "Query agents."}
	agentsCmd.PersistentFlags().Int("limit", 0, "Limit")
	agentsCmd.AddCommand(showCmd, versionsCmd)

	agento11yCmd := &cobra.Command{Use: "agento11y", Short: "Manage Agent Observability."}
	agento11yCmd.AddCommand(agentsCmd)

	rootCmd := root.NewCommandForTest("v0.0.0-test", []providers.Provider{
		&mockProvider{name: "agento11y", commands: []*cobra.Command{agento11yCmd}},
	})

	err := root.ValidateArgs(rootCmd, []string{"agento11y", "agents", "--limit", "10", "foo"})
	require.Error(t, err)
	require.ErrorContains(t, err, `unknown command "foo" for "gcx agento11y agents"`)
	require.ErrorContains(t, err, "Usage:")
	require.ErrorContains(t, err, "Available Commands:")
	require.ErrorContains(t, err, "show")
	require.ErrorContains(t, err, "versions")
}

func TestValidateArgs_UnknownCommandIncludesSuggestForHint(t *testing.T) {
	listProfileTypesCmd := &cobra.Command{
		Use:        "list-profile-types",
		SuggestFor: []string{"profile-types"},
		Short:      "List available profile types.",
		RunE:       func(_ *cobra.Command, _ []string) error { return nil },
	}
	profilesCmd := &cobra.Command{Use: "profiles", Short: "Query profiles."}
	profilesCmd.AddCommand(listProfileTypesCmd)

	rootCmd := root.NewCommandForTest("v0.0.0-test", []providers.Provider{
		&mockProvider{name: "profiles", commands: []*cobra.Command{profilesCmd}},
	})

	err := root.ValidateArgs(rootCmd, []string{"profiles", "profile-types"})
	require.Error(t, err)
	require.ErrorContains(t, err, `unknown command "profile-types" for "gcx profiles"`)

	var usageErr *fail.UsageError
	require.ErrorAs(t, err, &usageErr)
	assert.Contains(t, usageErr.Suggestions, "Did you mean 'gcx profiles list-profile-types'?")
}

func TestValidateArgs_AllowsHelpAndCompletionCommands(t *testing.T) {
	rootCmd := root.NewCommandForTest("v0.0.0-test", nil)

	assert.NoError(t, root.ValidateArgs(rootCmd, []string{"help"}))
	assert.NoError(t, root.ValidateArgs(rootCmd, []string{"help", "agento11y"}))
	assert.NoError(t, root.ValidateArgs(rootCmd, []string{"completion", "bash"}))

	// Cobra's hidden shell helpers are registered lazily inside ExecuteC, so
	// ValidateArgs must let them through to Cobra's normal dispatch.
	assert.NoError(t, root.ValidateArgs(rootCmd, []string{"__complete", ""}))
	assert.NoError(t, root.ValidateArgs(rootCmd, []string{"__complete", "agento11y", ""}))
	assert.NoError(t, root.ValidateArgs(rootCmd, []string{"__completeNoDesc", ""}))
	assert.NoError(t, root.ValidateArgs(rootCmd, []string{"--agent", "__complete", ""}))
}

func TestSkillsInstallUpdate_EndToEndThroughRootCommand(t *testing.T) {
	t.Setenv("GCX_NO_UPDATE_NOTIFIER", "1")
	t.Setenv("GCX_AGENT_MODE", "false")
	agent.ResetForTesting()

	installRoot := filepath.Join(t.TempDir(), ".agents")

	stdout, stderr, err := executeRootCommandForTest("agent", "skills", "list", "--dir", installRoot, "-o", "json")
	require.NoError(t, err, stderr)

	var list struct {
		Skills []struct {
			Name string `json:"name"`
		} `json:"skills"`
	}
	require.NoError(t, json.Unmarshal([]byte(stdout), &list))
	require.NotEmpty(t, list.Skills)

	skillName := list.Skills[0].Name
	expected, err := fs.ReadFile(claudeplugin.SkillsFS(), path.Join(skillName, "SKILL.md"))
	require.NoError(t, err)

	stdout, stderr, err = executeRootCommandForTest("agent", "skills", "install", "--dir", installRoot, skillName)
	require.NoError(t, err, stderr)
	require.Contains(t, stdout, "Installed 1 skill(s)")

	installedPath := filepath.Join(installRoot, "skills", skillName, "SKILL.md")
	installed, err := os.ReadFile(installedPath)
	require.NoError(t, err)
	require.Equal(t, expected, installed)

	// Installed files preserve bundled permissions, so make the test copy writable
	// before simulating a local edit.
	require.NoError(t, os.Chmod(installedPath, 0o600))
	require.NoError(t, os.WriteFile(installedPath, []byte("local-change"), 0o600))

	stdout, stderr, err = executeRootCommandForTest("agent", "skills", "update", "--dir", installRoot, skillName)
	require.NoError(t, err, stderr)
	require.Contains(t, stdout, "Updated 1 skill(s)")

	updated, err := os.ReadFile(installedPath)
	require.NoError(t, err)
	require.Equal(t, expected, updated)
}

func executeRootCommandForTest(args ...string) (string, string, error) {
	cmd := root.NewCommandForTest("v0.0.0-test", nil)
	stdout := &bytes.Buffer{}
	stderr := &bytes.Buffer{}
	cmd.SetOut(stdout)
	cmd.SetErr(stderr)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return stdout.String(), stderr.String(), err
}

func TestMigrationFallbackWarningUsesCommandStderrOnce(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte(`
contexts:
  dev:
    grafana:
      server: https://dev.example
current-context: dev
`), 0o600))
	require.NoError(t, os.WriteFile(configPath+".legacy.bak", []byte("# invalid backup\n"), 0o600))

	loadCmd := &cobra.Command{
		Use: "migration-warning",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if _, err := internalconfig.Load(cmd.Context(), internalconfig.ExplicitConfigFile(configPath)); err != nil {
				return err
			}
			_, err := cmd.OutOrStdout().Write([]byte("command output\n"))
			return err
		},
	}
	rootCmd := root.NewCommandForTest("v0.0.0-test", []providers.Provider{
		&mockProvider{name: "test", commands: []*cobra.Command{loadCmd}},
	})
	stdout := &bytes.Buffer{}
	stderr := &bytes.Buffer{}
	rootCmd.SetOut(stdout)
	rootCmd.SetErr(stderr)
	rootCmd.SetArgs([]string{"-v", "migration-warning"})

	require.NoError(t, rootCmd.Execute())
	assert.Equal(t, "command output\n", stdout.String())
	assert.Contains(t, stderr.String(), "Warning: running with in-memory config migration")
	assert.Equal(t, 1, strings.Count(stderr.String(), "Warning:"))
}

// buildContextFlagFixture wires a provider that mirrors the agento11y/appo11y
// shape: a parent group that binds the standard provider config flags via
// providers.ConfigLoader, plus a leaf subcommand that captures the resolved
// context name from cmd.Context() through internalconfig.ContextNameFromCtx.
//
// The captured value is what the four buggy CRUD adapters
// (agento11y rules, agento11y evaluators, appo11y settings, appo11y overrides)
// rely on to resolve the active context. If a duplicate provider-level
// `--context` flag silently swallows the root-level value, the captured
// context name will be empty and these tests will fail.
func buildContextFlagFixture(t *testing.T, captured *string) *cobra.Command {
	t.Helper()

	loader := &providers.ConfigLoader{}
	leafCmd := &cobra.Command{
		Use:   "list",
		Short: "leaf",
		RunE: func(cmd *cobra.Command, _ []string) error {
			*captured = internalconfig.ContextNameFromCtx(cmd.Context())
			return nil
		},
	}
	rulesCmd := &cobra.Command{Use: "rules", Short: "rules group"}
	rulesCmd.AddCommand(leafCmd)

	parentCmd := &cobra.Command{
		Use:   "agento11y",
		Short: "agento11y group",
		PersistentPreRun: func(cmd *cobra.Command, args []string) {
			if r := cmd.Root(); r.PersistentPreRun != nil {
				r.PersistentPreRun(cmd, args)
			}
		},
	}
	loader.BindFlags(parentCmd.PersistentFlags())
	parentCmd.AddCommand(rulesCmd)

	rootCmd := root.NewCommandForTest("v0.0.0-test", []providers.Provider{
		&mockProvider{name: "agento11y", commands: []*cobra.Command{parentCmd}},
	})
	rootCmd.SilenceErrors = true
	rootCmd.SilenceUsage = true
	rootCmd.SetOut(&bytes.Buffer{})
	rootCmd.SetErr(&bytes.Buffer{})
	return rootCmd
}

// TestContextFlag_PropagatesAtAllPositions is a regression test for the bug
// where a duplicate provider-level `--context` flag binding silently shadowed
// the root-level flag. When the duplicate exists, the child's pflag binding
// wins regardless of position on the command line, so root's `contextName`
// stays empty and `ContextNameFromCtx` returns "". Removing the duplicate
// (the fix) makes root's binding the single source of truth.
func TestContextFlag_PropagatesAtAllPositions(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{
			name: "before provider",
			args: []string{"--context", "default", "agento11y", "rules", "list"},
		},
		{
			name: "after provider",
			args: []string{"agento11y", "--context", "default", "rules", "list"},
		},
		{
			name: "after leaf",
			args: []string{"agento11y", "rules", "list", "--context", "default"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var captured string
			rootCmd := buildContextFlagFixture(t, &captured)
			rootCmd.SetArgs(tc.args)
			require.NoError(t, rootCmd.Execute())
			assert.Equal(t, "default", captured,
				"expected --context to propagate to leaf command's context.Context")
		})
	}
}

// TestContextEnvVar_PropagatesLikeContextFlag covers GCX_CONTEXT, the
// environment equivalent of --context: root's PersistentPreRun threads it
// into the Go context when the flag is unset, and the flag wins when both
// are given.
func TestContextEnvVar_PropagatesLikeContextFlag(t *testing.T) {
	tests := []struct {
		name     string
		env      string
		args     []string
		captured string
	}{
		{
			name:     "env selects the context",
			env:      "from-env",
			args:     []string{"agento11y", "rules", "list"},
			captured: "from-env",
		},
		{
			name:     "flag takes precedence over env",
			env:      "from-env",
			args:     []string{"agento11y", "rules", "list", "--context", "from-flag"},
			captured: "from-flag",
		},
		{
			name:     "unset env leaves no selection",
			env:      "",
			args:     []string{"agento11y", "rules", "list"},
			captured: "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(internalconfig.ContextEnvVar, tc.env)

			var captured string
			rootCmd := buildContextFlagFixture(t, &captured)
			rootCmd.SetArgs(tc.args)
			require.NoError(t, rootCmd.Execute())
			assert.Equal(t, tc.captured, captured)
		})
	}
}

// TestContextEnvVar_UnknownContextFailsWithContextNotFound verified that
// GCX_CONTEXT naming an unknown context must fail with
// the same "invalid context" error as using --context to choose the name of context.
func TestContextEnvVar_UnknownContextFailsWithContextNotFound(t *testing.T) {
	testutils.SandboxConfigEnv(t)
	configFile := testutils.CreateTempFile(t, `version: 1
stacks:
  prod:
    grafana:
      server: https://prod.example.grafana.net
      token: prod-token
      org-id: 1
contexts:
  prod:
    stack: prod
current-context: prod
`)
	t.Setenv("GCX_CONFIG", configFile)
	t.Setenv(internalconfig.ContextEnvVar, "dummy")

	loader := &providers.ConfigLoader{}
	listCmd := &cobra.Command{
		Use:   "list",
		Short: "dashboards list",
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, err := loader.LoadGrafanaConfig(cmd.Context())
			return err
		},
	}
	dashboardsCmd := &cobra.Command{Use: "dashboards", Short: "dashboards group"}
	dashboardsCmd.AddCommand(listCmd)

	rootCmd := root.NewCommandForTest("v0.0.0-test", []providers.Provider{
		&mockProvider{name: "dashboards", commands: []*cobra.Command{dashboardsCmd}},
	})
	rootCmd.SilenceErrors = true
	rootCmd.SilenceUsage = true
	rootCmd.SetOut(&bytes.Buffer{})
	rootCmd.SetErr(&bytes.Buffer{})
	rootCmd.SetArgs([]string{"dashboards", "list"})

	err := rootCmd.Execute()
	require.ErrorIs(t, err, internalconfig.ErrContextNotFound)
	require.ErrorContains(t, err, `invalid context "dummy"`)
	require.NotContains(t, err.Error(), "no stack with grafana config")
}

// TestContextFlag_ProviderDoesNotBindContextFlag verifies that when a provider
// uses the standard providers.ConfigLoader.BindFlags pattern, the resulting
// parent command does not register a provider-local `--context` flag. The flag
// must remain root-only so its value flows through root's PersistentPreRun
// into the Go context, where adapter factories pick it up.
func TestContextFlag_ProviderDoesNotBindContextFlag(t *testing.T) {
	loader := &providers.ConfigLoader{}
	parentCmd := &cobra.Command{Use: "agento11y", Short: "agento11y group"}
	loader.BindFlags(parentCmd.PersistentFlags())

	assert.NotNil(t, parentCmd.PersistentFlags().Lookup("config"),
		"provider parent must still bind --config")
	assert.Nil(t, parentCmd.PersistentFlags().Lookup("context"),
		"provider parent must NOT bind --context (root binds it as a global flag)")
}

// TestContextFlag_RootBindsContextAsPersistentGlobalFlag verifies the
// help-output requirement: `--context` is a root-level persistent flag, so
// `gcx <provider> --help` lists it under "Global Flags" and not under the
// provider's local "Flags" section.
func TestContextFlag_RootBindsContextAsPersistentGlobalFlag(t *testing.T) {
	rootCmd := root.NewCommandForTest("v0.0.0-test", nil)
	require.NotNil(t, rootCmd.PersistentFlags().Lookup("context"),
		"root must bind --context as a persistent (global) flag")
}

func TestOldHTTPPayloadFlagErrors(t *testing.T) {
	noop := &cobra.Command{Use: "noop", RunE: func(_ *cobra.Command, _ []string) error { return nil }}
	rootCmd := root.NewCommandForTest("v0.0.0-test", []providers.Provider{
		&mockProvider{name: "noop", commands: []*cobra.Command{noop}},
	})

	var errBuf bytes.Buffer
	rootCmd.SetErr(&errBuf)
	rootCmd.SetArgs([]string{"--log-http-payload", "noop"})
	err := rootCmd.Execute()
	require.Error(t, err, "old flag name should cause an error")
	require.Contains(t, err.Error(), "--insecure-log-http-payload", "error should name the new flag")
}

func TestF1_NewFlagPrintsWarningToStderr(t *testing.T) {
	noop := &cobra.Command{Use: "noop", RunE: func(_ *cobra.Command, _ []string) error { return nil }}
	rootCmd := root.NewCommandForTest("v0.0.0-test", []providers.Provider{
		&mockProvider{name: "noop", commands: []*cobra.Command{noop}},
	})

	var errBuf bytes.Buffer
	rootCmd.SetErr(&errBuf)
	rootCmd.SetArgs([]string{"--insecure-log-http-payload", "noop"})
	err := rootCmd.Execute()
	require.NoError(t, err)
	require.Contains(t, errBuf.String(), "WARNING", "should print a warning when --insecure-log-http-payload is set")
	require.Contains(t, errBuf.String(), "Authorization tokens", "warning should name Authorization tokens")
	require.Contains(t, errBuf.String(), "cookies", "warning should name cookies")
	require.Contains(t, errBuf.String(), "OAuth refresh tokens", "warning should name OAuth refresh tokens")
}

func TestF1_NewFlagInvalidBoolValueReportsParseError(t *testing.T) {
	noop := &cobra.Command{Use: "noop", RunE: func(_ *cobra.Command, _ []string) error { return nil }}
	rootCmd := root.NewCommandForTest("v0.0.0-test", []providers.Provider{
		&mockProvider{name: "noop", commands: []*cobra.Command{noop}},
	})

	rootCmd.SetArgs([]string{"--insecure-log-http-payload=maybe", "noop"})
	err := rootCmd.Execute()
	require.Error(t, err)
	require.NotContains(t, err.Error(), "--log-http-payload has been renamed")
	require.Contains(t, err.Error(), "invalid value for --insecure-log-http-payload: expected bool")
}

func TestF1_HelpTextMentionsCredentials(t *testing.T) {
	rootCmd := root.NewCommandForTest("v0.0.0-test", nil)
	flag := rootCmd.PersistentFlags().Lookup("insecure-log-http-payload")
	require.NotNil(t, flag, "--insecure-log-http-payload flag must be registered")
	require.Contains(t, flag.Usage, "credentials", "help text must mention credentials")
}

func TestNeedsArgValidation(t *testing.T) {
	leaf := &cobra.Command{Use: "list", RunE: func(_ *cobra.Command, _ []string) error { return nil }}
	group := &cobra.Command{Use: "dashboards"}
	group.PersistentFlags().String("config", "", "Config file")
	group.AddCommand(leaf)
	rootCmd := root.NewCommandForTest("v0.0.0-test", []providers.Provider{&mockProvider{name: "dashboards", commands: []*cobra.Command{group}}})

	tests := []struct {
		name string
		args []string
		want bool
	}{
		{"runnable leaf", []string{"dashboards", "list"}, false},
		{"runnable leaf with flags", []string{"--config", "dashboards", "dashboards", "list", "--config=x"}, false},
		{"version", []string{"version"}, false},
		{"stray arg on group", []string{"dashboards", "nonesuch"}, true},
		{"stray arg after flag value matching a command", []string{"--config", "dashboards", "dashboards", "nonesuch"}, true},
		{"bare group", []string{"dashboards"}, true},
		{"unknown top-level command", []string{"nonesuch"}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, root.NeedsArgValidation(rootCmd, tc.args))
		})
	}
}

// TestNeedsArgValidation_SkipsOnlyWhatValidateArgsAccepts checks the invariant
// main relies on: whenever NeedsArgValidation says validation can be skipped,
// ValidateArgs on a fresh tree accepts the same args.
func TestNeedsArgValidation_SkipsOnlyWhatValidateArgsAccepts(t *testing.T) {
	build := func() *cobra.Command {
		leaf := &cobra.Command{Use: "list", RunE: func(_ *cobra.Command, _ []string) error { return nil }}
		leaf.Flags().BoolP("all", "a", false, "All")
		leaf.Flags().IntP("limit", "l", 0, "Limit")
		group := &cobra.Command{Use: "dashboards"}
		group.PersistentFlags().StringP("config", "c", "", "Config file")
		group.AddCommand(leaf)
		return root.NewCommandForTest("v0.0.0-test", []providers.Provider{&mockProvider{name: "dashboards", commands: []*cobra.Command{group}}})
	}
	for _, args := range [][]string{
		{"dashboards", "list"},
		{"dashboards", "list", "extra"},
		{"dashboards", "nonesuch"},
		{"dashboards", "-c", "x", "list"},
		{"dashboards", "--config=x", "list"},
		{"dashboards", "--config", "list", "list"},
		{"dashboards", "--config", "list", "nonesuch"},
		{"--config", "dashboards", "dashboards", "list"},
		{"--agent", "dashboards", "list", "--limit", "5"},
		{"dashboards", "list", "-l", "5", "-a"},
		{"--limit", "5", "dashboards", "list"},
		{"--all", "dashboards", "nonesuch"},
		{"dashboards"},
		{"version"},
	} {
		if root.NeedsArgValidation(build(), args) {
			continue
		}
		assert.NoError(t, root.ValidateArgs(build(), args), "args %q skip validation but ValidateArgs rejects them", args)
	}
}
