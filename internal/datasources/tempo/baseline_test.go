//nolint:testpackage // Tests cover unexported seed-trace parsing and query builders.
package tempo

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	dsquery "github.com/grafana/gcx/internal/datasources/query"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/providers"
	"github.com/grafana/gcx/internal/query/tempo"
	"github.com/grafana/gcx/internal/testutils"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// unixNanos converts a unix second to the uint64 nanosecond form used by the
// seed profile's time range.
func unixNanos(sec uint64) uint64 { return sec * 1_000_000_000 }

// newTestOpts returns baselineOpts with IO fully initialized (default codecs
// and format) via setup, so Validate() reaches the --window checks instead of
// failing earlier on an uninitialized IO.
func newTestOpts(window string) *baselineOpts {
	opts := &baselineOpts{}
	opts.setup(pflag.NewFlagSet("test", pflag.ContinueOnError))
	opts.Window = window
	return opts
}

func TestResolveWindow_SeedRangePaddedByWindow(t *testing.T) {
	opts := &baselineOpts{Window: "30m"}
	profile := seedProfile{
		HasTimeRange:  true,
		MinStartNanos: unixNanos(1_700_000_000),
		MaxEndNanos:   unixNanos(1_700_000_060), // +60s
	}
	start, end, err := opts.resolveWindow(profile, time.Now())
	require.NoError(t, err)
	// Padded 30m before the min start and 30m after the max end (past + future).
	assert.Equal(t, time.Unix(1_700_000_000, 0).Add(-30*time.Minute), start)
	assert.Equal(t, time.Unix(1_700_000_060, 0).Add(30*time.Minute), end)
}

func TestResolveWindow_ExplicitRangeOverridesSeed(t *testing.T) {
	opts := &baselineOpts{Window: "30m"}
	opts.From = "2023-11-14T00:00:00Z"
	opts.To = "2023-11-14T06:00:00Z"
	profile := seedProfile{HasTimeRange: true, MinStartNanos: unixNanos(1_700_000_000), MaxEndNanos: unixNanos(1_700_000_060)}
	start, end, err := opts.resolveWindow(profile, time.Now())
	require.NoError(t, err)
	wantStart, _ := dsquery.ParseTime("2023-11-14T00:00:00Z", time.Now())
	wantEnd, _ := dsquery.ParseTime("2023-11-14T06:00:00Z", time.Now())
	assert.Equal(t, wantStart, start)
	assert.Equal(t, wantEnd, end)
}

func TestResolveWindow_NoSeedTimestampsErrors(t *testing.T) {
	opts := &baselineOpts{Window: "30m"}
	_, _, err := opts.resolveWindow(seedProfile{HasTimeRange: false}, time.Now())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--from/--to")
}

func TestValidate_RejectsNegativeAndInvalidWindow(t *testing.T) {
	require.NoError(t, newTestOpts("30m").Validate())

	err := newTestOpts("-1h").Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--window")

	err = newTestOpts("nonsense").Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--window")
}

func TestValidate_RejectsLimitBelowOne(t *testing.T) {
	for _, limit := range []int{0, -1} {
		opts := newTestOpts("30m")
		opts.Limit = limit

		err := opts.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "--limit")
	}
}

func TestValidate_RejectsEmptyWindow(t *testing.T) {
	opts := newTestOpts("  ")

	err := opts.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--window")
}

func TestValidate_RejectsEmptyFilter(t *testing.T) {
	opts := newTestOpts("30m")
	opts.Filters = []string{`{ span.tenantID = "tenant-a" }`, "  "}

	err := opts.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--filter")
}

func TestSetup_FilterFlagIsRepeatable(t *testing.T) {
	opts := &baselineOpts{}
	flags := pflag.NewFlagSet("test", pflag.ContinueOnError)
	opts.setup(flags)

	require.NoError(t, flags.Parse([]string{
		"--filter", `{ span.tenantID = "tenant-a" }`,
		"--filter", `{ name = "tempopb.Querier/SearchRecent" }`,
	}))
	assert.Equal(t, []string{
		`{ span.tenantID = "tenant-a" }`,
		`{ name = "tempopb.Querier/SearchRecent" }`,
	}, opts.Filters)
}

func TestBaselineCmd_PartialSeedConstructsSearchRequestAndReportsWarnings(t *testing.T) {
	testutils.SandboxConfigEnv(t)

	const seedID = "00000000000000000000000000000001"
	var gotQuery, gotStart, gotEnd, gotLimit string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bootdata", "/apis/iam.grafana.app/v0alpha1/whoami":
			http.Error(w, `{"message":"not a cloud stack"}`, http.StatusNotFound)
		case "/api/datasources/proxy/uid/tempo-uid/api/v2/traces/" + seedID:
			w.Header().Set("Content-Type", "application/json")
			assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{
				"trace":   otlpTrace(),
				"partial": true,
			}))
		case "/api/datasources/proxy/uid/tempo-uid/api/search":
			gotQuery = r.URL.Query().Get("q")
			gotStart = r.URL.Query().Get("start")
			gotEnd = r.URL.Query().Get("end")
			gotLimit = r.URL.Query().Get("limit")

			traces := make([]map[string]any, 0, 21)
			for i := 1; i <= 21; i++ {
				traces = append(traces, map[string]any{"traceID": fmt.Sprintf("candidate-%02d", i)})
			}
			w.Header().Set("Content-Type", "application/json")
			assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{"traces": traces}))
		default:
			t.Fatalf("unexpected request path: %s", r.URL.Path)
		}
	}))
	defer srv.Close()

	cfgFile := writeBaselineTestConfig(t, `
contexts:
  default:
    grafana:
      server: "`+srv.URL+`"
      token: "test-token"
      org-id: 1
      tls:
        insecure-skip-verify: true
    datasources:
      tempo: tempo-uid
current-context: default
`)
	loader := &providers.ConfigLoader{}
	loader.SetConfigFile(cfgFile)

	cmd := BaselineCmd(loader)
	root := &cobra.Command{Use: "test"}
	root.AddCommand(cmd)
	var stdout, stderr bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetArgs([]string{"baseline", seedID, "-o", "json"})

	require.NoError(t, root.Execute())
	assert.Equal(t,
		`{ trace:rootService = "checkout" && trace:rootName = "POST /checkout" && trace:id != "00000000000000000000000000000001" } && { name = "POST /checkout" && span:status != error && nestedSetParent = -1 } && { resource.service.name = "postgres" }`,
		gotQuery,
	)
	assert.Equal(t, "1699998200", gotStart)
	assert.Equal(t, "1700001800", gotEnd)
	assert.Equal(t, "21", gotLimit) // --limit 20 + truncation probe

	var env struct {
		Type          string `json:"type"`
		SchemaVersion string `json:"schema_version"`
		Metadata      struct {
			Truncated bool `json:"truncated"`
			Limits    struct {
				Requested *int `json:"requested"`
			} `json:"limits"`
			Counts struct {
				Returned int  `json:"returned"`
				Total    *int `json:"total"`
			} `json:"counts"`
			Filters struct {
				Applied   map[string]any `json:"applied"`
				Available []string       `json:"available"`
			} `json:"filters"`
			Next    *string        `json:"next"`
			Context map[string]any `json:"context"`
		} `json:"metadata"`
		Items []tempo.BaselineCandidate `json:"items"`
	}
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &env))
	assert.Equal(t, "gcx.list", env.Type)
	assert.Equal(t, "1", env.SchemaVersion)
	require.Len(t, env.Items, 20)
	assert.Equal(t, "candidate-01", env.Items[0].TraceID)
	assert.True(t, env.Metadata.Truncated)
	assert.Equal(t, 20, env.Metadata.Counts.Returned)
	assert.Nil(t, env.Metadata.Counts.Total)
	require.NotNil(t, env.Metadata.Limits.Requested)
	assert.Equal(t, 20, *env.Metadata.Limits.Requested)
	assert.Equal(t, []string{"--filter", "--from", "--to", "--window"}, env.Metadata.Filters.Available)
	assert.Equal(t, map[string]any{"--window": "30m"}, env.Metadata.Filters.Applied)
	require.NotNil(t, env.Metadata.Next)
	if runtime.GOOS == "windows" {
		assert.Contains(t, *env.Metadata.Next, "'--limit' '40'")
	} else {
		assert.Contains(t, *env.Metadata.Next, "--limit 40")
	}
	assert.Equal(t, seedID, env.Metadata.Context["seedTraceID"])
	assert.Equal(t, true, env.Metadata.Context["seedPartial"])
	for _, k := range []string{"seedSpanCount", "seedServiceCount", "query"} {
		assert.Contains(t, env.Metadata.Context, k)
	}
	assert.Equal(t, gotQuery, env.Metadata.Context["query"])
	assert.NotContains(t, stdout.String(), "list_meta")
	assert.NotContains(t, stdout.String(), `"candidates"`)
	assert.Contains(t, stderr.String(), fmt.Sprintf(`warn: seed trace %q is partial; baseline retrieval uses only the spans returned by Tempo`, seedID))
	assert.Contains(t, stderr.String(), "showing first 20; more results are available")
}

func writeBaselineTestConfig(t *testing.T, content string) string {
	t.Helper()
	path := t.TempDir() + "/config.yaml"
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

// otlpTrace builds a minimal OTLP-shaped trace with two resources: a root span
// (no parent) in "checkout" and a child span in "postgres".
func otlpTrace() map[string]any {
	return map[string]any{
		"resourceSpans": []any{
			map[string]any{
				"resource": map[string]any{
					"attributes": []any{
						map[string]any{"key": "service.name", "value": map[string]any{"stringValue": "checkout"}},
					},
				},
				"scopeSpans": []any{
					map[string]any{
						"spans": []any{
							map[string]any{
								"name":              "POST /checkout",
								"spanId":            "aaaa",
								"startTimeUnixNano": "1700000000000000000",
								"endTimeUnixNano":   "1700000000500000000",
							},
						},
					},
				},
			},
			map[string]any{
				"resource": map[string]any{
					"attributes": []any{
						map[string]any{"key": "service.name", "value": map[string]any{"stringValue": "postgres"}},
					},
				},
				"scopeSpans": []any{
					map[string]any{
						"spans": []any{
							map[string]any{
								"name":              "SELECT",
								"spanId":            "bbbb",
								"parentSpanId":      "aaaa",
								"startTimeUnixNano": "1700000000100000000",
								"endTimeUnixNano":   "1700000000900000000",
							},
						},
					},
				},
			},
		},
	}
}

func TestParseSeedTrace(t *testing.T) {
	p := parseSeedTrace(otlpTrace())
	assert.Equal(t, "checkout", p.RootService)
	assert.Equal(t, "POST /checkout", p.RootOperation)
	assert.True(t, p.HasTimeRange)
	assert.Equal(t, uint64(1700000000000000000), p.MinStartNanos)
	assert.Equal(t, uint64(1700000000900000000), p.MaxEndNanos)
	assert.Equal(t, 2, p.SpanCount)
	assert.Equal(t, map[string]int{"checkout": 1, "postgres": 1}, p.ServiceSpans)
}

func TestParseSeedTrace_NoRootSpan(t *testing.T) {
	// Every span has a parent and no timestamps → no root, no time range.
	trace := map[string]any{
		"resourceSpans": []any{
			map[string]any{
				"resource": map[string]any{
					"attributes": []any{
						map[string]any{"key": "service.name", "value": map[string]any{"stringValue": "svc"}},
					},
				},
				"scopeSpans": []any{
					map[string]any{
						"spans": []any{
							map[string]any{"name": "child", "parentSpanId": "xyz"},
						},
					},
				},
			},
		},
	}
	p := parseSeedTrace(trace)
	assert.Empty(t, p.RootService)
	assert.Empty(t, p.RootOperation)
	assert.False(t, p.HasTimeRange)
	assert.Equal(t, map[string]int{"svc": 1}, p.ServiceSpans)
}

func TestParseSeedTrace_CountsSpansWithoutServiceName(t *testing.T) {
	trace := map[string]any{
		"resourceSpans": []any{
			map[string]any{
				"scopeSpans": []any{
					map[string]any{
						"spans": []any{
							map[string]any{"name": "unattributed", "parentSpanId": "parent"},
						},
					},
				},
			},
		},
	}

	p := parseSeedTrace(trace)
	assert.Equal(t, 1, p.SpanCount)
	assert.Empty(t, p.ServiceSpans)
}

func TestParseSeedTrace_SkipsZeroTimestamps(t *testing.T) {
	// The first span has no start timestamp (only an end); a later span carries
	// the real earliest start. MinStartNanos must reflect the real earliest
	// timestamp, not be poisoned to 0 (which would push the window back to 1970).
	trace := map[string]any{
		"resourceSpans": []any{
			map[string]any{
				"resource": map[string]any{
					"attributes": []any{
						map[string]any{"key": "service.name", "value": map[string]any{"stringValue": "svc"}},
					},
				},
				"scopeSpans": []any{
					map[string]any{
						"spans": []any{
							// Root span missing startTimeUnixNano.
							map[string]any{"name": "root", "endTimeUnixNano": "1700000000900000000"},
							// Child carries the real earliest start.
							map[string]any{"name": "child", "parentSpanId": "x", "startTimeUnixNano": "1700000000200000000", "endTimeUnixNano": "1700000000500000000"},
						},
					},
				},
			},
		},
	}
	p := parseSeedTrace(trace)
	assert.True(t, p.HasTimeRange)
	assert.Equal(t, uint64(1700000000200000000), p.MinStartNanos)
	assert.Equal(t, uint64(1700000000900000000), p.MaxEndNanos)
}

func TestParseSeedTrace_RootElectionPrefersTimestampedSpan(t *testing.T) {
	missingStart := map[string]any{
		"name":            "missing-start-root",
		"endTimeUnixNano": "1700000000900000000",
	}
	timestamped := map[string]any{
		"name":              "timestamped-root",
		"startTimeUnixNano": "1700000000000000000",
		"endTimeUnixNano":   "1700000000500000000",
	}

	for _, tc := range []struct {
		name  string
		spans []any
	}{
		{name: "missing start before timestamped root", spans: []any{missingStart, timestamped}},
		{name: "missing start after timestamped root", spans: []any{timestamped, missingStart}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			trace := map[string]any{
				"resourceSpans": []any{
					map[string]any{
						"resource": map[string]any{
							"attributes": []any{
								map[string]any{"key": "service.name", "value": map[string]any{"stringValue": "checkout"}},
							},
						},
						"scopeSpans": []any{
							map[string]any{"spans": tc.spans},
						},
					},
				},
			}

			profile := parseSeedTrace(trace)
			assert.Equal(t, "checkout", profile.RootService)
			assert.Equal(t, "timestamped-root", profile.RootOperation)
		})
	}
}

func TestFoldTimeRange(t *testing.T) {
	var p seedProfile
	p.foldTimeRange(0, 0) // both absent → no range established
	assert.False(t, p.HasTimeRange)

	p.foldTimeRange(200, 500)
	p.foldTimeRange(0, 900) // zero start ignored; 900 extends the max
	p.foldTimeRange(100, 0) // 100 extends the min; zero end ignored
	assert.True(t, p.HasTimeRange)
	assert.Equal(t, uint64(100), p.MinStartNanos)
	assert.Equal(t, uint64(900), p.MaxEndNanos)
}

func TestBuildBaselineQuery(t *testing.T) {
	q := buildBaselineQuery("00000000000000000000000000000001", "checkout", "POST /checkout", nil, nil)
	assert.Equal(t,
		`{ trace:rootService = "checkout" && trace:rootName = "POST /checkout" && trace:id != "00000000000000000000000000000001" } && { name = "POST /checkout" && span:status != error && nestedSetParent = -1 }`,
		q,
	)
}

func TestBuildBaselineQuery_TopologyFingerprint(t *testing.T) {
	q := buildBaselineQuery("abc123", "checkout", "POST /checkout", []string{"payments", "postgres"}, nil)
	assert.Equal(t,
		`{ trace:rootService = "checkout" && trace:rootName = "POST /checkout" && trace:id != "abc123" } && { name = "POST /checkout" && span:status != error && nestedSetParent = -1 } && { resource.service.name = "payments" } && { resource.service.name = "postgres" }`,
		q,
	)
}

func TestBuildBaselineQuery_Filters(t *testing.T) {
	q := buildBaselineQuery("abc123", "checkout", "POST /checkout", []string{"postgres"}, []string{
		`{ span.tenantID = "tenant-a" }`,
		`{ resource.k8s.cluster.name = "prod" }`,
	})
	assert.Equal(t,
		`{ trace:rootService = "checkout" && trace:rootName = "POST /checkout" && trace:id != "abc123" } && { name = "POST /checkout" && span:status != error && nestedSetParent = -1 } && ({ span.tenantID = "tenant-a" }) && ({ resource.k8s.cluster.name = "prod" }) && { resource.service.name = "postgres" }`,
		q,
	)
}

func TestBuildBaselineQuery_QuotesSpecialChars(t *testing.T) {
	q := buildBaselineQuery("abc123", "svc\"x", "op\\y", []string{"weird\"svc"}, nil)
	// strconv.Quote escapes embedded quotes/backslashes so the TraceQL stays valid.
	assert.Contains(t, q, `trace:rootService = "svc\"x"`)
	assert.Contains(t, q, `name = "op\\y"`)
	assert.Contains(t, q, `resource.service.name = "weird\"svc"`)
}

func TestDownstreamServices(t *testing.T) {
	seed := map[string]int{
		"checkout": 10, // root, excluded
		"payments": 5,
		"postgres": 8,
		"cache":    2,
		"":         3, // no service name, excluded
	}
	// Ordered by span count desc, name tie-break; root and "" excluded.
	assert.Equal(t, []string{"postgres", "payments", "cache"}, downstreamServices(seed, "checkout", 3))
	// n caps the result.
	assert.Equal(t, []string{"postgres", "payments"}, downstreamServices(seed, "checkout", 2))
	// Single-service trace → no downstream.
	assert.Empty(t, downstreamServices(map[string]int{"checkout": 4}, "checkout", 3))
}

func TestBuildBaselineResult_EmptyCandidatesSerializeAsArray(t *testing.T) {
	result := buildBaselineResult("seed-id", seedProfile{}, nil, "{ }")

	payload, err := json.Marshal(result)
	require.NoError(t, err)
	assert.Contains(t, string(payload), `"candidates":[]`)
	assert.NotContains(t, string(payload), `"list_meta"`)
}

func TestBaselineEnvelopeYAMLKeyOrder(t *testing.T) {
	// The yaml codec registered by dsquery must keep the envelope order.
	items, r := cmdio.OverFetchedList([]tempo.BaselineCandidate{{TraceID: "c1"}}, 5)
	flags := pflag.NewFlagSet("t", pflag.ContinueOnError)
	page := cmdio.NewListPage(items, r, flags, cmdio.ListOptions{Context: map[string]any{"seedTraceID": "s"}})
	opts := &cmdio.Options{}
	dsquery.RegisterCodecs(opts, false)
	opts.BindFlags(flags)
	opts.OutputFormat = "yaml"
	require.NoError(t, opts.Validate())

	var buf bytes.Buffer
	require.NoError(t, cmdio.EncodeList(opts, &buf, page, &tempo.BaselineResult{Candidates: items}))
	out := buf.String()
	assert.IsIncreasing(t, []int{
		strings.Index(out, "type: gcx.list"),
		strings.Index(out, "\nschema_version:"),
		strings.Index(out, "\nmetadata:"),
		strings.Index(out, "\nitems:"),
	})
	assert.Contains(t, out, "seedTraceID: s")
}

func TestBuildBaselineResult(t *testing.T) {
	profile := seedProfile{
		SpanCount:    7,
		ServiceSpans: map[string]int{"checkout": 4, "postgres": 2},
	}
	resp := &tempo.SearchResponse{Traces: []tempo.SearchTrace{
		{TraceID: "exact", RootServiceName: "checkout", RootTraceName: "POST /x", DurationMs: 30,
			ServiceStats: map[string]tempo.ServiceStats{"checkout": {SpanCount: 4}, "postgres": {SpanCount: 2, ErrorCount: 2}}},
		{TraceID: "far", RootServiceName: "checkout", RootTraceName: "POST /x", DurationMs: 90,
			ServiceStats: map[string]tempo.ServiceStats{"checkout": {SpanCount: 40}}},
		{TraceID: "unknown", RootServiceName: "checkout", RootTraceName: "POST /x", DurationMs: 10},
	}}

	result := buildBaselineResult("seed-id", profile, resp, "{ }")

	assert.Equal(t, "seed-id", result.SeedTraceID)
	assert.Equal(t, 7, result.SeedSpanCount)
	assert.Equal(t, 2, result.SeedServiceCount)
	require.Len(t, result.Candidates, 3)

	first := result.Candidates[0]
	assert.Equal(t, "exact", first.TraceID)
	require.NotNil(t, first.SpanCount)
	require.NotNil(t, first.ServiceCount)
	require.NotNil(t, first.ErrorCount)
	assert.Equal(t, 6, *first.SpanCount)
	assert.Equal(t, 2, *first.ServiceCount)
	assert.Equal(t, 2, *first.ErrorCount)

	second := result.Candidates[1]
	require.NotNil(t, second.SpanCount)
	require.NotNil(t, second.ServiceCount)
	require.NotNil(t, second.ErrorCount)
	assert.Equal(t, 40, *second.SpanCount)
	assert.Equal(t, 1, *second.ServiceCount)
	assert.Zero(t, *second.ErrorCount)

	unknown := result.Candidates[2]
	assert.Nil(t, unknown.SpanCount)
	assert.Nil(t, unknown.ServiceCount)
	assert.Nil(t, unknown.ErrorCount)
}

// runBaseline runs `baseline` against a stand-in Tempo whose search returns
// the given number of candidates, the first with service stats.
func runBaseline(t *testing.T, candidates int, args ...string) string {
	t.Helper()
	testutils.SandboxConfigEnv(t)
	const seedID = "00000000000000000000000000000001"
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bootdata", "/apis/iam.grafana.app/v0alpha1/whoami":
			http.Error(w, `{"message":"not a cloud stack"}`, http.StatusNotFound)
		case "/api/datasources/proxy/uid/tempo-uid/api/v2/traces/" + seedID:
			w.Header().Set("Content-Type", "application/json")
			assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{"trace": otlpTrace()}))
		case "/api/datasources/proxy/uid/tempo-uid/api/search":
			traces := make([]map[string]any, 0, candidates)
			for i := 1; i <= candidates; i++ {
				tr := map[string]any{"traceID": fmt.Sprintf("candidate-%02d", i), "rootServiceName": "checkout"}
				if i == 1 {
					tr["serviceStats"] = map[string]any{"checkout": map[string]any{"spanCount": 4, "errorCount": 2}}
				}
				traces = append(traces, tr)
			}
			w.Header().Set("Content-Type", "application/json")
			assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{"traces": traces}))
		default:
			t.Fatalf("unexpected request path: %s", r.URL.Path)
		}
	}))
	t.Cleanup(srv.Close)

	loader := &providers.ConfigLoader{}
	loader.SetConfigFile(writeBaselineTestConfig(t, `
contexts:
  default:
    grafana:
      server: "`+srv.URL+`"
      token: "test-token"
      org-id: 1
      tls:
        insecure-skip-verify: true
    datasources:
      tempo: tempo-uid
current-context: default
`))
	root := &cobra.Command{Use: "test"}
	root.AddCommand(BaselineCmd(loader))
	var stdout bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&bytes.Buffer{})
	root.SetArgs(append([]string{"baseline", seedID}, args...))
	require.NoError(t, root.Execute())
	return stdout.String()
}

type baselineFilters struct {
	Metadata struct {
		Filters struct {
			Applied   map[string]any `json:"applied"`
			Available []string       `json:"available"`
		} `json:"filters"`
	} `json:"metadata"`
}

func TestBaselineCmd_WindowIsAFilterOnlyWithoutAnExplicitRange(t *testing.T) {
	var got baselineFilters

	stdout := runBaseline(t, 2, "-o", "json", "--window", "1h")
	require.NoError(t, json.Unmarshal([]byte(stdout), &got))
	assert.Equal(t, map[string]any{"--window": "1h"}, got.Metadata.Filters.Applied)
	assert.Contains(t, got.Metadata.Filters.Available, "--window")

	stdout = runBaseline(t, 2, "-o", "json", "--window", "1h", "--from", "2023-11-14T22:00:00Z", "--to", "2023-11-14T23:00:00Z")
	got = baselineFilters{}
	require.NoError(t, json.Unmarshal([]byte(stdout), &got))
	assert.NotContains(t, got.Metadata.Filters.Applied, "--window", "--window is ignored when --from/--to set the range")
	assert.NotContains(t, got.Metadata.Filters.Available, "--window")
	assert.Equal(t, "2023-11-14T22:00:00Z", got.Metadata.Filters.Applied["--from"])
}

func TestBaselineCmd_JSONFieldSelectionTargetsItems(t *testing.T) {
	stdout := runBaseline(t, 3, "--json", "traceID,errorCount")

	var got map[string]any
	require.NoError(t, json.Unmarshal([]byte(stdout), &got))
	assert.Equal(t, "gcx.list", got["type"])
	assert.Equal(t, "1", got["schema_version"])
	assert.NotContains(t, got, "traceID", "fields are selected per item, not on the envelope")

	items, ok := got["items"].([]any)
	require.True(t, ok)
	require.Len(t, items, 3)
	first, ok := items[0].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, map[string]any{"traceID": "candidate-01", "errorCount": float64(2)}, first)
	second, ok := items[1].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, map[string]any{"traceID": "candidate-02", "errorCount": nil}, second, "missing counts stay null")

	md, ok := got["metadata"].(map[string]any)
	require.True(t, ok, "metadata survives field selection")
	ctx, ok := md["context"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "00000000000000000000000000000001", ctx["seedTraceID"])
	assert.Contains(t, ctx, "query")
}
