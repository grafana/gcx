package tempo_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/query/tempo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/rest"
)

// An omitted or null list must encode as empty, not as null.
func TestClientEncodesEmptyLists(t *testing.T) {
	ctx := context.Background()

	tests := []struct {
		name string
		null string
		call func(*tempo.Client) (any, error)
		want string
	}{
		{"search", `{"traces":null}`, func(c *tempo.Client) (any, error) {
			return c.Search(ctx, "uid", tempo.SearchRequest{})
		}, `{"traces":[]}`},
		{"tags", `{"scopes":null}`, func(c *tempo.Client) (any, error) {
			return c.Tags(ctx, "uid", tempo.TagsRequest{})
		}, `{"scopes":[]}`},
		{"tag values", `{"tagValues":null}`, func(c *tempo.Client) (any, error) {
			return c.TagValues(ctx, "uid", tempo.TagValuesRequest{Tag: "name"})
		}, `{"tagValues":[]}`},
		{"metrics range", `{"series":null}`, func(c *tempo.Client) (any, error) {
			return c.MetricsRange(ctx, "uid", tempo.MetricsRequest{})
		}, `{"series":[]}`},
		{"metrics instant", `{"series":null}`, func(c *tempo.Client) (any, error) {
			return c.MetricsInstant(ctx, "uid", tempo.MetricsRequest{})
		}, `{"series":[]}`},
	}

	for _, tt := range tests {
		for body, payload := range map[string]string{"omitted": `{}`, "null": tt.null} {
			t.Run(tt.name+" "+body, func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					_, _ = w.Write([]byte(payload))
				}))
				defer server.Close()

				client, err := tempo.NewClient(config.NamespacedRESTConfig{Config: rest.Config{Host: server.URL}, Namespace: "default"})
				require.NoError(t, err)

				resp, err := tt.call(client)
				require.NoError(t, err)

				out, err := json.Marshal(resp)
				require.NoError(t, err)
				assert.JSONEq(t, tt.want, string(out))
			})
		}
	}
}
