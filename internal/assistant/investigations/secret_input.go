package investigations

import (
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/spf13/pflag"
	"golang.org/x/term"
)

// maxSecretInputBytes bounds what a --*-file or --*-env value can supply.
const maxSecretInputBytes = 64 * 1024

// stdinIsTerminal reports whether r is an interactive terminal. Reading a
// secret from one would echo it into the scrollback. It is a variable so
// tests can stand in for a terminal.
var stdinIsTerminal = func(r io.Reader) bool { //nolint:gochecknoglobals // test seam
	f, ok := r.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}

// secretInput binds the flags that supply one write-only value: NAME-file
// (a path, or - for standard input) and NAME-env (an environment variable
// name), so the value stays out of shell history and process listings. An
// inline NAME flag is offered only for values that are not credentials, and
// clear-NAME only where the API can remove a saved value.
type secretInput struct {
	name        string // flag base name, e.g. "signing-secret"
	label       string // words for messages, e.g. "signing secret"
	inline      bool
	clearable   bool
	usagePrefix string // e.g. "[experimental] " on a stable command
	inlineValue string
	file        string
	env         string
	clear       bool
}

func (s *secretInput) bind(flags *pflag.FlagSet, inlineUsage string) {
	if s.inline {
		flags.StringVar(&s.inlineValue, s.name, "", s.usagePrefix+inlineUsage)
	}
	flags.StringVar(&s.file, s.name+"-file", "", s.usagePrefix+fmt.Sprintf("Read the %s from a file (- for standard input)", s.label))
	flags.StringVar(&s.env, s.name+"-env", "", s.usagePrefix+fmt.Sprintf("Read the %s from this environment variable", s.label))
	if s.clearable {
		flags.BoolVar(&s.clear, "clear-"+s.name, false, s.usagePrefix+"Remove the saved "+s.label)
	}
}

func (s *secretInput) flagNames() []string {
	names := []string{s.name + "-file", s.name + "-env"}
	if s.inline {
		names = append(names, s.name)
	}
	if s.clearable {
		names = append(names, "clear-"+s.name)
	}
	return names
}

// set reports whether any of this input's flags was given.
func (s *secretInput) set(flags *pflag.FlagSet) bool {
	return slices.ContainsFunc(s.flagNames(), flags.Changed)
}

// usesStdin reports whether this input reads standard input.
func (s *secretInput) usesStdin(flags *pflag.FlagSet) bool {
	return flags.Changed(s.name+"-file") && s.file == "-"
}

// validate checks that at most one source is given. It reads nothing.
func (s *secretInput) validate(flags *pflag.FlagSet) error {
	var given []string
	for _, name := range s.flagNames() {
		if flags.Changed(name) {
			given = append(given, "--"+name)
		}
	}
	if len(given) > 1 {
		return fmt.Errorf("use only one of %s", strings.Join(given, ", "))
	}
	return nil
}

// resolve returns the value and true when a flag supplied one, "" and true
// for clear-NAME, and false when no flag was given. Call validate first.
func (s *secretInput) resolve(flags *pflag.FlagSet, stdin io.Reader) (string, bool, error) {
	var (
		value string
		err   error
	)
	switch {
	case s.clearable && flags.Changed("clear-"+s.name):
		return "", s.clear, nil
	case flags.Changed(s.name + "-file"):
		value, err = s.readFile(stdin)
	case flags.Changed(s.name + "-env"):
		value, err = s.readEnv()
	case s.inline && flags.Changed(s.name):
		value, err = s.check(s.inlineValue)
	default:
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return value, true, nil
}

// resolvePtr is resolve for API fields where nil keeps the saved value.
func (s *secretInput) resolvePtr(flags *pflag.FlagSet, stdin io.Reader) (*string, error) {
	value, ok, err := s.resolve(flags, stdin)
	if err != nil || !ok {
		return nil, err
	}
	return &value, nil
}

func (s *secretInput) readEnv() (string, error) {
	if s.env == "" {
		return "", fmt.Errorf("--%s-env must name an environment variable", s.name)
	}
	// Never quote s.env or s.file in an error: a mistyped
	// --NAME-env "$TOKEN" passes the secret itself as the name.
	raw, ok := os.LookupEnv(s.env)
	if !ok {
		return "", fmt.Errorf("the environment variable named by --%s-env is not set; pass the variable's name, not $NAME", s.name)
	}
	if len(raw) > maxSecretInputBytes {
		return "", fmt.Errorf("the %s exceeds %d bytes", s.label, maxSecretInputBytes)
	}
	return s.check(raw)
}

func (s *secretInput) readFile(stdin io.Reader) (string, error) {
	if s.file == "" {
		return "", fmt.Errorf("--%s-file must not be empty", s.name)
	}
	if s.file == "-" {
		if stdinIsTerminal(stdin) {
			return "", fmt.Errorf("--%s-file - reads standard input, which is a terminal here and would show the %s as you type; pipe it in instead (for example, op read ... | gcx ...), or use --%s-env", s.name, s.label, s.name)
		}
		value, err := s.read(stdin)
		if err != nil {
			return "", fmt.Errorf("reading the %s from standard input: %w", s.label, err)
		}
		return value, nil
	}
	f, err := os.Open(s.file)
	if err != nil {
		return "", fmt.Errorf("opening the %s file from --%s-file: %w", s.label, s.name, withoutPath(err))
	}
	defer f.Close()
	value, err := s.read(f)
	if err != nil {
		return "", fmt.Errorf("reading the %s file from --%s-file: %w", s.label, s.name, withoutPath(err))
	}
	return value, nil
}

func (s *secretInput) read(r io.Reader) (string, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxSecretInputBytes+1))
	if err != nil {
		return "", err
	}
	if len(data) > maxSecretInputBytes {
		return "", fmt.Errorf("the %s exceeds %d bytes", s.label, maxSecretInputBytes)
	}
	return s.check(string(data))
}

// check trims the surrounding whitespace a file or heredoc adds and refuses an
// empty value, which the API would read as "remove".
func (s *secretInput) check(raw string) (string, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		if s.clearable {
			return "", fmt.Errorf("the %s is empty; to remove the saved one, use --clear-%s", s.label, s.name)
		}
		return "", fmt.Errorf("the %s is empty", s.label)
	}
	return value, nil
}

// withoutPath drops the path an *os.PathError carries, keeping the cause
// (for example "no such file or directory").
func withoutPath(err error) error {
	if pathErr, ok := errors.AsType[*os.PathError](err); ok {
		return pathErr.Err
	}
	return err
}

// validateSecretInputs checks each input and that at most one reads stdin.
func validateSecretInputs(flags *pflag.FlagSet, inputs ...*secretInput) error {
	var stdin []string
	for _, in := range inputs {
		if err := in.validate(flags); err != nil {
			return err
		}
		if in.usesStdin(flags) {
			stdin = append(stdin, "--"+in.name+"-file")
		}
	}
	if len(stdin) > 1 {
		return errors.New("only one value can be read from standard input; " + strings.Join(stdin, " and ") + " both use -")
	}
	return nil
}
