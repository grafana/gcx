package probes_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/fatih/color"
	"github.com/grafana/gcx/internal/agent"
	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/gcx/internal/providers/synth/probes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These tests pin the agent output contract for the probe commands:
//   - agent mode emits exactly one JSON value on stdout;
//   - create and reset-token return their one-time auth tokens;
//   - partial failures return *gcxerrors.EmittedError with ExitPartialFailure;
//   - explicit -o json/yaml overrides are honored;
//   - advisory notes land on stderr, never stdout.

// probeAPIState drives the fake SM probes API.
type probeAPIState struct {
	mu         sync.Mutex
	probes     []probes.Probe
	failDelete map[int64]bool
}

func newProbeServer(t *testing.T, st *probeAPIState) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()

	mux.HandleFunc("/api/v1/probe/list", func(w http.ResponseWriter, _ *http.Request) {
		st.mu.Lock()
		defer st.mu.Unlock()
		writeJSON(w, st.probes)
	})
	mux.HandleFunc("/api/v1/probe/add", func(w http.ResponseWriter, r *http.Request) {
		var p probes.Probe
		_ = json.NewDecoder(r.Body).Decode(&p)
		p.ID = 99
		writeJSON(w, probes.CreateResponse{Probe: p, Token: "probe-auth-token-abc"})
	})
	mux.HandleFunc("/api/v1/probe/update", func(w http.ResponseWriter, r *http.Request) {
		var m map[string]any
		_ = json.NewDecoder(r.Body).Decode(&m)
		if r.URL.Query().Get("reset-token") != "true" {
			w.WriteHeader(http.StatusBadRequest)
			writeJSON(w, map[string]string{"error": "reset-token query parameter is required"})
			return
		}
		writeJSON(w, map[string]any{"probe": m, "token": "new-probe-auth-token"})
	})
	mux.HandleFunc("/api/v1/probe/delete/", func(w http.ResponseWriter, r *http.Request) {
		idStr := strings.TrimPrefix(r.URL.Path, "/api/v1/probe/delete/")
		var id int64
		_, _ = fmt.Sscanf(idStr, "%d", &id)
		if st.failDelete[id] {
			w.WriteHeader(http.StatusInternalServerError)
			writeJSON(w, map[string]string{"error": "boom"})
			return
		}
		writeJSON(w, map[string]string{"msg": "deleted"})
	})

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// runProbes executes a `probes` subcommand against the fake server, capturing
// stdout and stderr. The command tree is built after the agent flag is set,
// mirroring the real CLI (BindFlags reads agent mode at construction time).
func runProbes(t *testing.T, srvURL string, agentMode bool, stdin string, args ...string) (string, string, error) {
	t.Helper()
	prevNoColor := color.NoColor
	color.NoColor = true
	agent.SetFlag(agentMode)
	t.Cleanup(func() {
		agent.SetFlag(false)
		color.NoColor = prevNoColor
	})

	root := probes.Commands(&fakeProbeLoader{baseURL: srvURL, token: "t", namespace: "default"})
	root.SilenceErrors = true
	root.SilenceUsage = true
	var stdout, stderr bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetIn(strings.NewReader(stdin))
	root.SetArgs(args)
	err := root.ExecuteContext(context.Background())
	return stdout.String(), stderr.String(), err
}

// decodeSingleJSONValue asserts stdout carries exactly one JSON value
// followed by EOF, and returns it.
func decodeSingleJSONValue(t *testing.T, stdout string) any {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(stdout))
	var doc any
	require.NoError(t, dec.Decode(&doc), "stdout must be valid JSON, got: %q", stdout)
	require.ErrorIs(t, dec.Decode(new(any)), io.EOF, "stdout must contain exactly one JSON value, got: %q", stdout)
	return doc
}

// jsonInt converts a JSON-decoded numeric field to int for exact assertions.
func jsonInt(t *testing.T, v any) int {
	t.Helper()
	f, ok := v.(float64)
	require.True(t, ok, "expected JSON number, got %T", v)
	return int(f)
}

func TestProbesCreateOutputContract(t *testing.T) {
	wantHuman := "✔ Created probe \"my-probe\" (id=99)\n" +
		"\nProbe auth token (save this — it cannot be retrieved later):\nprobe-auth-token-abc\n"

	tests := []struct {
		name       string
		agentMode  bool
		extraArgs  []string
		wantStdout string
		checkJSON  bool
		wantInOut  string
	}{
		{
			name:       "human default byte-identical including token block",
			wantStdout: wantHuman,
		},
		{
			name:      "agent mode single JSON document with token field",
			agentMode: true,
			checkJSON: true,
		},
		{
			name:      "explicit -o json override",
			extraArgs: []string{"-o", "json"},
			checkJSON: true,
		},
		{
			name:      "explicit -o yaml override",
			extraArgs: []string{"-o", "yaml"},
			wantInOut: "type: gcx.synth.probe_create",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := newProbeServer(t, &probeAPIState{})

			args := append([]string{"create", "--name", "my-probe"}, tc.extraArgs...)
			stdout, _, err := runProbes(t, srv.URL, tc.agentMode, "", args...)
			require.NoError(t, err)

			if tc.wantStdout != "" {
				assert.Equal(t, tc.wantStdout, stdout)
			}
			if tc.wantInOut != "" {
				assert.Contains(t, stdout, tc.wantInOut)
			}
			if tc.checkJSON {
				doc, ok := decodeSingleJSONValue(t, stdout).(map[string]any)
				require.True(t, ok, "create result must be a JSON object")
				assert.Equal(t, "gcx.synth.probe_create", doc["type"])
				assert.Equal(t, "1", doc["schema_version"])
				assert.Equal(t, "my-probe", doc["name"])
				assert.Equal(t, 99, jsonInt(t, doc["id"]))
				assert.Equal(t, "probe-auth-token-abc", doc["token"],
					"one-time token must be a structured field agents can capture")
			}
		})
	}
}

func TestProbesCreateRejectsInvalidLabels(t *testing.T) {
	for _, label := range []string{"=prod", "  =prod", "env"} {
		t.Run(label, func(t *testing.T) {
			var added atomic.Bool
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				added.Store(true)
				writeJSON(w, probes.CreateResponse{Token: "tok"})
			}))
			t.Cleanup(srv.Close)

			stdout, _, err := runProbes(t, srv.URL, false, "", "create", "--name", "my-probe", "--labels", label)
			require.ErrorContains(t, err, "expected key=value")
			assert.Empty(t, stdout)
			assert.False(t, added.Load(), "an invalid label must not reach the API")
		})
	}
}

func TestProbesDeleteOutputContract(t *testing.T) {
	tests := []struct {
		name       string
		agentMode  bool
		extraArgs  []string
		wantStdout string
		checkJSON  bool
	}{
		{
			name:       "human default byte-identical",
			wantStdout: "✔ Deleted probe 1\n✔ Deleted probe 2\n",
		},
		{
			name:      "agent mode single JSON document",
			agentMode: true,
			checkJSON: true,
		},
		{
			name:      "explicit -o json override",
			extraArgs: []string{"-o", "json"},
			checkJSON: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := newProbeServer(t, &probeAPIState{})

			args := append([]string{"delete", "1", "2", "--force"}, tc.extraArgs...)
			stdout, _, err := runProbes(t, srv.URL, tc.agentMode, "", args...)
			require.NoError(t, err)

			if tc.wantStdout != "" {
				assert.Equal(t, tc.wantStdout, stdout)
			}
			if tc.checkJSON {
				doc, ok := decodeSingleJSONValue(t, stdout).(map[string]any)
				require.True(t, ok)
				assert.Equal(t, "gcx.synth.delete_batch", doc["type"])
				assert.Equal(t, "1", doc["schema_version"])
				assert.Equal(t, []any{"1", "2"}, doc["deleted"])
			}
		})
	}
}

func TestProbesDeletePartialFailure(t *testing.T) {
	tests := []struct {
		name      string
		agentMode bool
	}{
		{name: "human mode"},
		{name: "agent mode", agentMode: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := newProbeServer(t, &probeAPIState{failDelete: map[int64]bool{2: true}})

			stdout, stderr, err := runProbes(t, srv.URL, tc.agentMode, "", "delete", "1", "2", "--force")

			var emitted *gcxerrors.EmittedError
			require.ErrorAs(t, err, &emitted)
			assert.Equal(t, gcxerrors.ExitPartialFailure, emitted.Code)
			assert.Contains(t, stderr, "deleting probe 2")

			if tc.agentMode {
				doc, ok := decodeSingleJSONValue(t, stdout).(map[string]any)
				require.True(t, ok)
				assert.Equal(t, "gcx.synth.delete_batch", doc["type"])
				assert.Equal(t, []any{"1"}, doc["deleted"])
				summary, ok := doc["summary"].(map[string]any)
				require.True(t, ok)
				assert.Equal(t, 1, jsonInt(t, summary["succeeded"]))
				assert.Equal(t, 1, jsonInt(t, summary["failed"]))
			} else {
				assert.Equal(t, "✔ Deleted probe 1\n", stdout)
			}
		})
	}
}

func TestProbesDeletePromptOnStderr(t *testing.T) {
	srv := newProbeServer(t, &probeAPIState{})

	stdout, stderr, err := runProbes(t, srv.URL, false, "n\n", "delete", "1")
	require.NoError(t, err)
	assert.Empty(t, stdout, "prompt and decline note must not touch stdout")
	assert.Contains(t, stderr, "Delete 1 probe(s)? [y/N]")
	assert.Contains(t, stderr, "Aborted.")
}

func TestProbesResetTokenOutputContract(t *testing.T) {
	tests := []struct {
		name       string
		agentMode  bool
		extraArgs  []string
		wantStdout string
		checkJSON  bool
	}{
		{
			name: "human default includes the new token",
			wantStdout: "✔ Reset auth token for probe \"my-probe\" (id=7)\n" +
				"\nNew probe auth token (save this securely):\nnew-probe-auth-token\n",
		},
		{
			name:      "agent mode single JSON document",
			agentMode: true,
			checkJSON: true,
		},
		{
			name:      "explicit -o json override",
			extraArgs: []string{"-o", "json"},
			checkJSON: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			st := &probeAPIState{probes: []probes.Probe{{ID: 7, Name: "my-probe"}}}
			srv := newProbeServer(t, st)

			args := append([]string{"reset-token", "7"}, tc.extraArgs...)
			stdout, stderr, err := runProbes(t, srv.URL, tc.agentMode, "", args...)
			require.NoError(t, err)

			assert.Empty(t, stderr)

			if tc.wantStdout != "" {
				assert.Equal(t, tc.wantStdout, stdout)
			}
			if tc.checkJSON {
				doc, ok := decodeSingleJSONValue(t, stdout).(map[string]any)
				require.True(t, ok)
				assert.Equal(t, "gcx.synth.probe_token_reset", doc["type"])
				assert.Equal(t, "1", doc["schema_version"])
				assert.Equal(t, "reset-token", doc["action"])
				assert.Equal(t, "my-probe", doc["name"])
				assert.Equal(t, 7, jsonInt(t, doc["id"]))
				assert.Equal(t, "new-probe-auth-token", doc["token"])
			}
		})
	}
}

func TestProbesDeployTokenSources(t *testing.T) {
	tokenFile := filepath.Join(t.TempDir(), "probe-token")
	require.NoError(t, os.WriteFile(tokenFile, []byte("file-token\n"), 0o600))
	t.Setenv("PROBE_TOKEN", "environment-token")

	tests := []struct {
		name      string
		stdin     string
		token     string
		tokenArgs []string
	}{
		{
			name:      "file",
			token:     "file-token",
			tokenArgs: []string{"--token-file", tokenFile},
		},
		{
			name:      "environment variable",
			token:     "environment-token",
			tokenArgs: []string{"--token-env", "PROBE_TOKEN"},
		},
		{
			name:      "standard input",
			stdin:     "stdin-token\n",
			token:     "stdin-token",
			tokenArgs: []string{"--token-file", "-"},
		},
		{
			name:      "deprecated direct flag stays compatible",
			token:     "direct-token",
			tokenArgs: []string{"--token", "direct-token"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := newProbeServer(t, &probeAPIState{})
			args := []string{
				"deploy",
				"--probe-name", "my-probe",
				"--api-server-url", "synthetic-monitoring-grpc.grafana.net:443",
			}
			args = append(args, tt.tokenArgs...)

			stdout, stderr, err := runProbes(t, srv.URL, false, tt.stdin, args...)
			require.NoError(t, err)
			assert.Contains(t, stdout, "kind: Namespace")
			assert.Contains(t, stdout, base64.StdEncoding.EncodeToString([]byte(tt.token)))
			assert.Contains(t, stdout, `image: "`+probes.DefaultAgentImage+`"`)
			assert.Empty(t, stderr)
		})
	}
}

func TestProbesDeployRejectsMultipleTokenSources(t *testing.T) {
	srv := newProbeServer(t, &probeAPIState{})
	_, _, err := runProbes(t, srv.URL, false, "stdin-token", "deploy",
		"--probe-name", "my-probe",
		"--api-server-url", "synthetic-monitoring-grpc.grafana.net:443",
		"--token-file", "-",
		"--token-env", "PROBE_TOKEN",
	)
	require.EqualError(t, err, "use only one of --token-file, --token-env, or --token")
}

// TestProbesListEmptyJSON pins that a tenant with no probes encodes as an
// empty JSON array rather than null.
func TestProbesListEmptyJSON(t *testing.T) {
	srv := newProbeServer(t, &probeAPIState{})

	stdout, _, err := runProbes(t, srv.URL, false, "", "list", "-o", "json")
	require.NoError(t, err)
	doc, ok := decodeSingleJSONValue(t, stdout).([]any)
	require.True(t, ok, "empty list must encode as a JSON array, got: %q", stdout)
	assert.Empty(t, doc)
}
