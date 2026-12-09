package loki

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"time"

	dsquery "github.com/grafana/gcx/internal/datasources/query"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/query/loki"
	"github.com/spf13/cobra"
)

const droppedLogsFlag = "--dropped-logs"

// droppedLogsWindowFlags are removed from a follow-up command whose window is
// re-pinned to absolute --from/--to.
var droppedLogsWindowFlags = []string{"--since", "--from", "--to"} //nolint:gochecknoglobals // constant-like lookup table

// droppedLogsIncompatibleBoolFlags are removed from a follow-up command
// because no Explore or Drilldown view can show dropped lines.
var droppedLogsIncompatibleBoolFlags = []string{"--share-link", "--open", "--drilldown-link", "--open-drilldown", droppedLogsFlag} //nolint:gochecknoglobals // constant-like lookup table

// traceValueFlags are the trace-mode flags; --dropped-logs rejects them, so a
// follow-up command must not carry them.
var traceValueFlags = []string{"--trace-id", "--span-id", "--trace-service"} //nolint:gochecknoglobals // constant-like lookup table

// DroppedLogsCommand rewrites the invoking argv into the --dropped-logs
// follow-up for the same query. The window is pinned to absolute start/end so
// a later rerun covers the same lines even when the original used --since.
func DroppedLogsCommand(argv []string, start, end time.Time, limit int) string {
	return droppedLogsFollowUp(argv, droppedLogsWindowFlags, droppedLogsWindowArgs(start, end), limit)
}

// TraceDroppedLogsCommand is DroppedLogsCommand for a --trace-id query: it
// drops the trace flags and the selector argument, and passes the candidate
// query that matched as --expr instead.
func TraceDroppedLogsCommand(argv []string, selectorArg, matchedExpr string, start, end time.Time, limit int) string {
	return traceDroppedLogsCommand(argv, selectorArg, matchedExpr, droppedLogsWindowFlags, droppedLogsWindowArgs(start, end), limit)
}

// traceDroppedLogsCommand replaces the trace flags, the selector argument and
// windowFlags in argv with --expr expr and windowArgs.
func traceDroppedLogsCommand(argv []string, selectorArg, expr string, windowFlags, windowArgs []string, limit int) string {
	if selectorArg != "" {
		argv = removeLastArg(argv, selectorArg)
	}
	stripFlags := slices.Concat(windowFlags, traceValueFlags, []string{"--expr"})
	return droppedLogsFollowUp(argv, stripFlags, slices.Concat([]string{"--expr", expr}, windowArgs), limit)
}

// droppedLogsFollowUp also strips --step, which the time machine rejects, and
// clamps --limit to the time machine maximum.
func droppedLogsFollowUp(argv, stripValueFlags, appendArgs []string, limit int) string {
	if len(argv) == 0 {
		return ""
	}
	valueFlags := slices.Concat(stripValueFlags, []string{"--step"})
	appendArgs = slices.Clone(appendArgs)
	if limit > loki.MaxDroppedLogsLimit {
		valueFlags = append(valueFlags, "--limit")
		appendArgs = append(appendArgs, "--limit", strconv.Itoa(loki.MaxDroppedLogsLimit))
	}
	appendArgs = append(appendArgs, droppedLogsFlag)
	return cmdio.RewriteCommand(argv, valueFlags, droppedLogsIncompatibleBoolFlags, appendArgs)
}

// removeLastArg returns argv without the last element equal to arg; a flag
// value identical to the positional selector is not told apart from it.
func removeLastArg(argv []string, arg string) []string {
	for i, a := range slices.Backward(argv) {
		if a == arg {
			return slices.Delete(slices.Clone(argv), i, i+1)
		}
	}
	return argv
}

func positionalExpr(args []string) string {
	if len(args) == 0 {
		return ""
	}
	return args[0]
}

// rejectDroppedLogsWithTrace refuses --dropped-logs together with a trace flag:
// trace mode probes up to 28 candidate queries, and each time machine query
// reads every record of its stream selector. The suggestions keep both ways to
// recover a trace's dropped lines. The line-filter suggestion is argv rewritten,
// so it keeps the time and global flags, with trace mode's default window when
// argv has none.
func rejectDroppedLogsWithTrace(cmd *cobra.Command, argv []string, trace traceOpts, shared *dsquery.SharedOpts, limit int, args []string) error {
	flags := cmd.Flags()
	if !flags.Changed("trace-id") && !flags.Changed("span-id") && !flags.Changed("trace-service") {
		return nil
	}

	selector := shared.Expr
	if selector == "" {
		selector = positionalExpr(args)
	}
	switch {
	case selector != "":
	case trace.Service != "":
		selector = "{service_name=" + strconv.Quote(trace.Service) + "}"
	default:
		selector = `{service_name="<service>"}`
	}
	traceID := "<trace-id>"
	if hexID.MatchString(trace.TraceID) {
		traceID = trace.TraceID
	}
	expr := selector + ` |= "` + traceID + `"`
	if hexID.MatchString(trace.SpanID) {
		expr += ` |= "` + trace.SpanID + `"`
	}

	var windowArgs []string
	if shared.Since == "" && shared.From == "" && shared.To == "" {
		windowArgs = []string{"--since", defaultTraceSince}
	}
	suggested := traceDroppedLogsCommand(argv, positionalExpr(args), expr, nil, windowArgs, limit)

	return traceUsageError(cmd, "--dropped-logs cannot be combined with --trace-id, --span-id or --trace-service",
		"Find the trace's logs first, without --dropped-logs: if Adaptive Logs sampled them, a hint gives the --dropped-logs command for the query that matched",
		"Or search the dropped lines with a line filter: "+suggested)
}

// surfaceDroppedLogsLimit is SurfaceLogLimit for a time machine result, whose
// default and maximum line limits differ from Loki's.
func surfaceDroppedLogsLimit(w io.Writer, resp *loki.QueryResponse, limit int) {
	count := countEntries(resp)
	switch {
	case limit == 0 && count > 0:
		cmdio.EmitHint(w, fmt.Sprintf("--limit 0 uses the time machine default line limit, so results may be incomplete. Set --limit (at most %d) to retrieve more dropped lines", loki.MaxDroppedLogsLimit), "")
	case limit >= loki.MaxDroppedLogsLimit && count >= limit:
		cmdio.EmitHint(w, fmt.Sprintf("query reached the time machine maximum of %d lines; results may be incomplete. Narrow the time range or the stream selector to retrieve the rest", loki.MaxDroppedLogsLimit), "")
	case limit > 0 && count >= limit:
		cmdio.EmitHint(w, fmt.Sprintf("query reached --limit %d; results may be incomplete. Increase --limit (at most %d) to retrieve more dropped lines", limit, loki.MaxDroppedLogsLimit), "")
	}
}

// GenericDroppedLogsCommand builds the --dropped-logs follow-up for a Loki
// query made through the generic datasources query command, which has no
// such flag. configFile and contextName are included only when non-empty;
// limit is included only when limitSet.
func GenericDroppedLogsCommand(binary, configFile, contextName, datasourceUID, expr string, start, end time.Time, limit int, limitSet bool) string {
	if binary == "" {
		binary = "gcx"
	}
	args := []string{binary}
	if configFile != "" {
		args = append(args, "--config", configFile)
	}
	if contextName != "" {
		args = append(args, "--context", contextName)
	}
	args = append(args, "logs", "query", "-d", datasourceUID, expr)
	args = append(args, droppedLogsWindowArgs(start, end)...)
	if limitSet {
		args = append(args, "--limit", strconv.Itoa(min(limit, loki.MaxDroppedLogsLimit)))
	}
	args = append(args, droppedLogsFlag)
	return cmdio.ShellCommand(args)
}

func droppedLogsWindowArgs(start, end time.Time) []string {
	return []string{
		"--from", start.UTC().Format(time.RFC3339Nano),
		"--to", end.UTC().Format(time.RFC3339Nano),
	}
}

func validateDroppedLogs(step string, limit int, share dsquery.ExploreLinkOpts, drilldown dsquery.DrilldownLinkOpts) error {
	switch {
	case step != "":
		return errors.New("--dropped-logs cannot be combined with --step: the time machine returns log lines, not samples")
	case share.ShareLink || share.Open:
		return errors.New("--dropped-logs cannot be combined with --share-link or --open: Grafana Explore cannot show dropped lines")
	case drilldown.ShareLink || drilldown.Open:
		return errors.New("--dropped-logs cannot be combined with --drilldown-link or --open-drilldown: Logs Drilldown cannot show dropped lines")
	case limit > loki.MaxDroppedLogsLimit:
		return fmt.Errorf("--dropped-logs returns at most %d lines; lower --limit", loki.MaxDroppedLogsLimit)
	}
	return nil
}
