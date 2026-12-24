package root

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// parseFailureTestTree builds gcx-shaped commands with flags:
// root (--context string, --agent bool) > dashboards > {search, get (--format)},
// plus completion > zsh and version.
func parseFailureTestTree() *cobra.Command {
	rootCmd := &cobra.Command{
		Use:         "gcx",
		Annotations: map[string]string{cobra.CommandDisplayNameAnnotation: "gcx"},
	}
	rootCmd.PersistentFlags().String("context", "", "")
	rootCmd.PersistentFlags().Bool("agent", false, "")

	dashboards := &cobra.Command{Use: "dashboards"}
	search := &cobra.Command{Use: "search", Run: func(*cobra.Command, []string) {}}
	get := &cobra.Command{Use: "get", Run: func(*cobra.Command, []string) {}}
	get.Flags().String("format", "", "")
	dashboards.AddCommand(search, get)
	rootCmd.AddCommand(dashboards)

	completion := &cobra.Command{Use: "completion"}
	completion.AddCommand(&cobra.Command{Use: "zsh", Run: func(*cobra.Command, []string) {}})
	rootCmd.AddCommand(completion)
	rootCmd.AddCommand(&cobra.Command{Use: "version", Run: func(*cobra.Command, []string) {}})

	return rootCmd
}

// TestParseFailureTelemetryInfo_GoldenPII is the golden PII test required by
// the usage-stats design: it pins down exactly what leaves the process for
// each parse failure shape - truncation of attempted_command, the
// command-shape filter, and distance preservation for redacted tokens.
func TestParseFailureTelemetryInfo_GoldenPII(t *testing.T) {
	// Point config discovery at an empty dir so a real user config (whose
	// context names are redacted) can never change what these cases emit.
	t.Setenv(config.ConfigFileEnvVar, filepath.Join(t.TempDir(), "no-config.yaml"))

	tests := []struct {
		name     string
		args     []string
		suppress bool
		want     ParseFailure
	}{
		{
			name: "typo at root",
			args: []string{"dashbords"},
			want: ParseFailure{
				Kind: parseErrorUnknownCommand, Parent: "", Token: "dashbords",
				Attempted: "dashbords", Nearest: "dashboards", Distance: 1,
			},
		},
		{
			name: "typo under a group",
			args: []string{"dashboards", "serch"},
			want: ParseFailure{
				Kind: parseErrorUnknownCommand, Parent: "dashboards", Token: "serch",
				Attempted: "dashboards serch", Nearest: "search", Distance: 1,
			},
		},
		{
			name: "novel top-level guess is counted but redacted",
			args: []string{"deploy"},
			want: ParseFailure{
				Kind: parseErrorUnknownCommand, Parent: "", Token: redactedToken,
				Attempted: redactedToken, Nearest: "", Distance: -1,
			},
		},
		{
			name: "resource name in command position is redacted",
			args: []string{"dashboards", "checkout-api"},
			want: ParseFailure{
				Kind: parseErrorUnknownCommand, Parent: "dashboards", Token: redactedToken,
				Attempted: "dashboards " + redactedToken, Nearest: "", Distance: -1,
			},
		},
		{
			name: "attempted command truncated at the unknown token",
			args: []string{"dashboards", "serch", "my-secret-dashboard", "--name", "hunter2"},
			want: ParseFailure{
				Kind: parseErrorUnknownCommand, Parent: "dashboards", Token: "serch",
				Attempted: "dashboards serch", Nearest: "search", Distance: 1,
			},
		},
		{
			name: "flag value never mistaken for the token",
			args: []string{"--context", "prod-stack", "dashbords"},
			want: ParseFailure{
				Kind: parseErrorUnknownCommand, Parent: "", Token: "dashbords",
				Attempted: "dashbords", Nearest: "dashboards", Distance: 1,
			},
		},
		{
			name: "unknown flag value consumed conservatively",
			args: []string{"--tokn", "secret-value", "dashboards"},
			want: ParseFailure{
				Kind: parseErrorInvalidArgs, Parent: "dashboards",
				Attempted: "dashboards", Distance: -1,
			},
		},
		{
			name: "uuid token redacted",
			args: []string{"4f3a2b1c-9d0e-4a7b-8c6d-1e2f3a4b5c6d"},
			want: ParseFailure{
				Kind: parseErrorUnknownCommand, Parent: "", Token: redactedToken,
				Attempted: redactedToken, Nearest: "", Distance: -1,
			},
		},
		{
			name: "url token redacted",
			args: []string{"https://user:pass@example.com/secret"},
			want: ParseFailure{
				Kind: parseErrorUnknownCommand, Parent: "", Token: redactedToken,
				Attempted: redactedToken, Nearest: "", Distance: -1,
			},
		},
		{
			name: "secret-looking token redacted",
			args: []string{"MyToken123"},
			want: ParseFailure{
				Kind: parseErrorUnknownCommand, Parent: "", Token: redactedToken,
				Attempted: redactedToken, Nearest: "", Distance: -1,
			},
		},
		{
			name: "distance preserved when the token is redacted",
			args: []string{"dashboards", "Serch"},
			want: ParseFailure{
				Kind: parseErrorUnknownCommand, Parent: "dashboards", Token: redactedToken,
				Attempted: "dashboards " + redactedToken, Nearest: "search", Distance: 1,
			},
		},
		{
			name: "positionals on a runnable command are values, not tokens",
			args: []string{"dashboards", "get", "my-secret-dashboard", "extra"},
			want: ParseFailure{
				Kind: parseErrorInvalidArgs, Parent: "dashboards get",
				Attempted: "dashboards get", Distance: -1,
			},
		},
		{
			name: "double dash ends command traversal",
			args: []string{"dashboards", "--", "hunter2"},
			want: ParseFailure{
				Kind: parseErrorInvalidArgs, Parent: "dashboards",
				Attempted: "dashboards", Distance: -1,
			},
		},
		{
			name:     "parse errors under completion stay suppressed",
			args:     []string{"completion", "bogus"},
			suppress: true,
		},
		{
			name:     "parse errors under version stay suppressed",
			args:     []string{"version", "extra"},
			suppress: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			info := parseFailureTelemetryInfo(parseFailureTestTree(), tt.args, nil)

			if tt.suppress {
				assert.True(t, info.Suppress)
				return
			}
			require.NotNil(t, info.ParseError)
			assert.Equal(t, tt.want, *info.ParseError)
			assert.Equal(t, tt.want.Parent, info.Command)

			// Nothing that looks like a value may survive into any field.
			serialized := fmt.Sprintf("%+v", *info.ParseError)
			for _, secret := range []string{"hunter2", "my-secret-dashboard", "prod-stack", "secret-value", "MyToken123", "4f3a2b1c", "example.com", "checkout-api"} {
				assert.NotContains(t, serialized, secret)
			}
		})
	}
}

// A name of one of the user's own contexts or stacks is command-shaped but
// identifying - it reaches command position when arguments are misplaced - so
// it must be redacted even when it is a near miss of a real command. Every
// source gcx resolves names from counts, and an unreadable config fails closed.
func TestParseFailureRedactsConfiguredNames(t *testing.T) {
	dir := t.TempDir()
	write := func(name, contents string) string {
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, []byte(contents), 0o600))
		return path
	}
	layered := write("config.yaml", "version: 1\nstacks:\n  s1:\n    grafana:\n      server: https://versio.grafana.net\ncontexts:\n  dashbord:\n    stack: s1\ncurrent-context: dashbord\n")
	explicit := write("other.yaml", "version: 1\ncontexts:\n  dashboardz: {}\ncurrent-context: dashboardz\n")
	unreadable := write("newer.yaml", "version: 1\nstacks:\n  s1:\n    unknown-field: x\n")
	t.Setenv(config.ConfigFileEnvVar, layered)
	t.Setenv("GRAFANA_CLOUD_STACK", "completio")
	t.Setenv("GRAFANA_SERVER", "https://versin.grafana.net")

	for _, args := range [][]string{
		{"dashbord"},                         // context name
		{"versio"},                           // stack slug derived from grafana.server
		{"completio"},                        // GRAFANA_CLOUD_STACK
		{"versin"},                           // slug derived from GRAFANA_SERVER
		{"--config", explicit, "dashboardz"}, // context in the --config file
		{"--config=" + explicit, "dashboardz"},
	} {
		info := parseFailureTelemetryInfo(parseFailureTestTree(), args, nil)
		require.NotNil(t, info.ParseError, args)
		assert.Equal(t, redactedToken, info.ParseError.Token, args)
		assert.NotEmpty(t, info.ParseError.Nearest, "%v must be a near miss so only the name check redacts it", args)
	}

	rootCmd := parseFailureTestTree()
	dashboards, _, err := rootCmd.Find([]string{"dashboards"})
	require.NoError(t, err)
	info := flagFailureTelemetryInfo(&flagParseError{cmd: dashboards, err: pflagError(t, "--dashbord")}, "")
	require.NotNil(t, info.ParseError)
	assert.Equal(t, redactedToken, info.ParseError.Flags, "configured names are redacted in flag position too")

	// An unrelated near miss still comes through raw.
	info = parseFailureTelemetryInfo(parseFailureTestTree(), []string{"dashbords"}, nil)
	require.NotNil(t, info.ParseError)
	assert.Equal(t, "dashbords", info.ParseError.Token)

	t.Setenv(config.ConfigFileEnvVar, unreadable)
	info = parseFailureTelemetryInfo(parseFailureTestTree(), []string{"dashbords"}, nil)
	require.NotNil(t, info.ParseError)
	assert.Equal(t, redactedToken, info.ParseError.Token, "a config that can't be decoded redacts every name")
}

// pflagError returns the error pflag reports for args, as cobra hands it to
// the flag-error hook.
func pflagError(t *testing.T, args ...string) error {
	t.Helper()
	fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Int("limit", 0, "")
	err := fs.Parse(args)
	require.Error(t, err)
	return err
}

// The flag-error hook wraps the usage error built by flagUsageError, so the
// classification must still reach the pflag error through Unwrap.
func TestFlagFailureTelemetryInfoThroughUsageError(t *testing.T) {
	rootCmd := parseFailureTestTree()
	get, _, err := rootCmd.Find([]string{"dashboards", "get"})
	require.NoError(t, err)

	unknown := &flagParseError{cmd: get, err: flagUsageError(get, pflagError(t, "--frmat=json"), []string{"dashboards", "get", "--frmat=json"})}
	info := flagFailureTelemetryInfo(unknown, "")
	require.NotNil(t, info.ParseError)
	assert.Equal(t, parseErrorUnknownFlag, info.ParseError.Kind)
	assert.Equal(t, "frmat", info.ParseError.Flags)

	invalid := &flagParseError{cmd: get, err: flagUsageError(get, pflagError(t, "--limit=abc"), nil)}
	info = flagFailureTelemetryInfo(invalid, "")
	require.NotNil(t, info.ParseError)
	assert.Equal(t, parseErrorInvalidArgs, info.ParseError.Kind)
}

func TestFlagFailureTelemetryInfo(t *testing.T) {
	rootCmd := parseFailureTestTree()
	dashboards, _, err := rootCmd.Find([]string{"dashboards"})
	require.NoError(t, err)
	get, _, err := rootCmd.Find([]string{"dashboards", "get"})
	require.NoError(t, err)
	version, _, err := rootCmd.Find([]string{"version"})
	require.NoError(t, err)

	tests := []struct {
		name     string
		cmd      *cobra.Command
		err      error
		suppress bool
		want     ParseFailure
	}{
		{
			name: "unknown flag with a near match",
			cmd:  get,
			err:  pflagError(t, "--frmat=json"),
			want: ParseFailure{
				Kind: parseErrorUnknownFlag, Parent: "dashboards get",
				Attempted: "dashboards get", Flags: "frmat", Nearest: "format", Distance: 1,
			},
		},
		{
			name: "unknown shorthand flag keeps its dash and gets no near match",
			cmd:  get,
			err:  pflagError(t, "-fv"),
			want: ParseFailure{
				Kind: parseErrorUnknownFlag, Parent: "dashboards get",
				Attempted: "dashboards get", Flags: "-f", Nearest: "", Distance: -1,
			},
		},
		{
			name: "unknown flag name failing the shape filter is redacted",
			cmd:  dashboards,
			err:  pflagError(t, "--https://example.com/secret"),
			want: ParseFailure{
				Kind: parseErrorUnknownFlag, Parent: "dashboards",
				Attempted: "dashboards", Flags: redactedToken, Nearest: "", Distance: -1,
			},
		},
		{
			name: "flag errors embedding values record nothing from the message",
			cmd:  get,
			err:  pflagError(t, "--limit=hunter2"),
			want: ParseFailure{
				Kind: parseErrorInvalidArgs, Parent: "dashboards get",
				Attempted: "dashboards get", Distance: -1,
			},
		},
		{
			name:     "flag failures on suppressed commands stay suppressed",
			cmd:      version,
			err:      pflagError(t, "--bogus"),
			suppress: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			info := flagFailureTelemetryInfo(&flagParseError{cmd: tt.cmd, err: tt.err}, "")

			if tt.suppress {
				assert.True(t, info.Suppress)
				return
			}
			require.NotNil(t, info.ParseError)
			assert.Equal(t, tt.want, *info.ParseError)
			serialized := fmt.Sprintf("%+v", *info.ParseError)
			assert.NotContains(t, serialized, "hunter2")
			assert.NotContains(t, serialized, "example.com")
		})
	}
}

func TestFilterCommandToken(t *testing.T) {
	tests := []struct {
		token string
		want  string
	}{
		// Command-shaped tokens pass through.
		{"serch", "serch"},
		{"deploy", "deploy"},
		{"logs-tail", "logs-tail"},
		{"instrumentation", "instrumentation"},
		{"a", "a"},
		// Shape violations are redacted.
		{"Dashboards", redactedToken},                           // uppercase
		{"my_secret", redactedToken},                            // underscore
		{"abc123", redactedToken},                               // digits
		{"a-b-c", redactedToken},                                // more than one hyphen
		{"-dash", redactedToken},                                // leading hyphen
		{"", redactedToken},                                     // empty
		{"supercalifragilistical", redactedToken},               // longer than 20
		{"some-uuid-looking-token-4f3a2b1c", redactedToken},     // digits, hyphens, length
		{"4f3a2b1c-9d0e-4a7b-8c6d-1e2f3a4b5c6d", redactedToken}, // UUID
		{"https://example.com", redactedToken},                  // URL
		{"10.0.0.1", redactedToken},                             // IP
		{"qwmzkxvbjfhdpl", redactedToken},                       // high entropy: 14 distinct chars
	}

	for _, tt := range tests {
		t.Run(tt.token, func(t *testing.T) {
			assert.Equal(t, tt.want, filterCommandToken(tt.token))
		})
	}
}

func TestUnknownFlagName(t *testing.T) {
	tests := []struct {
		args      []string
		want      string
		shorthand bool
		ok        bool
	}{
		{[]string{"--frmat"}, "frmat", false, true},
		{[]string{"--frmat=secret"}, "frmat", false, true},
		{[]string{"-qv"}, "q", true, true},
		{[]string{"--limit"}, "", false, false},
		{[]string{"--limit=secret"}, "", false, false},
	}

	for _, tt := range tests {
		t.Run(fmt.Sprint(tt.args), func(t *testing.T) {
			name, shorthand, ok := unknownFlagName(pflagError(t, tt.args...))
			assert.Equal(t, tt.ok, ok)
			assert.Equal(t, tt.want, name)
			assert.Equal(t, tt.shorthand, shorthand)
		})
	}
}

func TestLevenshtein(t *testing.T) {
	tests := []struct {
		a, b string
		want int
	}{
		{"", "", 0},
		{"serch", "search", 1},
		{"dashbords", "dashboards", 1},
		{"resourcse", "resources", 2},
		{"deploy", "dashboards", 8},
	}

	for _, tt := range tests {
		assert.Equal(t, tt.want, levenshtein(tt.a, tt.b), "%s vs %s", tt.a, tt.b)
	}
}

func TestFlagErrorHookKeepsSuggestionsAndParseTelemetry(t *testing.T) {
	t.Setenv(config.ConfigFileEnvVar, filepath.Join(t.TempDir(), "no-config.yaml"))
	rootCmd := newCommand("test", nil)
	rootCmd.Use = "gcx"
	leaf := &cobra.Command{Use: "parse-probe", Run: func(*cobra.Command, []string) {}}
	leaf.Flags().String("format", "", "Output format")
	rootCmd.AddCommand(leaf)
	parseErr := leaf.ParseFlags([]string{"--formt", "json"})
	require.Error(t, parseErr)
	err := rootCmd.FlagErrorFunc()(leaf, parseErr)
	var usageErr *gcxerrors.UsageError
	require.ErrorAs(t, err, &usageErr)
	assert.Contains(t, usageErr.Suggestions, "Did you mean '--format'?")
	var flagErr *flagParseError
	require.ErrorAs(t, err, &flagErr)
	assert.Same(t, leaf, flagErr.cmd)
	info := parseFailureTelemetryInfo(rootCmd, []string{"parse-probe", "--formt", "json"}, err)
	require.NotNil(t, info.ParseError)
	assert.Equal(t, ParseFailure{
		Kind: parseErrorUnknownFlag, Parent: "parse-probe", Attempted: "parse-probe",
		Flags: "formt", Nearest: "format", Distance: 1,
	}, *info.ParseError)
}
