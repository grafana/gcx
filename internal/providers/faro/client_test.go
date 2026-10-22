package faro_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/providers/faro"
	"github.com/grafana/gcx/internal/resources/adapter"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/rest"
)

func newTestClient(t *testing.T, server *httptest.Server) *faro.Client {
	t.Helper()
	cfg := config.NamespacedRESTConfig{
		Config:    rest.Config{Host: server.URL},
		Namespace: "stack-123",
	}
	c, err := faro.NewClient(cfg)
	require.NoError(t, err)
	return c
}

func TestClient_List(t *testing.T) {
	tests := []struct {
		name    string
		handler http.HandlerFunc
		wantLen int
		wantErr bool
	}{
		{
			name: "returns converted FaroApp slice",
			handler: func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodGet, r.Method)
				assert.Equal(t, "/api/plugin-proxy/grafana-kowalski-app/api-proxy/api/v1/app", r.URL.Path)
				writeJSON(w, []map[string]any{
					{
						"id":   42,
						"name": "my-web-app",
						"extraLogLabels": []map[string]string{
							{"label": "team", "value": "frontend"},
						},
					},
					{
						"id":   43,
						"name": "my-other-app",
					},
				})
			},
			wantLen: 2,
		},
		{
			name: "returns empty list",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				writeJSON(w, []map[string]any{})
			},
			wantLen: 0,
		},
		{
			name: "propagates server error",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte("internal error"))
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(tt.handler)
			defer server.Close()

			c := newTestClient(t, server)
			result, err := c.List(t.Context())

			if tt.wantErr {
				require.Error(t, err)
				return
			}

			require.NoError(t, err)
			assert.Len(t, result, tt.wantLen)

			if tt.wantLen > 0 {
				assert.Equal(t, "42", result[0].ID)
				assert.Equal(t, "my-web-app", result[0].Name)
				assert.Equal(t, "frontend", result[0].ExtraLogLabels["team"])
			}
		})
	}
}

func TestClient_Get(t *testing.T) {
	tests := []struct {
		name         string
		id           string
		handler      http.HandlerFunc
		wantID       string
		wantErr      bool
		wantNotFound bool
	}{
		{
			name: "returns single converted FaroApp",
			id:   "42",
			handler: func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodGet, r.Method)
				assert.Equal(t, "/api/plugin-proxy/grafana-kowalski-app/api-proxy/api/v1/app/42", r.URL.Path)
				writeJSON(w, map[string]any{
					"id":   42,
					"name": "my-web-app",
				})
			},
			wantID: "42",
		},
		{
			name: "maps 404 to adapter.ErrNotFound",
			id:   "999",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte("not found"))
			},
			wantErr:      true,
			wantNotFound: true,
		},
		{
			// push would create a duplicate if a server error read as not found.
			name: "keeps other errors distinct from not found",
			id:   "42",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusInternalServerError)
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(tt.handler)
			defer server.Close()

			c := newTestClient(t, server)
			result, err := c.Get(t.Context(), tt.id)

			if tt.wantErr {
				require.Error(t, err)
				assert.Equal(t, tt.wantNotFound, errors.Is(err, adapter.ErrNotFound))
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.wantID, result.ID)
		})
	}
}

func TestClient_CreateClassificationError(t *testing.T) {
	for _, tc := range []struct {
		name    string
		appType string
	}{
		{name: "missing app type"},
		{name: "conflicting app type", appType: "web"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const message = `runtime "android-native" belongs to a mobile app, but the app is web`
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				assert.Equal(t, http.MethodPost, r.Method)
				var payload map[string]any
				if err := json.NewDecoder(r.Body).Decode(&payload); !assert.NoError(t, err) {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				assert.Equal(t, "android-native", payload["runtime"])
				if tc.appType == "" {
					assert.NotContains(t, payload, "appType")
				} else {
					assert.Equal(t, tc.appType, payload["appType"])
				}
				http.Error(w, message, http.StatusBadRequest)
			}))
			defer server.Close()

			runtime := "android-native"
			result, err := newTestClient(t, server).Create(t.Context(), &faro.FaroApp{
				Name: "mobile-app", AppType: tc.appType, Runtime: &runtime,
			})
			require.ErrorContains(t, err, message)
			assert.Nil(t, result)
			assert.Equal(t, 1, calls, "a rejected create must not retry or re-fetch")
		})
	}
}

func TestClient_Create(t *testing.T) {
	t.Run("sends ExtraLogLabels and Settings in the API wire format", func(t *testing.T) {
		var capturedBody map[string]any
		calls := 0
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			if r.Method == http.MethodPost {
				body, _ := io.ReadAll(r.Body)
				_ = json.Unmarshal(body, &capturedBody)
				writeJSON(w, map[string]any{
					"id":   100,
					"name": "new-app",
				})
				return
			}
			// GET for list (re-fetch after create)
			writeJSON(w, []map[string]any{
				{
					"id":                    100,
					"name":                  "new-app",
					"appKey":                "abc-key",
					"collectEndpointURL":    "https://collect.example.com",
					"otlpIngestEndpointURL": "https://collect.example.com/otlp",
				},
			})
		}))
		defer server.Close()

		c := newTestClient(t, server)
		app := &faro.FaroApp{
			Name: "new-app",
			CORSOrigins: []faro.CORSOrigin{
				{URL: "https://example.com"},
			},
			ExtraLogLabels: map[string]string{
				"team":      "frontend",
				"is_mobile": "true",
			},
			Settings: &faro.FaroAppSettings{
				GeolocationEnabled: new(true),
				GeolocationLevel:   "country",
			},
		}

		result, err := c.Create(t.Context(), app)
		require.NoError(t, err)

		assert.ElementsMatch(t, []any{
			map[string]any{"label": "team", "value": "frontend"},
			map[string]any{"label": "is_mobile", "value": "true"},
		}, capturedBody["extraLogLabels"])
		assert.Equal(t,
			map[string]any{"geolocation.enabled": "1", "geolocation.level": "1"},
			capturedBody["settings"])

		// Re-fetched via list returns full details.
		assert.Equal(t, "100", result.ID)
		assert.Equal(t, "abc-key", result.AppKey)
		assert.Equal(t, "https://collect.example.com", result.CollectEndpointURL)
		assert.Equal(t, "https://collect.example.com/otlp", result.OTLPIngestEndpointURL)
	})
}

func TestClient_Update(t *testing.T) {
	t.Run("sends Settings, includes ID, and names labels correctly in body", func(t *testing.T) {
		var capturedBody map[string]any
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, http.MethodPut, r.Method)
			assert.Equal(t, "/api/plugin-proxy/grafana-kowalski-app/api-proxy/api/v1/app/42", r.URL.Path)
			body, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(body, &capturedBody)
			writeJSON(w, map[string]any{
				"id":   42,
				"name": "updated-app",
			})
		}))
		defer server.Close()

		c := newTestClient(t, server)
		app := &faro.FaroApp{
			Name: "updated-app",
			CORSOrigins: []faro.CORSOrigin{
				{URL: "https://example.com"},
			},
			ExtraLogLabels: map[string]string{
				"team": "frontend",
			},
			Settings: &faro.FaroAppSettings{
				GeolocationEnabled: new(false),
			},
		}

		result, err := c.Update(t.Context(), "42", app)
		require.NoError(t, err)

		// An explicit false must reach the API so update can disable geolocation.
		assert.Equal(t, map[string]any{"geolocation.enabled": "0"}, capturedBody["settings"])
		// The API keeps the stored runtime only when the body leaves it out.
		assert.NotContains(t, capturedBody, "runtime")
		// ID should be present in body.
		assert.InDelta(t, float64(42), capturedBody["id"], 0.01, "id should be in update request body")
		// The map key must reach the wire as "label"; "key" makes the server
		// store an empty label name and Loki then drops the app's writes.
		assert.Equal(t,
			[]any{map[string]any{"label": "team", "value": "frontend"}},
			capturedBody["extraLogLabels"],
			"extraLogLabels must serialize the map key into the label field")
		assert.Equal(t, "42", result.ID)
	})
}

func TestClient_Delete(t *testing.T) {
	tests := []struct {
		name    string
		id      string
		handler http.HandlerFunc
		wantErr bool
	}{
		{
			name: "returns nil on 204",
			id:   "42",
			handler: func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodDelete, r.Method)
				assert.Equal(t, "/api/plugin-proxy/grafana-kowalski-app/api-proxy/api/v1/app/42", r.URL.Path)
				w.WriteHeader(http.StatusNoContent)
			},
		},
		{
			name: "returns error on 404",
			id:   "999",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNotFound)
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(tt.handler)
			defer server.Close()

			c := newTestClient(t, server)
			err := c.Delete(t.Context(), tt.id)

			if tt.wantErr {
				require.Error(t, err)
				return
			}

			require.NoError(t, err)
		})
	}
}

func TestClient_ListSourcemaps(t *testing.T) {
	tests := []struct {
		name    string
		appID   string
		limit   int
		handler http.HandlerFunc
		wantLen int
		wantErr bool
		// wantErrContains narrows wantErr to a specific failure.
		wantErrContains string
	}{
		{
			name:  "default limit 100 with single page",
			appID: "42",
			limit: 0,
			handler: func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodGet, r.Method)
				assert.Equal(t, "/api/plugin-proxy/grafana-kowalski-app/api-proxy/api/v1/app/42/sourcemaps", r.URL.Path)
				assert.Equal(t, "100", r.URL.Query().Get("limit"))
				assert.Empty(t, r.URL.Query().Get("page"))
				writeJSON(w, map[string]any{
					"bundles": []map[string]any{
						{"ID": "bundle-1", "Created": "2024-01-01T00:00:00Z", "Updated": "2024-01-02T00:00:00Z"},
						{"ID": "bundle-2", "Created": "2024-01-03T00:00:00Z", "Updated": "2024-01-04T00:00:00Z"},
					},
					"page": map[string]any{
						"hasNext":    false,
						"next":       "",
						"limit":      100,
						"totalItems": 2,
					},
				})
			},
			wantLen: 2,
		},
		{
			name:  "respects explicit limit without pagination",
			appID: "42",
			limit: 50,
			handler: func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodGet, r.Method)
				assert.Equal(t, "/api/plugin-proxy/grafana-kowalski-app/api-proxy/api/v1/app/42/sourcemaps", r.URL.Path)
				assert.Equal(t, "50", r.URL.Query().Get("limit"))
				writeJSON(w, map[string]any{
					"bundles": []map[string]any{
						{"ID": "bundle-1", "Created": "2024-01-01T00:00:00Z", "Updated": "2024-01-02T00:00:00Z"},
					},
					"page": map[string]any{
						"hasNext":    true,
						"next":       "page2",
						"limit":      50,
						"totalItems": 2,
					},
				})
			},
			wantLen: 1,
		},
		{
			name:  "auto-pagination with limit=0",
			appID: "42",
			limit: 0,
			handler: func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodGet, r.Method)
				assert.Equal(t, "/api/plugin-proxy/grafana-kowalski-app/api-proxy/api/v1/app/42/sourcemaps", r.URL.Path)
				assert.Equal(t, "100", r.URL.Query().Get("limit"))

				switch pageParam := r.URL.Query().Get("page"); pageParam {
				case "":
					// First page
					writeJSON(w, map[string]any{
						"bundles": []map[string]any{
							{"ID": "bundle-1", "Created": "2024-01-01T00:00:00Z", "Updated": "2024-01-02T00:00:00Z"},
						},
						"page": map[string]any{
							"hasNext":    true,
							"next":       "page2",
							"limit":      100,
							"totalItems": 2,
						},
					})
				case "page2":
					// Second page
					writeJSON(w, map[string]any{
						"bundles": []map[string]any{
							{"ID": "bundle-2", "Created": "2024-01-03T00:00:00Z", "Updated": "2024-01-04T00:00:00Z"},
						},
						"page": map[string]any{
							"hasNext":    false,
							"next":       "",
							"limit":      100,
							"totalItems": 2,
						},
					})
				default:
					http.Error(w, "unexpected page param: "+pageParam, http.StatusBadRequest)
				}
			},
			wantLen: 2,
		},
		{
			name:  "stops when hasNext is set without a next token",
			appID: "42",
			limit: 0,
			handler: func(w http.ResponseWriter, _ *http.Request) {
				writeJSON(w, map[string]any{
					"bundles": []map[string]any{
						{"ID": "bundle-1", "Created": "2024-01-01T00:00:00Z", "Updated": "2024-01-02T00:00:00Z"},
					},
					"page": map[string]any{"hasNext": true, "next": "", "limit": 100, "totalItems": 2},
				})
			},
			wantErr:         true,
			wantErrContains: "no new page token",
		},
		{
			name:  "stops when the server repeats the same next token",
			appID: "42",
			limit: 0,
			handler: func(w http.ResponseWriter, _ *http.Request) {
				writeJSON(w, map[string]any{
					"bundles": []map[string]any{
						{"ID": "bundle-1", "Created": "2024-01-01T00:00:00Z", "Updated": "2024-01-02T00:00:00Z"},
					},
					"page": map[string]any{"hasNext": true, "next": "page2", "limit": 100, "totalItems": 2},
				})
			},
			wantErr:         true,
			wantErrContains: "no new page token",
		},
		{
			name:  "stops when the server cycles through earlier next tokens",
			appID: "42",
			limit: 0,
			handler: func(w http.ResponseWriter, r *http.Request) {
				next := map[string]string{"": "A", "A": "B", "B": "A"}[r.URL.Query().Get("page")]
				writeJSON(w, map[string]any{
					"bundles": []map[string]any{
						{"ID": "bundle-1", "Created": "2024-01-01T00:00:00Z", "Updated": "2024-01-02T00:00:00Z"},
					},
					"page": map[string]any{"hasNext": true, "next": next, "limit": 100, "totalItems": 99},
				})
			},
			wantErr:         true,
			wantErrContains: "no new page token",
		},
		{
			name:  "propagates server error",
			appID: "42",
			limit: 0,
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte("internal error"))
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(tt.handler)
			defer server.Close()

			c := newTestClient(t, server)
			// Bound the call so a regression to the endless loop fails instead of hanging.
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			result, err := c.ListSourcemaps(ctx, tt.appID, tt.limit)

			if tt.wantErr {
				require.Error(t, err)
				if tt.wantErrContains != "" {
					assert.Contains(t, err.Error(), tt.wantErrContains)
				}
				return
			}

			require.NoError(t, err)
			assert.Len(t, result, tt.wantLen)
		})
	}
}

func TestClient_DeleteSourcemaps(t *testing.T) {
	tests := []struct {
		name      string
		appID     string
		bundleIDs []string
		handler   http.HandlerFunc
		wantErr   bool
	}{
		{
			name:      "single bundle ID",
			appID:     "42",
			bundleIDs: []string{"bundle-1"},
			handler: func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodDelete, r.Method)
				assert.Equal(t, "/api/plugin-proxy/grafana-kowalski-app/api-proxy/api/v1/app/42/sourcemaps/batch/bundle-1", r.URL.Path)
				w.WriteHeader(http.StatusNoContent)
			},
		},
		{
			name:      "multiple bundle IDs",
			appID:     "42",
			bundleIDs: []string{"bundle-1", "bundle-2", "bundle-3"},
			handler: func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodDelete, r.Method)
				assert.Equal(t, "/api/plugin-proxy/grafana-kowalski-app/api-proxy/api/v1/app/42/sourcemaps/batch/bundle-1,bundle-2,bundle-3", r.URL.Path)
				w.WriteHeader(http.StatusNoContent)
			},
		},
		{
			name:      "escapes each bundle ID and keeps the comma separator",
			appID:     "42",
			bundleIDs: []string{"v1/rc 2", "a,b", "c?d"},
			handler: func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "/api/plugin-proxy/grafana-kowalski-app/api-proxy/api/v1/app/42/sourcemaps/batch/v1%2Frc%202,a%2Cb,c%3Fd", r.URL.EscapedPath())
				assert.Empty(t, r.URL.RawQuery)
				w.WriteHeader(http.StatusNoContent)
			},
		},
		{
			name:      "server error",
			appID:     "42",
			bundleIDs: []string{"bundle-1"},
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte("internal error"))
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(tt.handler)
			defer server.Close()

			c := newTestClient(t, server)
			err := c.DeleteSourcemaps(t.Context(), tt.appID, tt.bundleIDs)

			if tt.wantErr {
				require.Error(t, err)
				return
			}

			require.NoError(t, err)
		})
	}
}

func TestListRecordingsAutoPagination(t *testing.T) {
	callCount := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callCount++
		assert.Equal(t, "app-42", r.URL.Query().Get("app_id"))
		assert.Equal(t, "50", r.URL.Query().Get("limit"))

		switch pageParam := r.URL.Query().Get("page"); pageParam {
		case "":
			writeJSON(w, faro.SessionRecordingsListResponse{
				Items: []faro.RecordingListItem{
					{ID: "rec-1"},
				},
				Page: faro.SessionPage{
					HasNext: true,
					Next:    "cursor-page2",
				},
			})
		case "cursor-page2":
			writeJSON(w, faro.SessionRecordingsListResponse{
				Items: []faro.RecordingListItem{
					{ID: "rec-2"},
					{ID: "rec-3"},
				},
				Page: faro.SessionPage{
					HasNext: false,
				},
			})
		default:
			http.Error(w, "unexpected page param: "+pageParam, http.StatusBadRequest)
		}
	}))
	defer server.Close()

	c := newTestClient(t, server)
	resp, err := c.ListRecordings(t.Context(), "app-42", "sess-abc")

	require.NoError(t, err)
	assert.Equal(t, 2, callCount)
	assert.Len(t, resp, 3)
	assert.Equal(t, "rec-1", resp[0].ID)
	assert.Equal(t, "rec-2", resp[1].ID)
	assert.Equal(t, "rec-3", resp[2].ID)
}

func TestListRecordingsAutoPaginationRequiresNextCursor(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Empty(t, r.URL.Query().Get("page"))
		writeJSON(w, faro.SessionRecordingsListResponse{
			Items: []faro.RecordingListItem{
				{ID: "rec-1"},
			},
			Page: faro.SessionPage{
				HasNext: true,
			},
		})
	}))
	defer server.Close()

	c := newTestClient(t, server)
	_, err := c.ListRecordings(t.Context(), "app-42", "sess-abc")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "missing next pagination cursor")
}

func TestListRecordingsAutoPaginationRejectsRepeatedCursor(t *testing.T) {
	callCount := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callCount++

		switch pageParam := r.URL.Query().Get("page"); pageParam {
		case "":
			writeJSON(w, faro.SessionRecordingsListResponse{
				Items: []faro.RecordingListItem{
					{ID: "rec-1"},
				},
				Page: faro.SessionPage{
					HasNext: true,
					Next:    "cursor-page2",
				},
			})
		case "cursor-page2":
			writeJSON(w, faro.SessionRecordingsListResponse{
				Items: []faro.RecordingListItem{
					{ID: "rec-2"},
				},
				Page: faro.SessionPage{
					HasNext: true,
					Next:    "cursor-page2",
				},
			})
		default:
			http.Error(w, "unexpected page param: "+pageParam, http.StatusBadRequest)
		}
	}))
	defer server.Close()

	c := newTestClient(t, server)
	_, err := c.ListRecordings(t.Context(), "app-42", "sess-abc")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "repeated pagination cursor")
	assert.Equal(t, 2, callCount)
}

func TestListRecordingsPaginationHasSafetyCap(t *testing.T) {
	callCount := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callCount++
		assert.Equal(t, "50", r.URL.Query().Get("limit"))
		writeJSON(w, faro.SessionRecordingsListResponse{
			Items: []faro.RecordingListItem{{ID: "rec-1"}},
			Page: faro.SessionPage{
				HasNext: true,
				Next:    fmt.Sprintf("cursor-%d", callCount),
			},
		})
	}))
	defer server.Close()

	c := newTestClient(t, server)
	items, err := c.ListRecordings(t.Context(), "app-42", "sess-abc")
	require.Error(t, err)
	assert.Nil(t, items, "an incomplete recording list must not be returned as complete")
	assert.Contains(t, err.Error(), "safety cap")
	assert.Equal(t, 100, callCount)
}

func TestGetManifest(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method)
		assert.Equal(t, "/api/plugin-proxy/grafana-sessionreplay-app/faro-api-proxy/api/v1/sessions/sess-abc/recordings/rec-1/manifest", r.URL.Path)
		assert.Equal(t, "app-42", r.URL.Query().Get("app_id"))

		writeJSON(w, faro.RecordingManifestResponse{
			ID:        "rec-1",
			SessionID: "sess-abc",
			Segments: []faro.ManifestSegment{
				{ID: 0},
				{ID: 1},
			},
		})
	}))
	defer server.Close()

	c := newTestClient(t, server)
	resp, err := c.GetManifest(t.Context(), "app-42", "sess-abc", "rec-1")

	require.NoError(t, err)
	assert.Equal(t, "rec-1", resp.ID)
	assert.Equal(t, "sess-abc", resp.SessionID)
	require.Len(t, resp.Segments, 2)
	assert.Equal(t, int64(0), resp.Segments[0].ID)
	assert.Equal(t, int64(1), resp.Segments[1].ID)
}

func TestGetSegment(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method)
		assert.Equal(t, "/api/plugin-proxy/grafana-sessionreplay-app/faro-api-proxy/api/v1/sessions/sess-abc/recordings/rec-1/segments/seg-0", r.URL.Path)
		assert.Equal(t, "app-42", r.URL.Query().Get("app_id"))

		writeJSON(w, faro.RecordingSegmentResponse{
			RecordingID: "rec-1",
			Events: []faro.RRWebEvent{
				json.RawMessage(`{"type":4,"timestamp":1700000000000,"data":{"source":0}}`),
				json.RawMessage(`{"type":3,"timestamp":"1700000001000","data":{"source":1}}`),
			},
		})
	}))
	defer server.Close()

	c := newTestClient(t, server)
	resp, err := c.GetSegment(t.Context(), "app-42", "sess-abc", "rec-1", "seg-0")

	require.NoError(t, err)
	assert.Equal(t, "rec-1", resp.RecordingID)

	require.Len(t, resp.Events, 2)
	assert.JSONEq(t, `{"type":4,"timestamp":1700000000000,"data":{"source":0}}`, string(resp.Events[0]))
	assert.JSONEq(t, `{"type":3,"timestamp":"1700000001000","data":{"source":1}}`, string(resp.Events[1]))
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}
