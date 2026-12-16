package root_test

import (
	"errors"
	"testing"

	"github.com/grafana/gcx/cmd/gcx/fail"
	"github.com/grafana/gcx/cmd/gcx/root"
	"github.com/grafana/gcx/internal/gcxerrors"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newFlagTestCommand(t *testing.T) *cobra.Command {
	t.Helper()

	rootCmd := &cobra.Command{Use: "gcx"}
	rootCmd.PersistentFlags().String("context", "", "Config context to use")

	getCmd := &cobra.Command{
		Use:  "get",
		RunE: func(_ *cobra.Command, _ []string) error { return nil },
	}
	getCmd.Flags().StringP("output", "o", "", "Output format")
	getCmd.Flags().String("format", "", "Rendering format")

	groupCmd := &cobra.Command{Use: "resources"}
	groupCmd.AddCommand(getCmd)
	rootCmd.AddCommand(groupCmd)

	return getCmd
}

func parseFlagError(t *testing.T, cmd *cobra.Command, args []string) error {
	t.Helper()
	err := cmd.ParseFlags(args)
	require.Error(t, err)
	return err
}

func TestFlagUsageError_UnknownLongFlagSuggestsAndCorrects(t *testing.T) {
	cmd := newFlagTestCommand(t)
	parseErr := parseFlagError(t, cmd, []string{"--formt", "json"})

	err := root.FlagUsageErrorForTest(cmd, parseErr, []string{"resources", "get", "dashboards", "--formt", "json"})

	usageErr := &fail.UsageError{}
	require.ErrorAs(t, err, &usageErr)
	assert.Equal(t, `unknown flag: --formt for "gcx resources get"`, usageErr.Message)
	assert.Contains(t, usageErr.Expected, "gcx resources get")
	assert.Contains(t, usageErr.Suggestions, "Did you mean '--format'?")
	assert.Contains(t, usageErr.Suggestions, "Run 'gcx resources get --help' for full usage and examples")
	require.Len(t, usageErr.Corrections, 1)
	assert.Equal(t, gcxerrors.Correction{
		Command: "gcx resources get dashboards --format json",
		Hint:    "Rendering format",
	}, usageErr.Corrections[0])
}

func TestFlagUsageError_EqualsSyntaxPreservedInCorrection(t *testing.T) {
	cmd := newFlagTestCommand(t)
	parseErr := parseFlagError(t, cmd, []string{"--formt=json"})

	err := root.FlagUsageErrorForTest(cmd, parseErr, []string{"resources", "get", "--formt=json"})

	usageErr := &fail.UsageError{}
	require.ErrorAs(t, err, &usageErr)
	require.Len(t, usageErr.Corrections, 1)
	assert.Equal(t, "gcx resources get --format=json", usageErr.Corrections[0].Command)
}

func TestFlagUsageError_SpacedValueQuotedInCorrection(t *testing.T) {
	cmd := newFlagTestCommand(t)
	parseErr := parseFlagError(t, cmd, []string{"--formt", "up == 1"})

	err := root.FlagUsageErrorForTest(cmd, parseErr, []string{"resources", "get", "--formt", "up == 1", "it's"})

	usageErr := &fail.UsageError{}
	require.ErrorAs(t, err, &usageErr)
	require.Len(t, usageErr.Corrections, 1)
	assert.Equal(t, cmdio.ShellCommand([]string{"gcx", "resources", "get", "--format", "up == 1", "it's"}), usageErr.Corrections[0].Command)
}

func TestFlagUsageError_RedactsSensitiveFlagValueInCorrection(t *testing.T) {
	cmd := newFlagTestCommand(t)
	cmd.Flags().String("token", "", "Grafana service account token")
	parseErr := parseFlagError(t, cmd, []string{"--formt", "json", "--token", "sekrit-value"})

	err := root.FlagUsageErrorForTest(cmd, parseErr, []string{"resources", "get", "--formt", "json", "--token", "sekrit-value"})

	usageErr := &fail.UsageError{}
	require.ErrorAs(t, err, &usageErr)
	require.Len(t, usageErr.Corrections, 1)
	assert.NotContains(t, usageErr.Corrections[0].Command, "sekrit-value")
	assert.Equal(t, cmdio.ShellCommand([]string{"gcx", "resources", "get", "--format", "json", "--token", "<redacted>"}), usageErr.Corrections[0].Command)
}

func TestFlagUsageError_RedactsSensitiveFlagValueWithEqualsSyntax(t *testing.T) {
	cmd := newFlagTestCommand(t)
	cmd.Flags().String("token", "", "Grafana service account token")
	parseErr := parseFlagError(t, cmd, []string{"--formt=json", "--token=sekrit-value"})

	err := root.FlagUsageErrorForTest(cmd, parseErr, []string{"resources", "get", "--formt=json", "--token=sekrit-value"})

	usageErr := &fail.UsageError{}
	require.ErrorAs(t, err, &usageErr)
	require.Len(t, usageErr.Corrections, 1)
	assert.NotContains(t, usageErr.Corrections[0].Command, "sekrit-value")
	assert.Equal(t, cmdio.ShellCommand([]string{"gcx", "resources", "get", "--format=json", "--token=<redacted>"}), usageErr.Corrections[0].Command)
}

func TestFlagUsageError_RedactsCloudTokenValueInCorrection(t *testing.T) {
	cmd := newFlagTestCommand(t)
	cmd.Flags().String("cloud-token", "", "Grafana Cloud API token")
	parseErr := parseFlagError(t, cmd, []string{"--formt", "json", "--cloud-token", "sekrit-value"})

	err := root.FlagUsageErrorForTest(cmd, parseErr, []string{"resources", "get", "--formt", "json", "--cloud-token", "sekrit-value"})

	usageErr := &fail.UsageError{}
	require.ErrorAs(t, err, &usageErr)
	require.Len(t, usageErr.Corrections, 1)
	assert.NotContains(t, usageErr.Corrections[0].Command, "sekrit-value")
	assert.Equal(t, cmdio.ShellCommand([]string{"gcx", "resources", "get", "--format", "json", "--cloud-token", "<redacted>"}), usageErr.Corrections[0].Command)
}

func TestFlagUsageError_MatchesInheritedFlags(t *testing.T) {
	cmd := newFlagTestCommand(t)
	parseErr := parseFlagError(t, cmd, []string{"--contxt", "dev"})

	err := root.FlagUsageErrorForTest(cmd, parseErr, []string{"resources", "get", "--contxt", "dev"})

	usageErr := &fail.UsageError{}
	require.ErrorAs(t, err, &usageErr)
	assert.Contains(t, usageErr.Suggestions, "Did you mean '--context'?")
	require.Len(t, usageErr.Corrections, 1)
	assert.Equal(t, "gcx resources get --context dev", usageErr.Corrections[0].Command)
	assert.Equal(t, "Config context to use", usageErr.Corrections[0].Hint)
}

func TestFlagUsageError_UnknownShorthandWrappedWithoutFuzzyMatch(t *testing.T) {
	cmd := newFlagTestCommand(t)
	parseErr := parseFlagError(t, cmd, []string{"-z"})

	err := root.FlagUsageErrorForTest(cmd, parseErr, []string{"resources", "get", "-z"})

	usageErr := &fail.UsageError{}
	require.ErrorAs(t, err, &usageErr)
	assert.Contains(t, usageErr.Message, `unknown shorthand flag: 'z' in -z for "gcx resources get"`)
	assert.Equal(t, []string{"Run 'gcx resources get --help' for full usage and examples"}, usageErr.Suggestions)
	assert.Empty(t, usageErr.Corrections)
}

func TestFlagUsageError_OtherFlagErrorsKeepUsageClassification(t *testing.T) {
	cmd := newFlagTestCommand(t)
	original := errors.New("flag needs an argument: --output")

	got := root.FlagUsageErrorForTest(cmd, original, nil)
	var usageErr *fail.UsageError
	require.ErrorAs(t, got, &usageErr)
	require.ErrorIs(t, got, original)
}

func TestRedactSensitiveValues(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want []string
	}{
		{
			name: "bare token flag redacted",
			args: []string{"login", "--token", "sekrit-value"},
			want: []string{"login", "--token", "<redacted>"},
		},
		{
			name: "equals syntax redacted",
			args: []string{"login", "--token=sekrit-value"},
			want: []string{"login", "--token=<redacted>"},
		},
		{
			name: "non-sensitive flags untouched",
			args: []string{"resources", "get", "--format", "json"},
			want: []string{"resources", "get", "--format", "json"},
		},
		{
			name: "other sensitive flags also redacted",
			args: []string{"--cloud-token", "cap", "--password", "hunter2", "--secret=abc", "--api-key", "xyz"},
			want: []string{"--cloud-token", "<redacted>", "--password", "<redacted>", "--secret=<redacted>", "--api-key", "<redacted>"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, root.RedactSensitiveValuesForTest(tt.args))
		})
	}
}

func TestSubstituteFlag(t *testing.T) {
	tests := []struct {
		name      string
		args      []string
		unknown   string
		candidate string
		want      []string
		ok        bool
	}{
		{
			name:      "bare flag",
			args:      []string{"get", "--formt", "json"},
			unknown:   "--formt",
			candidate: "--format",
			want:      []string{"get", "--format", "json"},
			ok:        true,
		},
		{
			name:      "equals value",
			args:      []string{"get", "--formt=json"},
			unknown:   "--formt",
			candidate: "--format",
			want:      []string{"get", "--format=json"},
			ok:        true,
		},
		{
			name:      "duplicate occurrences skip correction",
			args:      []string{"--formt", "a", "--formt", "b"},
			unknown:   "--formt",
			candidate: "--format",
			ok:        false,
		},
		{
			name:      "absent token",
			args:      []string{"get"},
			unknown:   "--formt",
			candidate: "--format",
			ok:        false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := root.SubstituteFlagForTest(tt.args, tt.unknown, tt.candidate)
			assert.Equal(t, tt.ok, ok)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestCorrectionsDoNotEchoConfigSetValues(t *testing.T) {
	for _, kind := range []string{"command", "ancestor command", "flag", "root flag", "root flag with ancestor typo"} {
		t.Run(kind, func(t *testing.T) {
			rootCmd := &cobra.Command{Use: "gcx"}
			rootCmd.PersistentFlags().String("output", "", "Output format")
			configCmd := &cobra.Command{Use: "config"}
			setCmd := &cobra.Command{Use: "set PROPERTY_NAME PROPERTY_VALUE", RunE: func(_ *cobra.Command, _ []string) error { return nil }}
			configCmd.AddCommand(setCmd)
			rootCmd.AddCommand(configCmd)
			const value = "config-credential-sentinel"
			var err error
			switch kind {
			case "command":
				err = root.ValidateArgs(rootCmd, []string{"config", "ste", "stacks.demo.grafana.token", value})
			case "ancestor command":
				err = root.ValidateArgs(rootCmd, []string{"confg", "set", "stacks.demo.grafana.token", value})
			case "flag":
				parseErr := parseFlagError(t, setCmd, []string{"--outpt", "json"})
				err = root.FlagUsageErrorForTest(setCmd, parseErr, []string{"config", "set", "stacks.demo.grafana.token", value, "--outpt", "json"})
			case "root flag", "root flag with ancestor typo":
				parseErr := parseFlagError(t, rootCmd, []string{"--outpt", "json"})
				ancestor := "config"
				if kind == "root flag with ancestor typo" {
					ancestor = "confg"
				}
				err = root.FlagUsageErrorForTest(rootCmd, parseErr, []string{"--outpt", "json", ancestor, "set", "stacks.demo.grafana.token", value})
			}
			var usage *fail.UsageError
			require.ErrorAs(t, err, &usage)
			assert.Empty(t, usage.Corrections)
			assert.NotContains(t, usage.Error(), value)
			for _, suggestion := range usage.Suggestions {
				assert.NotContains(t, suggestion, value)
			}
		})
	}
}

func TestCorrectionsRedactHeadersAndBodies(t *testing.T) {
	const header = "Authorization=Bearer synthetic-header-sentinel"
	const body = `{"secureJsonData":{"password":"synthetic-body-sentinel"}}`
	for _, flag := range []struct {
		name string
		args []string
	}{
		{"header", []string{"--header", header}},
		{"header equals", []string{"--header=" + header}},
		{"header shorthand", []string{"-H", header}},
		{"header shorthand equals", []string{"-H=" + header}},
		{"header shorthand attached", []string{"-H" + header}},
		{"header cluster", []string{"-vH" + header}},
		{"body", []string{"--data", body}},
		{"body equals", []string{"--data=" + body}},
		{"body shorthand", []string{"-d", body}},
		{"body shorthand equals", []string{"-d=" + body}},
		{"body shorthand attached", []string{"-d" + body}},
		{"repeated header", []string{"-H", header, "--header=" + header}},
	} {
		for _, kind := range []string{"flag", "command"} {
			t.Run(kind+"/"+flag.name, func(t *testing.T) {
				cmd := newFlagTestCommand(t)
				cmd.Flags().StringArrayP("header", "H", nil, "Request headers")
				cmd.Root().PersistentFlags().StringP("data", "d", "", "Request body")
				cmd.Root().PersistentFlags().BoolP("verbose", "v", false, "Verbose output")
				args := append([]string{"resources", "get"}, flag.args...)
				var err error
				if kind == "flag" {
					args = append(args, "--formt", "json")
					err = root.FlagUsageErrorForTest(cmd, parseFlagError(t, cmd, args[2:]), args)
				} else {
					args[1] = "gte"
					err = root.ValidateArgs(cmd.Root(), args)
				}
				var usage *fail.UsageError
				require.ErrorAs(t, err, &usage)
				require.NotEmpty(t, usage.Corrections)
				for _, correction := range usage.Corrections {
					assert.Contains(t, correction.Command, "<redacted>")
					assert.NotContains(t, correction.Command, "synthetic-header-sentinel")
					assert.NotContains(t, correction.Command, "synthetic-body-sentinel")
				}
				assert.NotContains(t, usage.Error(), "synthetic-header-sentinel")
				assert.NotContains(t, usage.Error(), "synthetic-body-sentinel")
				for _, suggestion := range usage.Suggestions {
					assert.NotContains(t, suggestion, "synthetic-header-sentinel")
					assert.NotContains(t, suggestion, "synthetic-body-sentinel")
				}
			})
		}
	}
}

func TestCorrectionsStripURLUserinfo(t *testing.T) {
	const rawURL = "https://example-user:example-password@example.test/path?id=1"
	const safeURL = "https://example.test/path?id=1"
	for _, tt := range []struct {
		name string
		args []string
		want []string
	}{
		{"positional", []string{rawURL}, []string{safeURL}},
		{"long flag", []string{"--server", rawURL}, []string{"--server", safeURL}},
		{"long equals", []string{"--server=" + rawURL}, []string{"--server=" + safeURL}},
		{"short flag", []string{"-s", rawURL}, []string{"-s", safeURL}},
		{"short equals", []string{"-s=" + rawURL}, []string{"-s=" + safeURL}},
		{"short attached", []string{"-s" + rawURL}, []string{"-s" + safeURL}},
		{"short cluster", []string{"-vs" + rawURL}, []string{"-vs" + safeURL}},
		{"URL without user information", []string{"--server", safeURL}, []string{"--server", safeURL}},
		{"unescaped slash", []string{"https://example-user:example-password/part@example.test"}, []string{"<redacted>"}},
		{"unescaped hash", []string{"--server", "https://example-user:example-password#part@example.test"}, []string{"--server", "<redacted>"}},
		{"unescaped question mark", []string{"--server=https://example-user:example-password?part@example.test"}, []string{"--server=<redacted>"}},
		{"unescaped space", []string{"-s", "https://example-user:example-password part@example.test"}, []string{"-s", "<redacted>"}},
		{"invalid percent escape", []string{"-s=https://example-user:example-password%zz@example.test"}, []string{"-s=<redacted>"}},
		{"no scheme", []string{"-sexample-user:example-password@example.test"}, []string{"-s<redacted>"}},
		{"network path with unescaped slash", []string{"//example-user/part@example.test"}, []string{"<redacted>"}},
		{"ambiguous at sign", []string{"https://example-user:part@part/example-password@example.test"}, []string{"<redacted>"}},
		{"escaped delimiters", []string{"https://example-user:example-password%2F%23%3F%20%25@example.test/path?id=1"}, []string{safeURL}},
		{"email address", []string{"demo@example.test"}, []string{"demo@example.test"}},
	} {
		for _, kind := range []string{"flag", "command"} {
			t.Run(kind+"/"+tt.name, func(t *testing.T) {
				cmd := newFlagTestCommand(t)
				cmd.Flags().StringP("server", "s", "", "Server URL")
				cmd.Flags().BoolP("verbose", "v", false, "Verbose output")
				args := append([]string{"resources", "get"}, tt.args...)
				want := append([]string{"gcx", "resources", "get"}, tt.want...)

				var err error
				if kind == "flag" {
					args = append(args, "--formt", "json")
					want = append(want, "--format", "json")
					err = root.FlagUsageErrorForTest(cmd, parseFlagError(t, cmd, args[2:]), args)
				} else {
					args[1] = "gte"
					err = root.ValidateArgs(cmd.Root(), args)
				}
				usage := asUsageError(t, err)
				require.Len(t, usage.Corrections, 1)
				assert.Equal(t, cmdio.ShellCommand(want), usage.Corrections[0].Command)
				assert.NotContains(t, usage.Error(), "example-user")
				assert.NotContains(t, usage.Error(), "example-password")
				for _, suggestion := range usage.Suggestions {
					assert.NotContains(t, suggestion, "example-user")
					assert.NotContains(t, suggestion, "example-password")
				}
			})
		}
	}
}
