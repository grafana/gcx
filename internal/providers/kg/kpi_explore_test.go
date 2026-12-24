package kg_test

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"regexp"
	"testing"

	internalconfig "github.com/grafana/gcx/internal/config"
	dsquery "github.com/grafana/gcx/internal/datasources/query"
	"github.com/grafana/gcx/internal/providers/kg"
	"github.com/grafana/gcx/internal/query/knowledgegraph"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/rest"
)

const kpiTestGrafanaURL = "https://grafana.example"

// explorePane decodes the single pane of an Explore URL.
func explorePane(t *testing.T, raw string) map[string]any {
	t.Helper()
	u, err := url.Parse(raw)
	require.NoError(t, err)
	assert.Equal(t, "/explore", u.Path)
	var panes map[string]map[string]any
	require.NoError(t, json.Unmarshal([]byte(u.Query().Get("panes")), &panes))
	require.Len(t, panes, 1)
	for _, pane := range panes {
		return pane
	}
	return nil
}

// paneQuery returns the single query of an Explore pane.
func paneQuery(t *testing.T, pane map[string]any) map[string]any {
	t.Helper()
	queries, ok := pane["queries"].([]any)
	require.True(t, ok)
	require.Len(t, queries, 1)
	q, ok := queries[0].(map[string]any)
	require.True(t, ok)
	return q
}

func TestKPIExploreURL(t *testing.T) {
	cypher := "MATCH (n:Service {name: 'checkout'}) RETURN n LIMIT 10"
	raw := kg.KPIExploreURL(kpiTestGrafanaURL, dsquery.ExploreQuery{
		DatasourceUID: kpiTestUID, From: "now-2h", To: "now",
	}, knowledgegraph.KPIQuery{KPI: "metrics.RequestRate", Cypher: cypher})
	require.NotEmpty(t, raw)

	pane := explorePane(t, raw)
	assert.Equal(t, kpiTestUID, pane["datasource"])
	assert.Equal(t, map[string]any{"from": "now-2h", "to": "now"}, pane["range"])
	assert.Equal(t, map[string]any{
		"refId":       "A",
		"datasource":  map[string]any{"type": "grafana-knowledgegraph-datasource", "uid": kpiTestUID},
		"queryType":   "metrics",
		"queryMode":   "cypher",
		"cypherApi":   "v2",
		"cypherQuery": cypher,
		"kpi":         "RequestRate",
		"kpiFormat":   "time_series",
	}, paneQuery(t, pane), "the editor names KPIs bare")
}

func TestKPIExploreURL_EmptyWithoutParts(t *testing.T) {
	base := dsquery.ExploreQuery{DatasourceUID: kpiTestUID}
	q := knowledgegraph.KPIQuery{KPI: "RequestRate", Cypher: "MATCH (n) RETURN n"}
	assert.Empty(t, kg.KPIExploreURL("", base, q), "no host")
	assert.Empty(t, kg.KPIExploreURL(kpiTestGrafanaURL, dsquery.ExploreQuery{}, q), "no datasource")
	assert.Empty(t, kg.KPIExploreURL(kpiTestGrafanaURL, base, knowledgegraph.KPIQuery{KPI: "RequestRate"}), "no Cypher")
	assert.Empty(t, kg.KPIExploreURL(kpiTestGrafanaURL, base, knowledgegraph.KPIQuery{KPI: "metrics.", Cypher: q.Cypher}), "no KPI name")
	assert.Empty(t, kg.KPIExploreURL(kpiTestGrafanaURL, base, knowledgegraph.KPIQuery{KPI: "custom.Cpu", Cypher: q.Cypher}), "a KPI the editor can't chart")
}

// runKPIQueryLinked runs 'kpi query' against srv with grafanaURL configured,
// and returns its stdout and stderr.
func runKPIQueryLinked(t *testing.T, srv *httptest.Server, grafanaURL string, args ...string) (string, string) {
	t.Helper()
	t.Setenv("GCX_AGENT_MODE", "false")
	cmd := kg.NewKPICommand(&kg.FakeWriteLoader{Cfg: internalconfig.NamespacedRESTConfig{
		Config: rest.Config{Host: srv.URL}, Namespace: "stack-1", GrafanaURL: grafanaURL,
	}})
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs(append([]string{"query", "--cypher", "MATCH (n:Service) RETURN n LIMIT 10", "--share-link"}, args...))
	require.NoError(t, cmd.Execute())
	return stdout.String(), stderr.String()
}

var exploreLinkPattern = regexp.MustCompile(`https://grafana\.example/explore\S*`)

func TestKPIQuery_ShareLink(t *testing.T) {
	for _, tc := range []struct {
		name     string
		args     []string
		kpi      string
		from, to string
	}{
		{name: "default window", args: []string{"RequestRate", "-o", "json"}, kpi: "RequestRate", from: "now-1h", to: "now"},
		{name: "qualified KPI", args: []string{"metrics.RequestRate", "-o", "json"}, kpi: "RequestRate", from: "now-1h", to: "now"},
		{name: "since", args: []string{"RequestRate", "-o", "json", "--since", "2h"}, kpi: "RequestRate", from: "now-7200s", to: "now"},
		{name: "compound since", args: []string{"RequestRate", "-o", "json", "--since", "1h30m"}, kpi: "RequestRate", from: "now-5400s", to: "now"},
		{name: "from and to in Unix seconds", args: []string{"RequestRate", "-o", "json", "--from", "1700000000", "--to", "1700003600"}, kpi: "RequestRate", from: "1700000000000", to: "1700003600000"},
		{name: "table output", args: []string{"RequestRate"}, kpi: "RequestRate", from: "now-1h", to: "now"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &kpiFakeGrafana{catalog: enabledCatalog(), query: kpiFrames}
			stdout, stderr := runKPIQueryLinked(t, f.serve(t), kpiTestGrafanaURL, tc.args...)
			assert.NotEmpty(t, stdout, "the result still goes to stdout")
			assert.NotContains(t, stdout, "explore", "the link goes to stderr")

			link := exploreLinkPattern.FindString(stderr)
			require.NotEmpty(t, link, "stderr: %s", stderr)
			pane := explorePane(t, link)
			assert.Equal(t, map[string]any{"from": tc.from, "to": tc.to}, pane["range"])
			q := paneQuery(t, pane)
			assert.Equal(t, tc.kpi, q["kpi"])
			assert.Equal(t, "MATCH (n:Service) RETURN n LIMIT 10", q["cypherQuery"])
			assert.Equal(t, map[string]any{"type": "grafana-knowledgegraph-datasource", "uid": kpiTestUID}, q["datasource"])
		})
	}
}

func TestKPIQuery_ShareLinkWithoutGrafanaURLWarns(t *testing.T) {
	f := &kpiFakeGrafana{catalog: enabledCatalog(), query: kpiFrames}
	stdout, stderr := runKPIQueryLinked(t, f.serve(t), "", "RequestRate", "-o", "json")
	assert.NotEmpty(t, stdout, "the result is still written")
	assert.Contains(t, stderr, "no Grafana Explore URL could be built")
}
