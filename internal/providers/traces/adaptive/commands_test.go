package traces_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	traces "github.com/grafana/gcx/internal/providers/traces/adaptive"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ---------------------------------------------------------------------------
// ReadPolicyFromFile (via stdin simulation)
// ---------------------------------------------------------------------------

func TestReadPolicyFromFile_JSON(t *testing.T) {
	input := `{"type":"probabilistic","name":"Test Policy","body":{"sampling_percentage":10}}`
	policy, err := traces.ReadPolicyFromReader(strings.NewReader(input))
	require.NoError(t, err)
	assert.Equal(t, "probabilistic", policy.Type)
	assert.Equal(t, "Test Policy", policy.Name)
}

func TestReadPolicyFromFile_YAML(t *testing.T) {
	input := `type: probabilistic
name: Test Policy
body:
  sampling_percentage: 10
`
	policy, err := traces.ReadPolicyFromReader(strings.NewReader(input))
	require.NoError(t, err)
	assert.Equal(t, "probabilistic", policy.Type)
	assert.Equal(t, "Test Policy", policy.Name)
}

func TestReadPolicyFromFile_Invalid(t *testing.T) {
	_, err := traces.ReadPolicyFromReader(strings.NewReader("<<<not valid>>>"))
	require.Error(t, err)
}

// ---------------------------------------------------------------------------
// Integration-style: policies list via test server
// ---------------------------------------------------------------------------

func TestPoliciesList_Integration(t *testing.T) {
	policies := []traces.Policy{
		{ID: "p1", Name: "Sample 10%", Type: "probabilistic"},
		{ID: "p2", Name: "Rate limit", Type: "rate_limiting"},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method)
		assert.Equal(t, "/adaptive-traces/api/v1/policies", r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(policies)
	}))
	defer srv.Close()

	client := traces.NewClient(srv.URL, 42, "test-token", srv.Client())
	got, err := client.ListPolicies(t.Context())
	require.NoError(t, err)
	assert.Equal(t, policies, got)
}

// ---------------------------------------------------------------------------
// Integration-style: policies create via test server
// ---------------------------------------------------------------------------

func TestPoliciesCreate_Integration(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "/adaptive-traces/api/v1/policies", r.URL.Path)

		var p traces.Policy
		if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&p)) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		assert.Equal(t, "probabilistic", p.Type)

		p.ID = "new-id"
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(p)
	}))
	defer srv.Close()

	client := traces.NewClient(srv.URL, 42, "test-token", srv.Client())
	policy := &traces.Policy{Type: "probabilistic", Name: "New Policy"}
	created, err := client.CreatePolicy(t.Context(), policy)
	require.NoError(t, err)
	assert.Equal(t, "new-id", created.ID)
	assert.Equal(t, "New Policy", created.Name)
}

// ---------------------------------------------------------------------------
// ReadConfigFromReader
// ---------------------------------------------------------------------------

func TestReadConfigFromReader(t *testing.T) {
	// sizedYAML returns a valid YAML document of exactly n bytes: one field
	// followed by a comment padded to length. Any prefix that keeps the field
	// line is also valid YAML, which is what makes silent truncation dangerous.
	sizedYAML := func(n int) string {
		head := "default_sampling_percentage: 10\n#"
		return head + strings.Repeat("x", n-len(head))
	}

	tests := []struct {
		name    string
		input   string
		want    traces.Config
		wantErr string
	}{
		{
			name:  "json",
			input: `{"default_sampling_percentage":10,"feature_flags":{"recommendations_enabled":true}}`,
			want: traces.Config{
				"default_sampling_percentage": uint64(10),
				"feature_flags":               map[string]any{"recommendations_enabled": true},
			},
		},
		{
			name: "yaml",
			input: `default_sampling_percentage: 25
feature_flags:
  recommendations_enabled: false
`,
			want: traces.Config{
				"default_sampling_percentage": uint64(25),
				"feature_flags":               map[string]any{"recommendations_enabled": false},
			},
		},
		{
			name:  "empty object is accepted",
			input: "{}",
			want:  traces.Config{},
		},
		{
			name:  "payload at the size limit is accepted",
			input: sizedYAML(traces.MaxConfigFileSize),
			want:  traces.Config{"default_sampling_percentage": uint64(10)},
		},
		{
			name:    "payload over the size limit is rejected, not truncated",
			input:   sizedYAML(traces.MaxConfigFileSize + 1),
			wantErr: "config payload exceeds the 512 KiB limit",
		},
		{
			name:    "empty input is rejected",
			input:   "",
			wantErr: "config payload is empty",
		},
		{
			name:    "whitespace-only input is rejected",
			input:   " \n\t\n",
			wantErr: "config payload is empty",
		},
		{
			// A null that decoded to an empty map would wipe the whole config.
			name:    "null document is rejected",
			input:   "null",
			wantErr: "null was used where mapping is expected",
		},
		{
			name:    "list document is rejected",
			input:   "[]",
			wantErr: "sequence was used where mapping is expected",
		},
		{
			name:    "invalid input",
			input:   "<<<not valid>>>",
			wantErr: "decoding input",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := traces.ReadConfigFromReader(strings.NewReader(tc.input))
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

// ---------------------------------------------------------------------------
// Integration-style: config get + update via test server
// ---------------------------------------------------------------------------

func TestConfig_Integration(t *testing.T) {
	stored := traces.Config{"default_sampling_percentage": 10.0}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/adaptive-traces/api/v1/config", r.URL.Path)
		switch r.Method {
		case http.MethodGet:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(stored)
		case http.MethodPut:
			var next traces.Config
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&next))
			stored = next
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(stored)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer srv.Close()

	client := traces.NewClient(srv.URL, 42, "test-token", srv.Client())

	got, err := client.GetConfig(t.Context())
	require.NoError(t, err)
	assert.Equal(t, traces.Config{"default_sampling_percentage": 10.0}, got)

	updated, err := client.UpdateConfig(t.Context(), traces.Config{
		"default_sampling_percentage": 50.0,
		"feature_flags":               map[string]any{"recommendations_enabled": true},
	})
	require.NoError(t, err)
	assert.InDelta(t, 50.0, updated["default_sampling_percentage"], 1e-9)

	// Confirm round-trip — fetched value reflects the update.
	got, err = client.GetConfig(t.Context())
	require.NoError(t, err)
	assert.InDelta(t, 50.0, got["default_sampling_percentage"], 1e-9)
}

// ---------------------------------------------------------------------------
// Integration-style: policies delete via test server
// ---------------------------------------------------------------------------

func TestPoliciesDelete_Integration(t *testing.T) {
	var deletedIDs []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodDelete, r.Method)
		id := strings.TrimPrefix(r.URL.Path, "/adaptive-traces/api/v1/policies/")
		deletedIDs = append(deletedIDs, id)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	client := traces.NewClient(srv.URL, 42, "test-token", srv.Client())

	require.NoError(t, client.DeletePolicy(t.Context(), "p1"))
	require.NoError(t, client.DeletePolicy(t.Context(), "p2"))
	assert.Equal(t, []string{"p1", "p2"}, deletedIDs)
}
