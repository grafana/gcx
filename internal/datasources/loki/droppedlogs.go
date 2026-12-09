package loki

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	dsquery "github.com/grafana/gcx/internal/datasources/query"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/query/loki"
	"github.com/spf13/cobra"
)

const droppedLogsFlag = "--dropped-logs"

// droppedLogsIncompatibleValueFlags are removed from a follow-up command
// because the time machine has no step and the window is re-pinned.
var droppedLogsIncompatibleValueFlags = []string{"--since", "--from", "--to", "--step"} //nolint:gochecknoglobals // constant-like lookup table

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
	return droppedLogsFollowUp(argv, nil, nil, start, end, limit)
}

// TraceDroppedLogsCommand is DroppedLogsCommand for a --trace-id query: it
// drops the trace flags and the selector argument, and passes the candidate
// query that matched as --expr instead.
func TraceDroppedLogsCommand(argv []string, selectorArg, matchedExpr string, start, end time.Time, limit int) string {
	if selectorArg != "" {
		argv = removeLastArg(argv, selectorArg)
	}
	valueFlags := append(append([]string(nil), traceValueFlags...), "--expr")
	return droppedLogsFollowUp(argv, valueFlags, []string{"--expr", matchedExpr}, start, end, limit)
}

func droppedLogsFollowUp(argv, extraValueFlags, exprArgs []string, start, end time.Time, limit int) string {
	if len(argv) == 0 {
		return ""
	}
	valueFlags := append(append([]string(nil), droppedLogsIncompatibleValueFlags...), extraValueFlags...)
	appendArgs := append(append([]string(nil), exprArgs...), droppedLogsWindowArgs(start, end)...)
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
// recover a trace's dropped lines.
func rejectDroppedLogsWithTrace(cmd *cobra.Command, trace traceOpts, datasource, exprFlag string, args []string) error {
	flags := cmd.Flags()
	if !flags.Changed("trace-id") && !flags.Changed("span-id") && !flags.Changed("trace-service") {
		return nil
	}

	selector := exprFlag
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

	suggested := strings.Fields(cmd.CommandPath())
	if datasource != "" {
		suggested = append(suggested, "-d", datasource)
	}
	suggested = append(suggested, expr, droppedLogsFlag)

	return traceUsageError(cmd, "--dropped-logs cannot be combined with --trace-id, --span-id or --trace-service",
		"Find the trace's logs first, without --dropped-logs: if Adaptive Logs sampled them, a hint gives the --dropped-logs command for the query that matched",
		"Or search the dropped lines with a line filter: "+cmdio.ShellCommand(suggested))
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
