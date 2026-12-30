package kg

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/agent"
	"github.com/grafana/gcx/internal/config"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/rest"
)

const viewSearchResponse = `{"data":{"lastPage":true,"entities":[{
  "id":382,"name":"cart","type":"Service","active":true,
  "scope":{"env":"prod","namespace":"shop"},
  "properties":{"Discovered":1,"Updated":2,"_definition_source":"metrics","_domain":"metrics",
    "_entity_source_3":"target_info","_expired":3,"job":"shop/cart"},
  "assertion":{"amend":false,"severity":"critical","assertions":[
    {"assertionName":"ErrorRatioBreach","category":"error","entityType":"Service","severity":"critical"}]},
  "connectedAssertion":{"amend":false,"severity":"warning","assertions":[
    {"assertionName":"KubePodCrashLooping","category":"failure","entityType":"Pod","severity":"warning"},
    {"assertionName":"KubePodCrashLooping","category":"failure","entityType":"Pod","severity":"warning"},
    {"assertionName":"KubeContainerOomKiller","category":"failure","entityType":"Pod","severity":"critical"},
    {"assertionName":"KubeContainerOomKiller","category":"failure","entityType":"Node","severity":"critical"},
    {"assertionName":"KubeContainerWaiting","category":"failure","entityType":"Pod","severity":"warning"}]}
},{
  "id":383,"name":"quiet","type":"Service",
  "assertion":{"amend":false},"connectedAssertion":{"amend":false}
}]}}`

const viewCypherSearchResponse = `{"lastPage":true,"entities":[{"type":"Service","name":"cart",
  "properties":{"Discovered":1,"_domain":"metrics","job":"shop/cart"}}],"edges":[]}`

const viewCypherQueryResponse = `{"columns":["n","r","p","number","projected","lookalike","untyped","extra"],"rows":[[
  {"kind":"node","ref":"n0","labels":["Service"],"properties":{"name":"cart","env":"prod","namespace":"shop","_created":1,"_scopes":"env:namespace","Discovered":1,"big":9007199254740993,"q":"a<b"}},
  {"kind":"relationship","ref":"e0","type":"CALLS","startRef":"n0","endRef":"n1","properties":{"_created":1,"_expired":2,"_domain":"core","_rel_source":"metrics","alertBackPropagate":false,"Updated":"mine"}},
  {"kind":"path","nodes":[{"kind":"node","ref":"n0","labels":["Service"],"properties":{"name":"cart","Updated":2}}],"relationships":[]},
  7,
  {"_domain":"core","Updated":2},
  {"kind":"node","ref":"custom","properties":{"Updated":2}},
  {"kind":"relationship","ref":"custom","startRef":"a","endRef":"b","properties":{"_rel_source":"x"}},
  {"kind":"node","ref":"custom","labels":["Report"],"properties":{"Updated":42},"description":"mine"}
]],"stats":{"rowCount":1,"columnCount":8,"elapsedMs":1}}`

// runViewCommand runs a KG command against a fake server and returns stdout,
// with spilling off.
func runViewCommand(t *testing.T, build func(RESTConfigLoader) *cobra.Command, agentMode bool, args ...string) string {
	t.Helper()
	t.Setenv("GCX_AGENT_SPILL_BYTES", "0")
	return runViewCommandKeepingEnv(t, build, agentMode, args...)
}

func runViewCommandKeepingEnv(t *testing.T, build func(RESTConfigLoader) *cobra.Command, agentMode bool, args ...string) string {
	t.Helper()
	agent.SetFlag(agentMode)
	t.Cleanup(func() { agent.SetFlag(false) })
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path[len("/api/plugins/grafana-asserts-app/resources/asserts/api-server"):] {
		case "/v1/search":
			_, _ = fmt.Fprint(w, viewSearchResponse)
		case "/v1/search/cypher":
			_, _ = fmt.Fprint(w, viewCypherSearchResponse)
		case "/v1/query/cypher":
			_, _ = fmt.Fprint(w, viewCypherQueryResponse)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	cmd := build(&FakeWriteLoader{Cfg: config.NamespacedRESTConfig{Config: rest.Config{Host: server.URL}}})
	cmd.SilenceUsage = true
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs(args)
	require.NoError(t, cmd.Execute(), stderr.String())
	return stdout.String()
}

func TestEntitiesListAgentView(t *testing.T) {
	out := runViewCommand(t, newEntitiesListCommand, true, "--type", "Service")
	assert.JSONEq(t, `[
	  {"id":382,"name":"cart","type":"Service","active":true,
	   "scope":{"env":"prod","namespace":"shop"},
	   "properties":{"_domain":"metrics","_expired":3,"job":"shop/cart"},
	   "assertion":{"severity":"critical","assertions":[
	     {"assertionName":"ErrorRatioBreach","category":"error","severity":"critical"}]},
	   "connectedAssertion":{"severity":"warning","assertions":[
	     {"category":"failure","entityType":"Pod","severity":"warning","names":["KubePodCrashLooping","KubeContainerWaiting"]},
	     {"category":"failure","entityType":"Pod","severity":"critical","names":["KubeContainerOomKiller"]},
	     {"category":"failure","entityType":"Node","severity":"critical","names":["KubeContainerOomKiller"]}]}},
	  {"id":383,"name":"quiet","type":"Service"}
	]`, out)
}

// Every explicit way to ask for data returns the fields the agents format drops.
func TestEntitiesListFullOutput(t *testing.T) {
	for _, tt := range []struct {
		name  string
		agent bool
		args  []string
	}{
		{name: "human json", args: []string{"-o", "json"}},
		{name: "human yaml", args: []string{"-o", "yaml"}},
		{name: "agent json", agent: true, args: []string{"-o", "json"}},
		{name: "agent yaml", agent: true, args: []string{"-o", "yaml"}},
		{name: "agent field selection", agent: true, args: []string{"--json", "properties,connectedAssertion"}},
		{name: "agent jq", agent: true, args: []string{"--jq", "."}},
		{name: "agents format with jq", agent: true, args: []string{"-o", "agents", "--jq", "."}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			out := runViewCommand(t, newEntitiesListCommand, tt.agent, append([]string{"--type", "Service"}, tt.args...)...)
			for _, want := range []string{"Discovered", "_entity_source_3"} {
				assert.Contains(t, out, want)
			}
			// entityType Pod is only on the connected assertions.
			assert.Regexp(t, `entityType"?: ?"?Pod\b`, out)
			// The full response repeats a name that the agents view lists once.
			assert.Equal(t, 2, strings.Count(out, "KubePodCrashLooping"))
		})
	}
}

func TestCypherSearchAgentView(t *testing.T) {
	out := runViewCommand(t, newCypherCommand, true, "MATCH (s) RETURN s")
	assert.Contains(t, out, `"properties":{"_domain":"metrics","job":"shop/cart"}`)

	for _, args := range [][]string{{"-o", "json"}, {"-o", "agents", "--jq", "."}} {
		full := runViewCommand(t, newCypherCommand, true, append([]string{"MATCH (s) RETURN s"}, args...)...)
		assert.Contains(t, full, "Discovered", args)
	}
}

func TestGraphQueryAgentView(t *testing.T) {
	out := runViewCommand(t, newGraphQueryCommand, true, "RETURN 1 LIMIT 1")
	var got struct {
		Rows [][]json.RawMessage `json:"rows"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &got))
	require.Len(t, got.Rows, 1)
	row := got.Rows[0]
	// Checked as text: large integers and HTML characters must survive.
	assert.Contains(t, string(row[0]), `"properties":{"_created":1,"_scopes":"env:namespace","big":9007199254740993,"env":"prod","name":"cart","namespace":"shop","q":"a<b"}`)
	assert.JSONEq(t, `{"kind":"relationship","ref":"e0","type":"CALLS","startRef":"n0","endRef":"n1","properties":{"_created":1,"_expired":2,"_domain":"core","Updated":"mine"}}`, string(row[1]))
	assert.JSONEq(t, `{"kind":"path","nodes":[{"kind":"node","ref":"n0","labels":["Service"],"properties":{"name":"cart"}}],"relationships":[]}`, string(row[2]))
	// A projected map is not a graph element, so it stays as the query asked.
	assert.JSONEq(t, `{"_domain":"core","Updated":2}`, string(row[4]))
	assert.JSONEq(t, `{"kind":"node","ref":"custom","properties":{"Updated":2}}`, string(row[5]))
	assert.Contains(t, string(row[6]), "_rel_source")
	assert.Contains(t, string(row[7]), `"Updated":42`)

	for _, args := range [][]string{{"-o", "json"}, {"-o", "agents", "--jq", "."}} {
		full := runViewCommand(t, newGraphQueryCommand, true, append([]string{"RETURN 1 LIMIT 1"}, args...)...)
		assert.Contains(t, full, "alertBackPropagate", args)
		assert.Contains(t, full, "Discovered", args)
	}
}

// A RETURN that builds a map can forge a node, so nothing is trimmed.
func TestGraphQueryAgentViewKeepsBuiltMaps(t *testing.T) {
	out := runViewCommand(t, newGraphQueryCommand, true,
		"MATCH (s:Service {name: 'cart'}) return {kind: 'node'} LIMIT 1")
	assert.Contains(t, out, "_rel_source")
	assert.Contains(t, out, "Discovered")

	// A brace before RETURN is a match pattern.
	out = runViewCommand(t, newGraphQueryCommand, true, "MATCH (s:Service {name: 'cart'}) RETURN s LIMIT 1")
	assert.NotContains(t, out, "Discovered")
}

// A spill file holds the same rendering as inline output.
func TestEntitiesListAgentViewSpill(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	inline := runViewCommand(t, newEntitiesListCommand, true, "--type", "Service")
	t.Setenv("GCX_AGENT_SPILL_BYTES", "1")
	receipt := runViewCommandKeepingEnv(t, newEntitiesListCommand, true, "--type", "Service")
	var got struct {
		SpilledTo string `json:"spilled_to"`
	}
	require.NoError(t, json.Unmarshal([]byte(receipt), &got))
	spilled, err := os.ReadFile(got.SpilledTo)
	require.NoError(t, err)
	assert.Equal(t, inline, string(spilled))
}

func TestAgentViewLeavesInputUnchanged(t *testing.T) {
	results := []SearchResult{{
		Name: "cart", Type: "Service",
		Properties: map[string]any{"Discovered": float64(1), "_definition_source": "metrics"},
		Assertion: map[string]any{"amend": false, "assertions": []any{
			map[string]any{"assertionName": "X", "entityType": "Service"},
		}},
	}}
	before, err := json.Marshal(results)
	require.NoError(t, err)
	agentSearchResults(results)
	after, err := json.Marshal(results)
	require.NoError(t, err)
	assert.Equal(t, string(before), string(after))
}

func TestAgentConnectedAssertion(t *testing.T) {
	assert.Empty(t, agentConnectedAssertion(nil))
	assert.Empty(t, agentConnectedAssertion(map[string]any{"amend": false}))
	assert.Equal(t,
		map[string]any{"assertions": []map[string]any{}},
		agentConnectedAssertion(map[string]any{"assertions": []any{}}))
	assert.Equal(t,
		map[string]any{"amend": true, "assertions": []map[string]any{
			{"severity": "critical", "names": []string{"X"}},
			{"severity": "warning", "names": []string{}},
			{"assertionName": "Y", "names": "theirs"},
		}},
		agentConnectedAssertion(map[string]any{"amend": true, "assertions": []any{
			map[string]any{"severity": "critical", "assertionName": "X"},
			map[string]any{"severity": "warning"},
			map[string]any{"assertionName": "Y", "names": "theirs"},
		}}))
}

// A string is a caller's own property, whatever its name.
func TestAgentPropertiesKeepsCallerStrings(t *testing.T) {
	assert.Equal(t,
		map[string]any{"Discovered": "by hand", "Updated": "2026-12-01"},
		agentProperties(map[string]any{"Discovered": "by hand", "Updated": "2026-12-01", "_definition_source": "api"}))
}
