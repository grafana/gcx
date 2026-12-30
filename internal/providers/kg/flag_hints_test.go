package kg_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"

	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/gcx/internal/providers/kg"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/rest"
)

func kgRootCommand() *cobra.Command { return (&kg.KGProvider{}).Commands()[0] }

func TestKGHelpGraphQueryExampleHasLimit(t *testing.T) {
	cmd := kgRootCommand()
	queries := regexp.MustCompile(`gcx kg graph query "([^"]+)"`).FindAllStringSubmatch(cmd.Long, -1)
	require.NotEmpty(t, queries, "kg --help needs a graph query example")
	for _, q := range queries {
		assert.Regexp(t, `LIMIT \d+$`, q[1])
		assert.Contains(t, q[1], ":CALLS]")
	}
	assert.NotContains(t, cmd.Long, "failure would affect")
}

func TestGraphQueryLimitRequiredError(t *testing.T) {
	for _, tt := range []struct {
		name, query, want string
	}{
		{"no limit", "MATCH (s:Service) RETURN s.name AS name;", "MATCH (s:Service) RETURN s.name AS name LIMIT 50"},
		{"non-literal limit", "MATCH (s:Service) RETURN s.name LIMIT $n", "Use a literal integer, such as LIMIT 50"},
		{"limit in a string", "MATCH (s:Service {name: 'rate-limit'}) RETURN s.name", "MATCH (s:Service {name: 'rate-limit'}) RETURN s.name LIMIT 50"},
		{"limit in a comment", "MATCH (s:Service) /* LIMIT 5 */ RETURN s.name", "/* LIMIT 5 */ RETURN s.name LIMIT 50"},
		{"limit property", "MATCH (s:Service) RETURN s.limit", "MATCH (s:Service) RETURN s.limit LIMIT 50"},
		{"trailing comment", "MATCH (s:Service) RETURN s.name // all", "on a new line"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			pinHumanMode(t)
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				var req kg.CypherQueryRequest
				if assert.NoError(t, json.NewDecoder(r.Body).Decode(&req)) {
					assert.Equal(t, tt.query, req.Query, "the query must be sent as given")
				}
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = fmt.Fprint(w, `{"code":"CYPHER_LIMIT_REQUIRED","message":"LIMIT is required"}`)
			}))
			defer server.Close()
			loader := &kg.FakeWriteLoader{Cfg: config.NamespacedRESTConfig{Config: rest.Config{Host: server.URL}}}
			_, _, err := runKgCommand(t, func() *cobra.Command { return kg.NewGraphQueryCommand(loader) }, []string{tt.query}, "")
			var detailed gcxerrors.DetailedError
			require.ErrorAs(t, err, &detailed)
			assert.Contains(t, detailed.Summary, "CYPHER_LIMIT_REQUIRED")
			require.NotEmpty(t, detailed.Suggestions)
			assert.Contains(t, detailed.Suggestions[0], tt.want)
			assert.Equal(t, 1, calls, "the query must not be retried with a LIMIT added")
		})
	}
}

func TestGraphQueryOtherErrorsUnchanged(t *testing.T) {
	pinHumanMode(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = fmt.Fprint(w, `{"code":"CYPHER_UNBOUNDED_PATH","message":"bound the path"}`)
	}))
	defer server.Close()
	loader := &kg.FakeWriteLoader{Cfg: config.NamespacedRESTConfig{Config: rest.Config{Host: server.URL}}}
	_, _, err := runKgCommand(t, func() *cobra.Command { return kg.NewGraphQueryCommand(loader) }, []string{"MATCH (a)-[*]->(b) RETURN a LIMIT 1"}, "")
	var apiErr *kg.APIError
	require.ErrorAs(t, err, &apiErr)
	var detailed gcxerrors.DetailedError
	assert.NotErrorAs(t, err, &detailed)
}

func TestEntitiesListBareInsight(t *testing.T) {
	pinHumanMode(t)
	_, _, err := runKgCommand(t, kgRootCommand, []string{"entities", "list", "--type", "Service", "--insight"}, "")
	var usage *gcxerrors.UsageError
	require.ErrorAs(t, err, &usage)
	assert.Contains(t, usage.Message, "--insight any")
}

func TestMetaTimeFlagsRejected(t *testing.T) {
	for _, args := range [][]string{
		{"meta", "metrics", "--from", "now-1h", "--to", "now"},
		{"meta", "traces", "--since=1h"},
		{"meta", "logs", "--to", "now"},
		{"meta", "profiles", "--from=now-1h"},
	} {
		t.Run(args[1], func(t *testing.T) {
			pinHumanMode(t)
			_, _, err := runKgCommand(t, kgRootCommand, args, "")
			var usage *gcxerrors.UsageError
			require.ErrorAs(t, err, &usage)
			assert.Contains(t, usage.Message, "does not take a time window")
			assert.Contains(t, usage.Message, "kg meta "+args[1])
		})
	}
}

func TestMetaOtherFlagErrorsUnchanged(t *testing.T) {
	for _, args := range [][]string{
		{"meta", "traces", "--frm", "x"},
		{"meta", "schema", "--bogus"},
	} {
		t.Run(args[1], func(t *testing.T) {
			pinHumanMode(t)
			_, _, err := runKgCommand(t, kgRootCommand, args, "")
			require.ErrorContains(t, err, "unknown flag")
			assert.NotContains(t, err.Error(), "time window")
		})
	}
}
