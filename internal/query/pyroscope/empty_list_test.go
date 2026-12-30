package pyroscope_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/query/pyroscope"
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
		call func(*pyroscope.Client) (any, error)
		want string
	}{
		{"profile types", `{"profileTypes":null}`, func(c *pyroscope.Client) (any, error) {
			return c.ProfileTypes(ctx, "uid", pyroscope.ProfileTypesRequest{})
		}, `{"profileTypes":[]}`},
		{"label names", `{"names":null}`, func(c *pyroscope.Client) (any, error) {
			return c.LabelNames(ctx, "uid", pyroscope.LabelNamesRequest{})
		}, `{"names":[]}`},
		{"label values", `{"names":null}`, func(c *pyroscope.Client) (any, error) {
			return c.LabelValues(ctx, "uid", pyroscope.LabelValuesRequest{Name: "job"})
		}, `{"names":[]}`},
	}

	for _, tt := range tests {
		for body, payload := range map[string]string{"omitted": `{}`, "null": tt.null} {
			t.Run(tt.name+" "+body, func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					_, _ = w.Write([]byte(payload))
				}))
				defer server.Close()

				client, err := pyroscope.NewClient(config.NamespacedRESTConfig{Config: rest.Config{Host: server.URL}, Namespace: "default"})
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
