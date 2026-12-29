package query

import (
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/grafana/gcx/internal/gcxerrors"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// minBound and maxBound are the earliest and latest times that fit in Unix
// nanoseconds.
var (
	minBound = time.Unix(0, math.MinInt64) //nolint:gochecknoglobals // constants
	maxBound = time.Unix(0, math.MaxInt64) //nolint:gochecknoglobals // constants
)

// TimeRangeOpts holds --from, --to, and --since flags for time range resolution.
// It can be embedded by any command that needs time range support without the full
// SharedOpts (e.g., traces get which has no Step or shared IO).
type TimeRangeOpts struct {
	From  string
	To    string
	Since string
	Time  string
}

// SetupTimeFlags registers --from, --to, and --since flags on the given flag set.
func (opts *TimeRangeOpts) SetupTimeFlags(flags *pflag.FlagSet) {
	flags.StringVar(&opts.From, "from", "", "Start time (RFC3339, Unix timestamp, or relative like 'now-1h')")
	flags.StringVar(&opts.To, "to", "", "End time (RFC3339, Unix timestamp, or relative like 'now')")
	flags.StringVar(&opts.Since, "since", "", "Duration before --to, or now if omitted (e.g., 30m, 6h, 7d); mutually exclusive with --from")
}

// ResolveTimeRange validates the time flags and returns the range they give.
// No flag gives a zero start and end. Every failure is a usage error (exit 2),
// so commands that add these flags follow docs/design/errors.md. Call it before
// any I/O.
func (opts *TimeRangeOpts) ResolveTimeRange(cmd *cobra.Command, now time.Time) (time.Time, time.Time, error) {
	if err := rejectEmptyTimeFlags(cmd.Flags()); err != nil {
		return time.Time{}, time.Time{}, gcxerrors.NewCommandUsageError(cmd, "", err)
	}
	if err := opts.validateTimeRange(now); err != nil {
		return time.Time{}, time.Time{}, gcxerrors.NewCommandUsageError(cmd, "", err)
	}
	start, end, err := opts.ParseTimeRange(now)
	if err != nil {
		return time.Time{}, time.Time{}, gcxerrors.NewCommandUsageError(cmd, "", err)
	}
	if err := checkBound("--from", opts.From, start); err != nil {
		return time.Time{}, time.Time{}, gcxerrors.NewCommandUsageError(cmd, "", err)
	}
	if err := checkBound("--to", opts.To, end); err != nil {
		return time.Time{}, time.Time{}, gcxerrors.NewCommandUsageError(cmd, "", err)
	}
	if !start.IsZero() && !end.IsZero() && start.After(end) {
		return time.Time{}, time.Time{}, gcxerrors.NewCommandUsageError(cmd, "", errors.New("--from must not be after --to"))
	}
	return start, end, nil
}

// checkBound rejects a bound that was set but cannot be sent. A zero time looks
// like "no bound" to the clients, so it would drop the bound without a word.
// Times outside the int64 nanosecond range overflow in the Loki client.
func checkBound(name, raw string, t time.Time) error {
	if raw == "" {
		return nil
	}
	if t.IsZero() {
		return fmt.Errorf("invalid %s time: zero time is not a valid bound", name)
	}
	if t.Before(minBound) || t.After(maxBound) {
		return fmt.Errorf("invalid %s time: outside the supported range (years 1678 to 2262)", name)
	}
	return nil
}

// rejectEmptyTimeFlags errors when --from, --to or --since is set to an empty
// value. An unset shell variable, as in --since "$WINDOW", would otherwise read
// as no flag and silently drop the time range.
func rejectEmptyTimeFlags(flags *pflag.FlagSet) error {
	for _, name := range []string{"from", "to", "since"} {
		f := flags.Lookup(name)
		if f != nil && f.Changed && f.Value.String() == "" {
			return fmt.Errorf("invalid --%s: value is empty (unset shell variable?)", name)
		}
	}
	return nil
}

// SetupInstantFlag registers the --time flag for instant queries at a specific timestamp.
// Separated from SetupTimeFlags so commands can opt in only when they support instant queries.
func (opts *TimeRangeOpts) SetupInstantFlag(flags *pflag.FlagSet) {
	flags.StringVar(&opts.Time, "time", "", "Evaluation time for an instant query (RFC3339, Unix timestamp, or relative like 'now-5m'). Mutually exclusive with --from/--to/--since")
}

// ValidateTimeRange validates --from/--to pairing and resolves --since into From/To.
func (opts *TimeRangeOpts) ValidateTimeRange() error {
	return opts.validateTimeRange(time.Now())
}

// validateTimeRange is ValidateTimeRange with an explicit clock for --since.
func (opts *TimeRangeOpts) validateTimeRange(now time.Time) error {
	// --time is mutually exclusive with --from, --to, and --since.
	if opts.Time != "" {
		if opts.From != "" || opts.To != "" {
			return errors.New("--time is mutually exclusive with --from/--to")
		}
		if opts.Since != "" {
			return errors.New("--time is mutually exclusive with --since")
		}
		return nil
	}

	// Validate --from/--to pairing when --since is not used.
	if opts.Since == "" {
		if opts.From != "" && opts.To == "" {
			return errors.New("--to is required when --from is set")
		}
		if opts.To != "" && opts.From == "" {
			return errors.New("--from is required when --to is set")
		}
		return nil
	}

	if opts.From != "" {
		return errors.New("--since is mutually exclusive with --from")
	}

	d, err := ParseDuration(opts.Since)
	if err != nil {
		return fmt.Errorf("invalid --since duration: %w", err)
	}
	if d <= 0 {
		return errors.New("--since must be greater than 0")
	}

	end, err := ParseTime(opts.To, now)
	if err != nil {
		return fmt.Errorf("invalid --to time: %w", err)
	}
	if end.IsZero() {
		if opts.To != "" {
			return errors.New("invalid --to time: zero time is not a valid bound")
		}
		end = now
	}
	// Nano keeps sub-second --since values and --to fractions.
	opts.From = end.Add(-d).Format(time.RFC3339Nano)
	opts.To = end.Format(time.RFC3339Nano)

	return nil
}

// IsRange returns true when both From and To are set, indicating a range query.
// It should be called after ValidateTimeRange() which resolves --since into From/To.
func (opts *TimeRangeOpts) IsRange() bool {
	return opts.From != "" && opts.To != ""
}

// ParseTimeRange parses From/To into time.Time values.
func (opts *TimeRangeOpts) ParseTimeRange(now time.Time) (time.Time, time.Time, error) {
	start, err := ParseTime(opts.From, now)
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("invalid --from time: %w", err)
	}

	end, err := ParseTime(opts.To, now)
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("invalid --to time: %w", err)
	}

	return start, end, nil
}

// SharedOpts holds flags shared across typed query subcommands.
type SharedOpts struct {
	TimeRangeOpts

	IO           cmdio.Options
	Step         string
	Expr         string
	ErrorOnEmpty bool
}

// SetupExprFlag registers the --expr flag on the given flag set.
// Exposed separately from Setup for commands that register flags manually
// (e.g., logs query, profiles metrics).
func (opts *SharedOpts) SetupExprFlag(flags *pflag.FlagSet) {
	flags.StringVar(&opts.Expr, "expr", "", "Query expression (alternative to positional argument)")
}

// Setup registers shared query flags on the given flag set.
func (opts *SharedOpts) Setup(flags *pflag.FlagSet, enableGraph bool) {
	RegisterCodecs(&opts.IO, enableGraph)
	opts.IO.BindFlags(flags)

	opts.SetupTimeFlags(flags)
	opts.SetupExprFlag(flags)
	flags.StringVar(&opts.Step, "step", "", "Query step (e.g., '15s', '1m')")
}

// SetupErrorOnEmptyFlag registers the opt-in result assertion for the
// Prometheus, Loki, Tempo, and Pyroscope signal-query commands whose response
// types have defined empty-result predicates. It is intentionally not part of
// the generic shared setup used by unrelated datasource query commands.
func (opts *SharedOpts) SetupErrorOnEmptyFlag(flags *pflag.FlagSet) {
	flags.BoolVar(&opts.ErrorOnEmpty, "error-on-empty", false, "Fail if the query returns no results")
}

// ResolveExpr resolves the query expression from either the --expr flag or a
// positional argument at exprArgIndex. Exactly one source must provide the expression.
func (opts *SharedOpts) ResolveExpr(args []string, exprArgIndex int) (string, error) {
	haveFlag := opts.Expr != ""
	haveArg := exprArgIndex < len(args)

	if haveFlag && haveArg {
		return "", errors.New("provide the expression as a positional argument or via --expr, not both")
	}
	if !haveFlag && !haveArg {
		return "", errors.New("expression is required: provide it as a positional argument or via --expr")
	}
	if haveFlag {
		return opts.Expr, nil
	}
	return args[exprArgIndex], nil
}

// Validate validates shared flags and resolves --since into From/To.
func (opts *SharedOpts) Validate() error {
	if err := opts.IO.Validate(); err != nil {
		return err
	}
	return opts.ValidateTimeRange()
}

// ParseTimes parses From/To/Step into time.Time and time.Duration values.
func (opts *SharedOpts) ParseTimes(now time.Time) (time.Time, time.Time, time.Duration, error) {
	start, end, err := opts.ParseTimeRange(now)
	if err != nil {
		return time.Time{}, time.Time{}, 0, err
	}

	step, err := ParseDuration(opts.Step)
	if err != nil {
		return time.Time{}, time.Time{}, 0, fmt.Errorf("invalid --step duration: %w", err)
	}

	return start, end, step, nil
}
