package root

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/grafana/gcx/cmd/gcx/fail"
	"github.com/grafana/gcx/internal/agent"
	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/gcx/internal/suggest"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// NeedsArgValidation reports whether args may need [ValidateArgs]. Cobra
// dispatches with Find, which parses no flags, so when Find already resolves
// args to a runnable command in the execution tree, Cobra runs that command
// and there is no group command whose stray arguments ValidateArgs could
// reject. Checking this first lets callers skip building the separate
// validation tree, which is most of a short command's startup.
func NeedsArgValidation(rootCmd *cobra.Command, args []string) bool {
	cmd, _, err := rootCmd.Find(args)
	return err != nil || !cmd.Runnable()
}

// ValidateArgs detects stray positional arguments on non-runnable group
// commands and converts them into a local unknown-command usage error.
//
// The passed command tree may be mutated during validation because Cobra flag
// parsing updates flag state. Callers that will execute the command afterwards
// should validate against a separate command instance.
func ValidateArgs(rootCmd *cobra.Command, args []string) error {
	if rootCmd == nil {
		return nil
	}

	trimmedArgs, ok := trimLeadingRootFlags(rootCmd, args)
	if !ok {
		return nil
	}

	// Cobra registers its hidden shell-completion helpers lazily inside
	// ExecuteC, so they are absent from the command tree at validation time.
	// Let them through to Cobra's normal dispatch.
	if len(trimmedArgs) > 0 {
		switch trimmedArgs[0] {
		case cobra.ShellCompRequestCmd, cobra.ShellCompNoDescRequestCmd:
			return nil
		}
	}

	cmd, remaining, ok := traverseArgs(rootCmd, trimmedArgs)
	if !ok || cmd == nil {
		return nil
	}

	if cmd.Runnable() || !cmd.HasAvailableSubCommands() {
		return nil
	}

	parseErr := cmd.ParseFlags(remaining)
	var unknown string
	if parseErr == nil {
		positionals := cmd.Flags().Args()
		if len(positionals) == 0 {
			return nil
		}
		unknown = positionals[0]
	} else {
		// A leaf flag can prevent the group from parsing its arguments.
		// Report the first token that could be a subcommand: an unknown
		// subcommand is the real problem, not the leaf flag.
		unknown = firstGroupPositional(cmd, remaining)
		if unknown == "" {
			return nil
		}
	}
	candidates := subcommandCandidates(cmd, unknown)
	// Cobra adds the help flag only when it executes, so pflag reports help
	// as an error here. Show Cobra's help unless a typo correction helps more.
	if errors.Is(parseErr, pflag.ErrHelp) && len(candidates) == 0 {
		return nil
	}

	suggestions := []string{}
	corrections := []gcxerrors.Correction{}
	for _, sub := range candidates {
		if corrected, ok := substituteCommand(args, unknown, sub.Name()); ok {
			invocation, safe := correctionCommand(sub, corrected)
			if !safe {
				continue
			}
			// Cobra dispatches with Find. Skip a correction that Find would
			// not resolve to the suggested command, such as one that has a
			// shorthand bundle with a value before the command.
			if found, _, err := rootCmd.Find(corrected); err != nil || !isSameOrDescendant(found, sub) {
				continue
			}
			suggestions = append(suggestions, fmt.Sprintf("Did you mean '%s'?", invocation))
			corrections = append(corrections, gcxerrors.Correction{
				Command: invocation,
				Hint:    sub.Annotations[agent.AnnotationLLMHint],
			})
		}
	}

	commandPath := strings.TrimSpace(cmd.CommandPath())
	if commandPath != "" {
		if len(corrections) == 0 {
			for _, name := range cmd.SuggestionsFor(unknown) {
				suggestions = append(suggestions, fmt.Sprintf("Did you mean '%s %s'?", commandPath, name))
			}
		}
		suggestions = append(suggestions, fmt.Sprintf("Run '%s --help' for full usage and examples", commandPath))
	}

	return &fail.UsageError{
		Message:     formatUnknownGroupCommand(cmd, unknown, candidates),
		Suggestions: suggestions,
		Corrections: corrections,
	}
}

// firstGroupPositional follows Cobra's rule for a flag the group cannot
// resolve. A long flag or single shorthand with no equals sign takes the
// next token unless the group knows it has a value when used on its own.
//
// It returns "" for a flag the group does not know in three cases, and Cobra's
// flag error then describes the problem better:
//   - No command defines it, so the next token may be a value of another flag.
//   - A subcommand defines it as a boolean. Cobra cannot run a leaf's boolean
//     flag put before the leaf's name.
//   - Its apparent value looks like a flag, so a value is most likely
//     missing and the token after it may belong to another flag.
func firstGroupPositional(cmd *cobra.Command, args []string) string {
	flags := cmd.Flags()
	for i := 0; i < len(args); i++ {
		arg := args[i]
		var lookup func(*pflag.FlagSet) *pflag.Flag
		switch {
		case arg == "--":
			return ""
		case strings.HasPrefix(arg, "--") && !strings.Contains(arg, "="):
			lookup = func(fs *pflag.FlagSet) *pflag.Flag { return fs.Lookup(arg[2:]) }
		case strings.HasPrefix(arg, "-") && len(arg) == 2:
			lookup = func(fs *pflag.FlagSet) *pflag.Flag { return fs.ShorthandLookup(arg[1:]) }
		case !strings.HasPrefix(arg, "-"):
			// A command the group has is not unknown, so there is nothing to
			// report. This happens when a flag value Cobra cannot skip hides it.
			if isSubcommandName(cmd, arg) {
				return ""
			}
			return arg
		case !strings.HasPrefix(arg, "--") && !strings.Contains(arg, "="):
			takesNext, known := bundleTakesNext(cmd, arg[1:])
			if !known {
				return ""
			}
			if takesNext {
				if valueLooksLikeFlag(args, i+1) {
					return ""
				}
				i++
			}
			continue
		default:
			continue
		}
		if flag := lookup(flags); flag != nil {
			if flag.NoOptDefVal == "" {
				if valueLooksLikeFlag(args, i+1) {
					return ""
				}
				i++
			}
			continue
		}
		// No command defines the flag, so its next token is not a value
		// we can trust. Cobra's unknown flag error is the accurate one, and
		// the token could be a secret that belongs to another flag.
		known, hasBool := descendantFlag(cmd, lookup)
		if !known || hasBool {
			return ""
		}
		if i+1 < len(args) {
			if valueLooksLikeFlag(args, i+1) {
				return ""
			}
			i++
		}
	}
	return ""
}

// bundleTakesNext follows pflag for a shorthand bundle such as -vo. The first
// letter that takes a value uses the rest of the bundle, or the next token
// when it is the last letter. It returns whether the bundle takes the next
// token, and false as the second value when it cannot tell what the bundle
// uses. A letter the group does not define counts only when every descendant
// that defines it takes a value.
func bundleTakesNext(cmd *cobra.Command, letters string) (bool, bool) {
	flags := cmd.Flags()
	for j := range len(letters) {
		letter := letters[j : j+1]
		flag := flags.ShorthandLookup(letter)
		if flag == nil {
			known, hasBool := descendantFlag(cmd, func(fs *pflag.FlagSet) *pflag.Flag { return fs.ShorthandLookup(letter) })
			if !known || hasBool {
				return false, false
			}
			return j == len(letters)-1, true
		}
		if flag.NoOptDefVal == "" {
			return j == len(letters)-1, true
		}
	}
	return false, true
}

// descendantFlag reports whether any descendant command defines the flag, and
// whether any such definition takes no value on its own.
func descendantFlag(cmd *cobra.Command, lookup func(*pflag.FlagSet) *pflag.Flag) (bool, bool) {
	known, hasBool := false, false
	for _, sub := range cmd.Commands() {
		for _, fs := range []*pflag.FlagSet{sub.Flags(), sub.PersistentFlags()} {
			if flag := lookup(fs); flag != nil {
				known = true
				hasBool = hasBool || flag.NoOptDefVal != ""
			}
		}
		subKnown, subBool := descendantFlag(sub, lookup)
		known = known || subKnown
		hasBool = hasBool || subBool
	}
	return known, hasBool
}

// valueLooksLikeFlag reports whether the token at index is a flag. pflag
// would take it as the value of the flag before it, but a missing value is
// more likely, and the token after it may belong to another flag.
func valueLooksLikeFlag(args []string, index int) bool {
	return index < len(args) && len(args[index]) > 1 && strings.HasPrefix(args[index], "-")
}

func isSameOrDescendant(cmd, ancestor *cobra.Command) bool {
	for c := cmd; c != nil; c = c.Parent() {
		if c == ancestor {
			return true
		}
	}
	return false
}

func isSubcommandName(cmd *cobra.Command, name string) bool {
	for _, sub := range cmd.Commands() {
		if sub.IsAvailableCommand() && (sub.Name() == name || sub.HasAlias(name)) {
			return true
		}
	}
	return false
}

// substituteCommand preserves every explicit flag and positional argument.
// If the typo occurs more than once, its location is ambiguous and no
// complete correction is emitted.
func substituteCommand(args []string, unknown, candidate string) ([]string, bool) {
	index := -1
	for i, arg := range args {
		if arg != unknown {
			continue
		}
		if index >= 0 {
			return nil, false
		}
		index = i
	}
	if index < 0 {
		return nil, false
	}
	corrected := append([]string(nil), args...)
	corrected[index] = candidate
	return corrected, true
}

// subcommandCandidates fuzzy-matches an unknown token against the group's
// available subcommand names and aliases, returning the matched subcommands
// best-first (deduplicated when a name and alias hit the same command).
func subcommandCandidates(cmd *cobra.Command, unknown string) []*cobra.Command {
	vocabulary := []string{}
	byToken := map[string]*cobra.Command{}
	for _, sub := range cmd.Commands() {
		if !sub.IsAvailableCommand() || sub.Name() == "help" {
			continue
		}
		for _, token := range append([]string{sub.Name()}, sub.Aliases...) {
			vocabulary = append(vocabulary, token)
			byToken[strings.ToLower(token)] = sub
		}
	}

	candidates := []*cobra.Command{}
	seen := map[*cobra.Command]bool{}
	for _, token := range suggest.Candidates(unknown, vocabulary) {
		sub := byToken[strings.ToLower(token)]
		if sub == nil || seen[sub] {
			continue
		}
		seen[sub] = true
		candidates = append(candidates, sub)
	}
	return candidates
}

func trimLeadingRootFlags(rootCmd *cobra.Command, args []string) ([]string, bool) {
	fs := pflag.NewFlagSet(rootCmd.Name(), pflag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.SetInterspersed(false)
	fs.AddFlagSet(rootCmd.PersistentFlags())
	fs.AddFlagSet(rootCmd.Flags())
	// Cobra resolves the command before parsing flags, so a child-local flag
	// such as --config is also valid before that child's command name.
	if cmd, _, _ := rootCmd.Find(args); cmd != nil {
		fs.AddFlagSet(cmd.InheritedFlags())
		fs.AddFlagSet(cmd.Flags())
		fs.AddFlagSet(cmd.PersistentFlags())
	}

	if err := fs.Parse(args); err != nil {
		return nil, false
	}

	return fs.Args(), true
}

func commandUsageError(cmd *cobra.Command, err error) error {
	if _, ok := errors.AsType[*fail.UsageError](err); ok {
		return err
	}
	return fail.NewCommandUsageError(cmd, "", err)
}

// Cobra positional validators report invocation errors before RunE. Wrap them
// centrally so argument and flag parsing failures share the usage exit code.
func wrapArgumentErrors(cmd *cobra.Command) {
	if validate := cmd.Args; validate != nil {
		cmd.Args = func(cmd *cobra.Command, args []string) error {
			if err := validate(cmd, args); err != nil {
				return commandUsageError(cmd, err)
			}
			return nil
		}
	}
	for _, child := range cmd.Commands() {
		wrapArgumentErrors(child)
	}
}

func traverseArgs(rootCmd *cobra.Command, args []string) (*cobra.Command, []string, bool) {
	cmd, remaining, err := rootCmd.Traverse(args)
	return cmd, remaining, err == nil
}

func formatUnknownGroupCommand(cmd *cobra.Command, unknown string, candidates []*cobra.Command) string {
	var b strings.Builder
	fmt.Fprintf(&b, "unknown command %q for %q\n\n", unknown, cmd.CommandPath())
	fmt.Fprintln(&b, "Usage:")
	fmt.Fprintf(&b, "  %s <command>", cmd.CommandPath())
	if cmd.HasAvailableLocalFlags() || cmd.HasAvailableInheritedFlags() {
		fmt.Fprint(&b, " [flags]")
	}
	fmt.Fprintln(&b)

	if len(candidates) > 0 {
		fmt.Fprintln(&b)
		fmt.Fprintln(&b, "Did you mean this?")
		for _, sub := range candidates {
			fmt.Fprintf(&b, "  %s\n", sub.Name())
		}
	}

	if cmd.HasAvailableSubCommands() {
		fmt.Fprintln(&b)
		fmt.Fprintln(&b, "Available Commands:")
		width := 16
		for _, sub := range cmd.Commands() {
			if sub.IsAvailableCommand() && sub.Name() != "help" && len(sub.Name()) > width {
				width = len(sub.Name())
			}
		}
		for _, sub := range cmd.Commands() {
			if !sub.IsAvailableCommand() || sub.Name() == "help" {
				continue
			}
			fmt.Fprintf(&b, "  %-*s %s\n", width, sub.Name(), sub.Short)
		}
	}

	return strings.TrimRight(b.String(), "\n")
}
