//nolint:modernize // new(expr) is not valid Go syntax - linter is wrong
package definitions_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/providers/slo/definitions"
	"github.com/grafana/gcx/internal/query/prometheus"
	"k8s.io/client-go/rest"
)

//nolint:modernize // ptr() creates pointer to value, not pointer to type like new()
func ptr(f float64) *float64 { return &f }

//nolint:modernize // ptr() creates pointer to value, not pointer to type
func TestComputeStatus(t *testing.T) {
	tests := []struct {
		name      string
		slo       definitions.Slo
		sli       *float64
		objective float64
		want      string
	}{
		{
			name:      "OK when SLI meets objective",
			slo:       definitions.Slo{},
			sli:       ptr(0.999),
			objective: 0.995,
			want:      "OK",
		},
		{
			name:      "OK when SLI equals objective",
			slo:       definitions.Slo{},
			sli:       ptr(0.995),
			objective: 0.995,
			want:      "OK",
		},
		{
			name:      "BREACHING when SLI below objective",
			slo:       definitions.Slo{},
			sli:       ptr(0.990),
			objective: 0.995,
			want:      "BREACHING",
		},
		{
			name:      "NODATA when SLI is nil",
			slo:       definitions.Slo{},
			sli:       nil,
			objective: 0.995,
			want:      "NODATA",
		},
		{
			name: "lifecycle status creating",
			slo: definitions.Slo{
				ReadOnly: &definitions.ReadOnly{
					Status: &definitions.Status{Type: "creating"},
				},
			},
			sli:       nil,
			objective: 0.995,
			want:      "Creating",
		},
		{
			name: "lifecycle status error",
			slo: definitions.Slo{
				ReadOnly: &definitions.ReadOnly{
					Status: &definitions.Status{Type: "error"},
				},
			},
			sli:       ptr(0.999),
			objective: 0.995,
			want:      "Error",
		},
		{
			name: "running status does not override metric status",
			slo: definitions.Slo{
				ReadOnly: &definitions.ReadOnly{
					Status: &definitions.Status{Type: "running"},
				},
			},
			sli:       ptr(0.999),
			objective: 0.995,
			want:      "OK",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := definitions.ComputeStatus(tt.slo, tt.sli, tt.objective)
			if got != tt.want {
				t.Errorf("ComputeStatus() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestComputeBudget(t *testing.T) {
	tests := []struct {
		name      string
		sli       float64
		objective float64
		want      float64
	}{
		{
			name:      "positive budget",
			sli:       0.9972,
			objective: 0.995,
			want:      0.44, // (0.9972 - 0.995) / (1 - 0.995) = 0.0022 / 0.005 = 0.44
		},
		{
			name:      "negative budget (breaching)",
			sli:       0.9900,
			objective: 0.995,
			want:      -1.0, // (0.990 - 0.995) / (1 - 0.995) = -0.005 / 0.005 = -1.0
		},
		{
			name:      "zero budget (at objective)",
			sli:       0.995,
			objective: 0.995,
			want:      0.0,
		},
		{
			name:      "100% SLI",
			sli:       1.0,
			objective: 0.995,
			want:      1.0,
		},
		{
			name:      "objective at 100%",
			sli:       0.999,
			objective: 1.0,
			want:      0.0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := definitions.ComputeBudget(tt.sli, tt.objective)
			// Use tolerance for floating point comparison.
			diff := got - tt.want
			if diff < -0.001 || diff > 0.001 {
				t.Errorf("ComputeBudget(%v, %v) = %v, want %v", tt.sli, tt.objective, got, tt.want)
			}
		})
	}
}

func TestStatusTableCodec_InvalidType(t *testing.T) {
	codec := definitions.StatusTable().Codec("table")
	var buf bytes.Buffer
	err := codec.Encode(&buf, "invalid")
	if err == nil {
		t.Error("expected error for invalid data type")
	}
}

//nolint:modernize // ptr() creates pointer to value, not pointer to type
func TestBuildStatusResults(t *testing.T) {
	slos := []definitions.Slo{
		{
			UUID: "uuid-1",
			Name: "test-slo",
			Objectives: []definitions.Objective{
				{Value: 0.995, Window: "28d"},
			},
		},
	}

	burnRate := 2.0
	metrics := map[string]definitions.MetricData{
		"uuid-1": {SLI: ptr(0.9972), BurnRate: &burnRate},
	}

	results := definitions.BuildStatusResults(slos, metrics)

	if len(results) != 1 {
		t.Fatalf("expected 1 result, got %d", len(results))
	}

	r := results[0]
	if r.Name != "test-slo" {
		t.Errorf("expected name test-slo, got %s", r.Name)
	}
	if r.Status != "OK" {
		t.Errorf("expected status OK, got %s", r.Status)
	}
	if r.Budget == nil {
		t.Fatal("expected budget to be computed")
	}
	// Budget = (0.9972 - 0.995) / (1 - 0.995) = 0.44.
	diff := *r.Budget - 0.44
	if diff < -0.001 || diff > 0.001 {
		t.Errorf("expected budget ~0.44, got %v", *r.Budget)
	}
	if r.BurnRate == nil {
		t.Fatal("expected burn rate to be populated from metric data")
	}
	if *r.BurnRate != 2.0 {
		t.Errorf("expected burn rate 2.0, got %v", *r.BurnRate)
	}
}

func TestBuildStatusResults_Grouped(t *testing.T) {
	slos := []definitions.Slo{
		{UUID: "grouped", Objectives: []definitions.Objective{{Value: 0.995, Window: "28d"}}},
		{UUID: "single", Objectives: []definitions.Objective{{Value: 0.995, Window: "28d"}}},
	}
	metrics := map[string]definitions.MetricData{
		"grouped": {SLI: ptr(0.9446), GroupSLIs: []float64{1, 0.9446, 0.999, 0.9949}},
		"single":  {SLI: ptr(0.999), GroupSLIs: []float64{0.999}},
	}

	results := definitions.BuildStatusResults(slos, metrics)

	g := results[0]
	if g.Status != "BREACHING" {
		t.Errorf("grouped status = %s, want BREACHING", g.Status)
	}
	if g.Groups == nil || *g.Groups != 4 || g.BreachingGroups == nil || *g.BreachingGroups != 2 {
		t.Errorf("grouped groups = %v, breachingGroups = %v, want 4 and 2", g.Groups, g.BreachingGroups)
	}

	s := results[1]
	if s.Status != "OK" || s.Groups != nil || s.BreachingGroups != nil {
		t.Errorf("ungrouped SLO = %+v, want OK with no group counts", s)
	}
}

func TestFetchMetrics_GroupedReportsWorstSeries(t *testing.T) {
	// One series per group, as grafana_slo_sli_* return for groupByLabels SLOs.
	// The first series is healthy so a first- or last-wins reduction would hide the breach.
	series := map[string][]float64{
		"grafana_slo_sli_window": {1, 0.9446, 0.9995, 0.9949, 1},
		"grafana_slo_sli_1h":     {1, 0.98, 1},
		"grafana_slo_sli_1d":     {1, 0.97, 1},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Queries []struct {
				Expr string `json:"expr"`
			} `json:"queries"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Queries) != 1 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		expr := body.Queries[0].Expr
		var frames []any
		for metric, values := range series {
			if !strings.HasPrefix(expr, metric+"{") {
				continue
			}
			for i, v := range values {
				labels := map[string]string{"grafana_slo_uuid": "grouped", "user_agent": strconv.Itoa(i)}
				frames = append(frames, map[string]any{
					"schema": map[string]any{"fields": []any{
						map[string]any{"name": "Time", "type": "time"},
						map[string]any{"name": "Value", "type": "number", "labels": labels},
					}},
					"data": map[string]any{"values": []any{[]any{float64(1700000000000)}, []any{v}}},
				})
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"results": map[string]any{"A": map[string]any{"frames": frames}}})
	}))
	t.Cleanup(srv.Close)

	client, err := prometheus.NewClient(config.NamespacedRESTConfig{Config: rest.Config{Host: srv.URL}, Namespace: "stacks-12345"})
	if err != nil {
		t.Fatal(err)
	}

	slos := []definitions.Slo{{
		UUID:                  "grouped",
		Objectives:            []definitions.Objective{{Value: 0.995, Window: "28d"}},
		DestinationDatasource: &definitions.DestinationDatasource{UID: "prom"},
	}}
	metrics := definitions.FetchMetrics(context.Background(), client, slos)

	m := metrics["grouped"]
	if m.SLI == nil || *m.SLI != 0.9446 {
		t.Errorf("SLI = %v, want worst group 0.9446", m.SLI)
	}
	if m.SLI1h == nil || *m.SLI1h != 0.98 {
		t.Errorf("SLI1h = %v, want worst group 0.98", m.SLI1h)
	}
	if m.SLI1d == nil || *m.SLI1d != 0.97 {
		t.Errorf("SLI1d = %v, want worst group 0.97", m.SLI1d)
	}

	r := definitions.BuildStatusResults(slos, metrics)[0]
	if r.Status != "BREACHING" {
		t.Errorf("status = %s, want BREACHING", r.Status)
	}
	if r.Groups == nil || *r.Groups != 5 || r.BreachingGroups == nil || *r.BreachingGroups != 2 {
		t.Errorf("groups = %v, breachingGroups = %v, want 5 and 2", r.Groups, r.BreachingGroups)
	}
}
