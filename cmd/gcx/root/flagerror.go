package root

import (
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/grafana/gcx/cmd/gcx/fail"
	"github.com/grafana/gcx/internal/gcxerrors"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/suggest"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// flagUsageError enriches pflag unknown-flag errors with did-you-mean
// suggestions matched against the failing command's local and inherited
// flags, plus corrected invocations built from the original arguments.
// Other flag errors keep the shared usage-error handling.
func flagUsageError(cmd *cobra.Command, err error, invocationArgs []string) error {
	notExist, unknown := errors.AsType[*pflag.NotExistError](err)
	if !unknown {
		// Build the diagnostic from flag metadata, not the rejected value or
		// the conversion error, which may repeat the value as well.
		if invalid, ok := errors.AsType[*pflag.InvalidValueError](err); ok {
			flag := invalid.GetFlag()
			if renamed, ok := flag.Value.(*renamedFlag); ok {
				return fail.NewCommandUsageError(cmd, fmt.Sprintf("--%s has been renamed; use --%s instead", flag.Name, renamed.newName), err)
			}
			return fail.NewCommandUsageError(cmd, fmt.Sprintf("invalid value for --%s: expected %s", flag.Name, flag.Value.Type()), err)
		}
		if _, ok := errors.AsType[*pflag.InvalidSyntaxError](err); ok {
			return fail.NewCommandUsageError(cmd, "bad flag syntax: expected --name", err)
		}
		return commandUsageError(cmd, err)
	}

	var message string
	shorthand := notExist.GetSpecifiedShortnames() != ""
	if shorthand {
		message = fmt.Sprintf("unknown shorthand flag: %q", rune(notExist.GetSpecifiedName()[0]))
	} else {
		message = err.Error()
	}
	if cmd == nil {
		return fail.NewCommandUsageError(cmd, message, err)
	}
	suggestions := []string{}
	corrections := []gcxerrors.Correction{}
	// Fuzzy matching only makes sense for long flags; a mistyped shorthand
	// is a single character away from most valid shorthands.
	if !shorthand {
		unknown := "--" + notExist.GetSpecifiedName()
		for _, candidate := range suggest.Candidates(unknown, availableFlagNames(cmd)) {
			suggestions = append(suggestions, fmt.Sprintf("Did you mean '%s'?", candidate))
			correction := gcxerrors.Correction{Hint: flagUsageHint(cmd, candidate)}
			if corrected, ok := substituteFlag(invocationArgs, unknown, candidate); ok {
				if invocation, safe := correctionCommand(cmd, corrected); safe {
					correction.Command = invocation
					corrections = append(corrections, correction)
				}
			}
		}
	}

	commandPath := strings.TrimSpace(cmd.CommandPath())
	if commandPath != "" {
		message = fmt.Sprintf("%s for %q", message, commandPath)
		suggestions = append(suggestions, fmt.Sprintf("Run '%s --help' for full usage and examples", commandPath))
	}

	usage := fail.NewCommandUsageError(cmd, message, err)
	usage.Suggestions = suggestions
	usage.Corrections = corrections
	return usage
}

// availableFlagNames returns the "--name" tokens of the command's visible
// local and inherited flags.
func availableFlagNames(cmd *cobra.Command) []string {
	names := []string{}
	collect := func(f *pflag.Flag) {
		if f.Hidden {
			return
		}
		names = append(names, "--"+f.Name)
	}
	cmd.Flags().VisitAll(collect)
	cmd.InheritedFlags().VisitAll(collect)
	return names
}

// flagUsageHint returns the usage string of the named flag ("--name"),
// checked against both local and inherited flags.
func flagUsageHint(cmd *cobra.Command, name string) string {
	name = strings.TrimPrefix(name, "--")
	if f := cmd.Flags().Lookup(name); f != nil {
		return f.Usage
	}
	if f := cmd.InheritedFlags().Lookup(name); f != nil {
		return f.Usage
	}
	return ""
}

// substituteFlag replaces the unknown flag token with the candidate in a copy
// of the original invocation. It only substitutes when the token appears
// exactly once (as "--flag" or "--flag=value"); otherwise it reports false so
// no misleading correction is emitted.
func substituteFlag(args []string, unknown, candidate string) ([]string, bool) {
	matched := -1
	for i, arg := range args {
		if arg != unknown && !strings.HasPrefix(arg, unknown+"=") {
			continue
		}
		if matched != -1 {
			return nil, false
		}
		matched = i
	}
	if matched == -1 {
		return nil, false
	}

	corrected := make([]string, len(args))
	copy(corrected, args)
	corrected[matched] = candidate + strings.TrimPrefix(args[matched], unknown)
	return corrected, true
}

// sensitiveFlagNames holds long-flag names whose values must never be
// echoed back verbatim in a suggested correction, since they commonly carry
// secrets such as auth tokens, passwords, or API keys (e.g. `gcx login
// --token <value>`).
var sensitiveFlagNames = map[string]struct{}{ //nolint:gochecknoglobals // constant-like lookup table; no mutable state.
	"token":         {},
	"cloud-token":   {},
	"password":      {},
	"secret":        {},
	"client-secret": {},
	"api-key":       {},
	"header":        {},
	"data":          {},
}

// redactSensitiveValues returns a copy with known sensitive flag values
// replaced by "<redacted>". It also removes user information from URLs.
func redactSensitiveValues(cmd *cobra.Command, args []string) []string {
	redacted := make([]string, len(args))
	redactNext := false
	for i, arg := range args {
		if redactNext {
			redacted[i] = "<redacted>"
			redactNext = false
			continue
		}
		prefix, name := flagValuePrefix(cmd, arg)
		switch _, sensitive := sensitiveFlagNames[name]; {
		case !sensitive:
			redacted[i] = prefix + withoutURLUserinfo(arg[len(prefix):])
		case len(prefix) < len(arg):
			redacted[i] = prefix + "<redacted>"
		default:
			redacted[i] = arg
			redactNext = !strings.HasSuffix(prefix, "=")
		}
	}
	return redacted
}

// flagValuePrefix returns the part before a flag value and the long flag
// name. For shorthand clusters it finds the first flag that takes a value.
func flagValuePrefix(cmd *cobra.Command, arg string) (string, string) {
	if name, ok := strings.CutPrefix(arg, "--"); ok {
		name, _, hasEquals := strings.Cut(name, "=")
		prefix := "--" + name
		if hasEquals {
			prefix += "="
		}
		return prefix, name
	}
	if cmd != nil && strings.HasPrefix(arg, "-") {
		for i := 1; i < len(arg); i++ {
			flag := cmd.Flags().ShorthandLookup(arg[i : i+1])
			if flag == nil {
				flag = cmd.InheritedFlags().ShorthandLookup(arg[i : i+1])
			}
			if flag == nil {
				break
			}
			end := i + 1
			if end < len(arg) && arg[end] == '=' {
				return arg[:end+1], flag.Name
			}
			if flag.NoOptDefVal == "" {
				return arg[:end], flag.Name
			}
		}
	}
	return "", ""
}

func withoutURLUserinfo(value string) string {
	beforeAt, _, hasAt := strings.CutLast(value, "@")
	if !hasAt {
		return value
	}
	u, err := url.Parse(value)
	if err == nil && u.User != nil {
		u.User = nil
		if sanitized := u.String(); !strings.Contains(sanitized, "@") {
			return sanitized
		}
	}
	// A delimiter in user information can make the parser treat credentials
	// as a path, query, fragment, or opaque value. Redact the whole value
	// when it can be a URL and we cannot safely isolate its user information.
	if strings.Contains(beforeAt, ":") || strings.HasPrefix(value, "//") {
		return "<redacted>"
	}
	return value
}

// correctionCommand omits config invocations because positional values can
// contain credentials. Other commands redact known credential flags and URLs.
func correctionCommand(cmd *cobra.Command, args []string) (string, bool) {
	for scope := cmd; scope.Parent() != nil; scope = scope.Parent() {
		if scope.Name() == "config" && scope.Parent() == cmd.Root() {
			return "", false
		}
	}
	// A root flag failure can leave the target command unresolved.
	if cmd == cmd.Root() {
		return "", false
	}
	rootName := strings.Fields(cmd.CommandPath())[0]
	return cmdio.ShellCommand(append([]string{rootName}, redactSensitiveValues(cmd, args)...)), true
}
