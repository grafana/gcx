package loki

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	dsquery "github.com/grafana/gcx/internal/datasources/query"
	"github.com/grafana/gcx/internal/gcxerrors"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/query/loki"
	"github.com/spf13/cobra"
)

// Trace-to-logs discovery for `query --trace-id`.
//
// This mirrors the dynamic trace-to-logs discovery in Grafana Explore
// (grafana/grafana#130515): when the exact label/field mapping between a trace
// and its logs is unknown, a set of candidate LogQL queries is generated and
// tried in order until one returns log lines.

// traceFieldVariants are the trace/span id field-name pairs commonly found in
// structured logs (logfmt or JSON). Order matches Grafana Explore.
var traceFieldVariants = []struct{ trace, span string }{ //nolint:gochecknoglobals // constant-like lookup table
	{"traceID", "spanID"},
	{"trace_id", "span_id"},
	{"traceId", "spanId"},
	{"TraceID", "SpanID"},
	{"TraceId", "SpanId"},
	{"otel_trace_id", "otel_span_id"},
}

// discoveryLabelPreference lists stream labels tried, in order, as a catch-all
// selector when the caller supplies neither a selector nor --trace-service.
var discoveryLabelPreference = []string{ //nolint:gochecknoglobals // constant-like lookup table
	"service_name", "service", "job", "app", "application", "namespace", "container", "pod", "cluster",
}

// maxDiscoverySelectors bounds how many discovered labels are probed, since each
// adds one query per field variant.
const maxDiscoverySelectors = 2

var hexID = regexp.MustCompile(`^[0-9a-fA-F]+$`)

// traceOpts holds the flags that switch `query` into trace-to-logs mode.
type traceOpts struct {
	TraceID string
	SpanID  string
	Service string
}

// enabled reports whether trace mode is requested.
func (o traceOpts) enabled() bool { return o.TraceID != "" }

// validate checks the trace-related flags. Ids are restricted to hex so they can
// be safely embedded in LogQL string literals.
func (o traceOpts) validate(cmd *cobra.Command, exprProvided bool) error {
	if !o.enabled() {
		switch {
		case o.SpanID != "":
			return traceUsageError(cmd, "--span-id requires --trace-id", "Add --trace-id: "+traceExample)
		case o.Service != "":
			return traceUsageError(cmd, "--trace-service requires --trace-id", "Add --trace-id: "+traceExample)
		}
		return nil
	}
	if !hexID.MatchString(o.TraceID) {
		return traceUsageError(cmd, fmt.Sprintf("invalid --trace-id %q: expected a hexadecimal trace id", o.TraceID), "Pass the hex trace id: "+traceExample)
	}
	if o.SpanID != "" && !hexID.MatchString(o.SpanID) {
		return traceUsageError(cmd, fmt.Sprintf("invalid --span-id %q: expected a hexadecimal span id", o.SpanID), "Pass the hex span id: "+traceExample+" --span-id 46be9af5ba3e6a15")
	}
	if o.Service != "" && exprProvided {
		return traceUsageError(cmd, "--trace-service cannot be combined with a stream selector expression; use one or the other",
			"Drop the expression: "+traceExample+" --trace-service app",
			"Or drop --trace-service: "+traceExample+` '{service_name="app"}'`)
	}
	return nil
}

// traceExample is the minimal invocation quoted in trace usage suggestions.
const traceExample = "gcx logs query --trace-id 0000000000000000237857c3f3e35e37"

// traceUsageError builds a usage error (exit code 2) for a bad --trace-id,
// --span-id or --trace-service invocation, with corrected invocations as suggestions.
func traceUsageError(cmd *cobra.Command, msg string, suggestions ...string) error {
	err := gcxerrors.NewCommandUsageError(cmd, msg, nil)
	err.Suggestions = append(suggestions, err.Suggestions...)
	return err
}

// traceCandidate is one query to try, with a human-readable description of the
// strategy used in hints.
type traceCandidate struct {
	Expr     string
	Selector string // the stream selector Expr starts with
	Strategy string
}

// serviceSelectors returns the stream selectors Grafana tries for a service
// name: the OTel-style service_name label and a job label matching
// "namespace/service" style values.
func serviceSelectors(service string) []string {
	return []string{
		"{service_name=" + strconv.Quote(service) + "}",
		"{job=~" + strconv.Quote("(.*/)?("+regexp.QuoteMeta(service)+")") + "}",
	}
}

// checkSelector reports whether expr is a bare stream selector (no pipeline).
func checkSelector(cmd *cobra.Command, expr string) error {
	expr = strings.TrimSpace(expr)
	_, filters, ok := loki.ParseStreamSelector(expr)
	if !ok || len(filters) > 0 {
		return traceUsageError(cmd, fmt.Sprintf("with --trace-id the expression must be a bare stream selector such as '{service_name=\"app\"}', got %q", expr),
			"Pass only the stream selector: "+traceExample+` '{service_name="app"}'`,
			"Or omit the expression and let gcx discover one: "+traceExample)
	}
	return nil
}

// buildTraceCandidates expands selectors into the ordered list of candidate
// queries. When a span id is set, every span-scoped candidate is followed by the
// same set without the span filter, in case span ids are not logged.
func buildTraceCandidates(opts traceOpts, selectors []string) []traceCandidate {
	withSpan := []string{opts.SpanID}
	if opts.SpanID != "" {
		withSpan = append(withSpan, "")
	}

	out := make([]traceCandidate, 0, (len(selectors)*(len(traceFieldVariants)+1))*len(withSpan))
	for _, span := range withSpan {
		scope := "trace"
		if span != "" {
			scope = "trace+span"
		}
		for _, v := range traceFieldVariants {
			filters := []string{v.trace + `="` + opts.TraceID + `"`}
			if span != "" {
				filters = append(filters, v.span+`="`+span+`"`)
			}
			pipeline := "| logfmt | json | drop __error__ | " + strings.Join(filters, " | ")
			for _, sel := range selectors {
				out = append(out, traceCandidate{
					Expr:     sel + " " + pipeline,
					Selector: sel,
					Strategy: fmt.Sprintf("%s id field %q with selector %s", scope, v.trace, sel),
				})
			}
		}

		lineFilters := []string{`|= "` + opts.TraceID + `"`}
		if span != "" {
			lineFilters = append(lineFilters, `|= "`+span+`"`)
		}
		for _, sel := range selectors {
			out = append(out, traceCandidate{
				Expr:     sel + " " + strings.Join(lineFilters, " "),
				Selector: sel,
				Strategy: fmt.Sprintf("%s line filter with selector %s", scope, sel),
			})
		}
	}
	return out
}

// discoverySelectors builds catch-all selectors from labels present in the
// datasource, preferring well-known service-identifying labels.
func discoverySelectors(labels []string) []string {
	present := make(map[string]bool, len(labels))
	for _, l := range labels {
		present[l] = true
	}

	var chosen []string
	for _, l := range discoveryLabelPreference {
		if present[l] {
			chosen = append(chosen, l)
		}
		if len(chosen) == maxDiscoverySelectors {
			break
		}
	}
	if len(chosen) == 0 {
		sorted := make([]string, 0, len(labels))
		for _, l := range labels {
			if !strings.HasPrefix(l, "__") {
				sorted = append(sorted, l)
			}
		}
		sort.Strings(sorted)
		if len(sorted) > 0 {
			chosen = sorted[:1]
		}
	}

	selectors := make([]string, 0, len(chosen))
	for _, l := range chosen {
		selectors = append(selectors, "{"+l+`=~".+"}`)
	}
	return selectors
}

// traceMatch is the outcome of probing candidate queries.
type traceMatch struct {
	Expr     string
	Strategy string
	Resp     *loki.QueryResponse
	Found    bool
	Tried    int
	Failed   int
	FirstErr error // first candidate failure, kept to explain an incomplete search
}

// queryFunc runs one LogQL expression.
type queryFunc func(ctx context.Context, expr string) (*loki.QueryResponse, error)

// probeTraceCandidates runs candidates in order and returns the first that yields
// log lines. If none do, it returns the last successful (empty) response with
// Found=false; if every candidate errored, it returns the first error.
func probeTraceCandidates(ctx context.Context, candidates []traceCandidate, run queryFunc) (*traceMatch, error) {
	var (
		firstErr error
		last     *traceMatch
	)
	tried, failed := 0, 0
	for _, c := range candidates {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		tried++
		resp, err := run(ctx, c.Expr)
		if err != nil {
			failed++
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		m := &traceMatch{Expr: c.Expr, Strategy: c.Strategy, Resp: resp, Tried: tried, Failed: failed}
		if countEntries(resp) > 0 {
			m.Found = true
			return m, nil
		}
		last = m
	}
	if last != nil {
		last.Tried, last.Failed, last.FirstErr = tried, failed, firstErr
		return last, nil
	}
	if firstErr != nil {
		return nil, firstErr
	}
	return nil, errors.New("no candidate queries were generated")
}

// guardFunc runs the pre-execution cost guardrail for one expression and returns
// a non-nil error when it must not run.
type guardFunc func(ctx context.Context, expr string) error

// guardPerSelector wraps run so each candidate is checked by the cost guardrail.
// Every candidate of a selector shares its stream selector and time range, and
// the guardrail estimates cost from those alone, so it is consulted once per
// selector and the verdict reused. A refused selector fails its candidates
// without querying; the others keep being probed.
func guardPerSelector(candidates []traceCandidate, guard guardFunc, run queryFunc) queryFunc {
	if guard == nil {
		return run
	}
	selectorOf := make(map[string]string, len(candidates))
	for _, c := range candidates {
		selectorOf[c.Expr] = c.Selector
	}
	verdicts := make(map[string]error)
	return func(ctx context.Context, expr string) (*loki.QueryResponse, error) {
		sel := selectorOf[expr]
		verdict, seen := verdicts[sel]
		if !seen {
			verdict = guard(ctx, sel)
			verdicts[sel] = verdict
		}
		if verdict != nil {
			return nil, verdict
		}
		return run(ctx, expr)
	}
}

// guardRefusal returns the cost guardrail's refusal inside err, if any.
func guardRefusal(err error) (gcxerrors.DetailedError, bool) {
	de, ok := errors.AsType[gcxerrors.DetailedError](err)
	return de, ok && de.Summary == gcxerrors.SummaryQueryBlocked
}

// withGuardSuggestion adds a trace-specific way out to a cost guardrail refusal:
// the catch-all selectors discovered from labels are the broadest a caller can
// trigger, and a scoped selector or service avoids them.
func withGuardSuggestion(de gcxerrors.DetailedError) error {
	de.Suggestions = append([]string{"Scope the trace search: pass --trace-service or a narrower stream selector together with --trace-id"}, de.Suggestions...)
	return de
}

// runTraceQuery resolves the selectors for trace mode (explicit selector,
// --trace-service, or labels discovered from the datasource), probes the candidate
// queries and reports the outcome as a hint on stderr. selector is the optional
// bare stream selector given on the command line. Labels are discovered over the
// same start/end the candidate queries run over.
func runTraceQuery(ctx context.Context, stderr io.Writer, client *loki.Client, datasourceUID string, opts traceOpts, selector string, start, end time.Time, guard guardFunc, run queryFunc) (*traceMatch, error) {
	var selectors []string
	switch {
	case selector != "":
		selectors = []string{selector}
	case opts.Service != "":
		selectors = serviceSelectors(opts.Service)
	default:
		labels, err := client.LabelsInRange(ctx, datasourceUID, "", start, end)
		if err != nil {
			return nil, fmt.Errorf("failed to discover labels for --trace-id (pass --trace-service or a stream selector instead): %w", err)
		}
		selectors = discoverySelectors(labels.Data)
		if len(selectors) == 0 {
			return nil, errors.New("no stream labels found in the datasource for the queried time range; widen --since/--from or pass --trace-service or a stream selector with --trace-id")
		}
	}

	candidates := buildTraceCandidates(opts, selectors)
	// Probing is sequential and can take a while, so say up front how much work
	// may follow rather than staying silent until the first match.
	cmdio.EmitHint(stderr, fmt.Sprintf("trying up to %d candidate queries for trace %s (stops at the first that returns logs)", len(candidates), opts.TraceID), "")

	// A refused selector only fails its own candidates, so tell the user which
	// one was skipped and why; otherwise it shows up as a bare failure count.
	var warnGuard guardFunc
	if guard != nil {
		warnGuard = func(ctx context.Context, sel string) error {
			err := guard(ctx, sel)
			if de, ok := guardRefusal(err); ok {
				cmdio.Warning(stderr, "skipping selector %s: %s", sel, de.Details)
			}
			return err
		}
	}

	match, err := probeTraceCandidates(ctx, candidates, guardPerSelector(candidates, warnGuard, run))
	if err != nil {
		if de, ok := guardRefusal(err); ok {
			return nil, withGuardSuggestion(de)
		}
		return nil, fmt.Errorf("query failed: %w", err)
	}

	if match.Found {
		failures := ""
		if match.Failed > 0 {
			failures = fmt.Sprintf(" (%d candidate quer%s failed)", match.Failed, plural(match.Failed))
		}
		cmdio.EmitHint(stderr, fmt.Sprintf("matched logs for trace %s using %s (query: %s)%s", opts.TraceID, match.Strategy, match.Expr, failures), "")
		return match, nil
	}

	// An empty result is only a trustworthy "no logs" when every candidate got an
	// answer. Report an incomplete search as an error so scripts reading the
	// exit status and output cannot mistake it for a complete search with no hits.
	if match.Failed > 0 {
		return nil, incompleteSearchError(opts.TraceID, match)
	}
	cmdio.EmitHint(stderr, fmt.Sprintf("no logs found for trace %s after %d candidate queries; widen --since/--from, or pass --trace-service or a stream selector", opts.TraceID, match.Tried), "")
	return match, nil
}

// incompleteSearchError is returned when no candidate found logs and at least one
// failed (a timeout, a server error, a refused selector): the failed candidates
// might have matched, so "no logs" cannot be concluded.
func incompleteSearchError(traceID string, m *traceMatch) error {
	return gcxerrors.DetailedError{
		Summary: gcxerrors.SummaryPartialFailure,
		Details: fmt.Sprintf("the search for trace %s is incomplete: no logs were found, but %d of %d candidate quer%s failed, so the trace may still have logs",
			traceID, m.Failed, m.Tried, plural(m.Failed)),
		Parent: m.FirstErr,
		Suggestions: []string{
			"Retry the command: the failure may be transient (for example a timeout)",
			"Narrow the search to make each query cheaper: pass --trace-service or a stream selector, or a smaller --since/--from range",
		},
		ExitCode: new(gcxerrors.ExitPartialFailure),
	}
}

// defaultTraceSince is the look-back window for --trace-id when no time flags are set.
const defaultTraceSince = "1h"

// prepareQuery validates the shared and trace flags, applies the trace time-range
// default, and resolves the expression. Without --trace-id the expression is
// required; with --trace-id it is an optional bare stream selector and the result
// is empty when none was given.
func prepareQuery(cmd *cobra.Command, shared *dsquery.SharedOpts, trace *traceOpts, args []string) (string, error) {
	flags := cmd.Flags()
	// Reject an explicitly empty value (unset shell variable) instead of
	// silently dropping trace mode.
	for _, name := range []string{"trace-id", "span-id", "trace-service"} {
		if flags.Changed(name) && flags.Lookup(name).Value.String() == "" {
			return "", traceUsageError(cmd, fmt.Sprintf("invalid --%s: value is empty (unset shell variable?)", name),
				fmt.Sprintf("Pass a value or drop the flag: --%s <value>", name))
		}
	}

	exprProvided := shared.Expr != "" || len(args) > 0
	if err := trace.validate(cmd, exprProvided); err != nil {
		return "", err
	}

	if trace.enabled() && shared.From == "" && shared.To == "" && shared.Since == "" {
		// Instant queries only look back a minute, which is useless for traces.
		shared.Since = defaultTraceSince
	}

	if err := shared.Validate(); err != nil {
		return "", err
	}

	if trace.enabled() && !exprProvided {
		return "", nil
	}

	expr, err := shared.ResolveExpr(args, 0)
	if err != nil {
		return "", err
	}
	if trace.enabled() {
		if err := checkSelector(cmd, expr); err != nil {
			return "", err
		}
	}
	return expr, nil
}

func plural(n int) string {
	if n == 1 {
		return "y"
	}
	return "ies"
}
