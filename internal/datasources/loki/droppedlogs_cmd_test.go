package loki_test

import (
	"os"
	"strings"
	"testing"

	"github.com/grafana/gcx/cmd/gcx/fail"
	"github.com/grafana/gcx/internal/gcxerrors"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestQueryCmd_DroppedLogsRejectsTraceFlags(t *testing.T) {
	const spanID = "46be9af5ba3e6a15"
	tests := []struct {
		name     string
		args     []string
		wantExpr string
	}{
		{"trace id", []string{"--trace-id", traceTestID}, `{service_name="<service>"} |= "` + traceTestID + `"`},
		{"trace id and service", []string{"--trace-id", traceTestID, "--trace-service", "app"}, `{service_name="app"} |= "` + traceTestID + `"`},
		{"selector, trace id and span", []string{`{cluster="prod"}`, "--trace-id", traceTestID, "--span-id", spanID}, `{cluster="prod"} |= "` + traceTestID + `" |= "` + spanID + `"`},
		{"span without trace id", []string{`{cluster="prod"}`, "--span-id", spanID}, `{cluster="prod"} |= "<trace-id>" |= "` + spanID + `"`},
		{"empty trace id", []string{`{cluster="prod"}`, "--trace-id", ""}, `{cluster="prod"} |= "<trace-id>"`},
		{"invalid trace id", []string{"--trace-id", "not-hex!"}, `{service_name="<service>"} |= "<trace-id>"`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeLoki{labels: []string{"service_name"}}
			_, _, err := execQueryTrace(t, f, append(tc.args, "--dropped-logs")...)
			require.ErrorContains(t, err, "--dropped-logs cannot be combined with --trace-id, --span-id or --trace-service")

			assert.Empty(t, f.exprs, "no Loki query must run")
			assert.Empty(t, f.tmExprs, "no time machine query must run")
			assert.Zero(t, f.labelsCalls, "no label discovery must run")

			de := fail.ErrorToDetailedError(err)
			require.NotNil(t, de.ExitCode)
			assert.Equal(t, gcxerrors.ExitUsageError, *de.ExitCode)
			assert.Equal(t, gcxerrors.SummaryInvalidCommandUsage, de.Summary)
			suggestions := strings.Join(de.Suggestions, "\n")
			assert.Contains(t, suggestions, "without --dropped-logs")
			assert.Contains(t, suggestions, tc.wantExpr)
			assert.Contains(t, suggestions, "query -d loki-uid")
		})
	}
}

func TestQueryCmd_TraceHintFollowUpRunsDroppedLogs(t *testing.T) {
	window := []string{"--from", "2024-03-01T00:00:00Z", "--to", "2024-03-01T06:00:00Z"}
	traceArgs := append([]string{"--trace-id", traceTestID, `{cluster="prod"}`}, window...)

	origArgs := os.Args
	os.Args = append([]string{"gcx", "query", "-d", "loki-uid"}, traceArgs...)
	t.Cleanup(func() { os.Args = origArgs })

	f := &fakeLoki{matchSubstr: `| trace_id="`, sampled: true}
	_, stderr, err := execQueryTrace(t, f, traceArgs...)
	require.NoError(t, err)

	matched := `{cluster="prod"} | logfmt | json | drop __error__ | trace_id="` + traceTestID + `"`
	followUp := append(append([]string{"gcx", "query", "-d", "loki-uid", "--expr", matched}, window...), "--dropped-logs")
	assert.Contains(t, stderr, "sampled by Adaptive Logs")
	assert.Contains(t, stderr, cmdio.ShellCommand(followUp), "the hint must rerun the matched query without the trace flags")

	f = &fakeLoki{}
	stdout, _, err := execQueryTrace(t, f, followUp[4:]...)
	require.NoError(t, err, "the hinted command must pass --dropped-logs validation")
	assert.Equal(t, []string{matched}, f.tmExprs)
	assert.Empty(t, f.exprs)
	assert.Contains(t, stdout, "dropped trace line")
}
