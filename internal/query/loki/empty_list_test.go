package loki_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/query/loki"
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
		call func(*loki.Client) (any, error)
		want string
	}{
		{"labels", `{"data":null}`, func(c *loki.Client) (any, error) {
			return c.Labels(ctx, "uid", "")
		}, `{"status":"","data":[]}`},
		{"label values", `{"data":null}`, func(c *loki.Client) (any, error) {
			return c.LabelValues(ctx, "uid", "job", "")
		}, `{"status":"","data":[]}`},
		{"series", `{"data":null}`, func(c *loki.Client) (any, error) {
			return c.Series(ctx, "uid", []string{`{job="a"}`})
		}, `{"status":"","data":[]}`},
		{"patterns", `{"data":null}`, func(c *loki.Client) (any, error) {
			return c.Patterns(ctx, "uid", `{job="a"}`, time.Unix(1, 0), time.Unix(2, 0), "")
		}, `{"status":"","data":[]}`},
	}

	for _, tt := range tests {
		for body, payload := range map[string]string{"omitted": `{}`, "null": tt.null} {
			t.Run(tt.name+" "+body, func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					_, _ = w.Write([]byte(payload))
				}))
				defer server.Close()

				client, err := loki.NewClient(config.NamespacedRESTConfig{Config: rest.Config{Host: server.URL}, Namespace: "default"})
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
