package assistant_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/grafana/gcx/internal/assistant"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestFormatTimeContext(t *testing.T) {
	result := assistant.FormatTimeContext()

	for _, tag := range []string{"<context>", "</context>", "<time_iso_utc>", "<time_iso_local>", "<timezone>"} {
		if !strings.Contains(result, tag) {
			t.Errorf("FormatTimeContext() missing %s tag", tag)
		}
	}
}

func TestFormatTimeContext_ContainsValidTimestamps(t *testing.T) {
	result := assistant.FormatTimeContext()

	utcPattern := regexp.MustCompile(`<time_iso_utc>([^<]+)</time_iso_utc>`)
	utcMatch := utcPattern.FindStringSubmatch(result)
	if len(utcMatch) != 2 {
		t.Fatal("Could not extract UTC timestamp from FormatTimeContext()")
	}

	if _, err := time.Parse(time.RFC3339, utcMatch[1]); err != nil {
		t.Errorf("UTC timestamp %q is not valid RFC3339: %v", utcMatch[1], err)
	}

	if !strings.HasSuffix(utcMatch[1], "Z") {
		t.Errorf("UTC timestamp %q should end with Z", utcMatch[1])
	}

	localPattern := regexp.MustCompile(`<time_iso_local>([^<]+)</time_iso_local>`)
	localMatch := localPattern.FindStringSubmatch(result)
	if len(localMatch) != 2 {
		t.Fatal("Could not extract local timestamp from FormatTimeContext()")
	}

	if _, err := time.Parse(time.RFC3339, localMatch[1]); err != nil {
		t.Errorf("Local timestamp %q is not valid RFC3339: %v", localMatch[1], err)
	}
}

func TestFormatTimeContext_ContainsTimezone(t *testing.T) {
	result := assistant.FormatTimeContext()

	tzPattern := regexp.MustCompile(`<timezone>([^<]+)</timezone>`)
	tzMatch := tzPattern.FindStringSubmatch(result)
	if len(tzMatch) != 2 {
		t.Fatal("Could not extract timezone from FormatTimeContext()")
	}

	if tzMatch[1] == "" {
		t.Error("Timezone should not be empty")
	}

	if expected := time.Now().Location().String(); tzMatch[1] != expected {
		t.Errorf("Timezone = %q, want %q", tzMatch[1], expected)
	}
}

func TestFormatTimeContext_TimestampsAreRecent(t *testing.T) {
	before := time.Now().Add(-1 * time.Second)
	result := assistant.FormatTimeContext()
	after := time.Now().Add(1 * time.Second)

	utcPattern := regexp.MustCompile(`<time_iso_utc>([^<]+)</time_iso_utc>`)
	utcMatch := utcPattern.FindStringSubmatch(result)
	if len(utcMatch) != 2 {
		t.Fatal("Could not extract UTC timestamp")
	}

	parsedUTC, err := time.Parse(time.RFC3339, utcMatch[1])
	if err != nil {
		t.Fatalf("Failed to parse UTC timestamp: %v", err)
	}

	if parsedUTC.Before(before.UTC()) || parsedUTC.After(after.UTC()) {
		t.Errorf("UTC timestamp %v is not within expected range [%v, %v]",
			parsedUTC, before.UTC(), after.UTC())
	}
}

func TestNew_URLTrailingSlashRemoved(t *testing.T) {
	c := assistant.New(assistant.ClientOptions{
		GrafanaURL: "https://test.grafana.net/",
		Token:      "test-token",
	})

	if c.GetGrafanaURL() != "https://test.grafana.net" {
		t.Errorf("GetGrafanaURL() = %q, want trailing slash removed", c.GetGrafanaURL())
	}
}

func TestClient_GetToken(t *testing.T) {
	c := assistant.New(assistant.ClientOptions{
		GrafanaURL: "https://test.grafana.net",
		Token:      "secret-token",
	})

	if c.GetToken() != "secret-token" {
		t.Errorf("GetToken() = %q, want %q", c.GetToken(), "secret-token")
	}
}

func TestClient_GetTokenConcurrentRefreshIsRaceFree(t *testing.T) {
	var refreshCalls atomic.Int32
	c := assistant.New(assistant.ClientOptions{
		GrafanaURL: "https://test.grafana.net",
		Token:      "stale-token",
		TokenRefresher: func(context.Context) (string, error) {
			refreshCalls.Add(1)
			return "fresh-token", nil
		},
		HTTPClient: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(`{"data":{"id":"chat-id"}}`)),
				Request:    req,
			}, nil
		})},
	})

	const callers = 32
	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, callers)
	for range callers {
		wg.Go(func() {
			<-start
			if _, err := c.GetChat(t.Context(), "chat-id"); err != nil {
				errs <- err
			}
		})
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("GetChat() error = %v", err)
	}
	if got := refreshCalls.Load(); got != callers {
		t.Fatalf("refresh calls = %d, want %d", got, callers)
	}
	if got := c.GetToken(); got != "fresh-token" {
		t.Fatalf("GetToken() = %q, want %q", got, "fresh-token")
	}
	if got := refreshCalls.Load(); got != callers {
		t.Fatalf("GetToken triggered refresh: calls = %d, want %d", got, callers)
	}
}

func TestClientRefreshFailureStopsChatBeforeHTTPRequest(t *testing.T) {
	requestCount := 0
	c := assistant.New(assistant.ClientOptions{
		GrafanaURL: "https://test.grafana.net",
		Token:      "stale-token",
		TokenRefresher: func(context.Context) (string, error) {
			return "", errors.New("persistence failed")
		},
		HTTPClient: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			requestCount++
			return nil, errors.New("must not be called")
		})},
	})

	result := c.Chat(t.Context(), "hello", assistant.StreamOptions{Timeout: 1})

	if !result.Failed || !strings.Contains(result.ErrorMessage, "persistence failed") {
		t.Fatalf("Chat() result = %#v, want token refresh failure", result)
	}
	if requestCount != 0 {
		t.Fatalf("HTTP request count = %d, want 0", requestCount)
	}
}

func TestClientRefreshFailureStopsReadBeforeHTTPRequest(t *testing.T) {
	requestCount := 0
	c := assistant.New(assistant.ClientOptions{
		GrafanaURL: "https://test.grafana.net",
		Token:      "stale-token",
		TokenRefresher: func(context.Context) (string, error) {
			return "", errors.New("lock failed")
		},
		HTTPClient: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			requestCount++
			return nil, errors.New("must not be called")
		})},
	})

	_, err := c.GetChat(t.Context(), "chat-id")
	if err == nil || !strings.Contains(err.Error(), "lock failed") {
		t.Fatalf("GetChat() error = %v, want lock failure", err)
	}
	if requestCount != 0 {
		t.Fatalf("HTTP request count = %d, want 0", requestCount)
	}
}

func TestClient_SetLogger(t *testing.T) {
	c := assistant.New(assistant.ClientOptions{
		GrafanaURL: "https://test.grafana.net",
		Token:      "test-token",
	})

	c.SetLogger(assistant.NopLogger{})
}

func TestNopLogger(t *testing.T) {
	logger := assistant.NopLogger{}
	logger.Info("test")
	logger.Warning("test")
	logger.Debug("test")
}

func TestA2AEndpoints_Approval(t *testing.T) {
	baseURL := "https://test.grafana.net/api/plugins/grafana-assistant-app/resources/api/v1"
	endpoints := assistant.GetA2AEndpoints(baseURL)

	got := endpoints.Approval("test-approval-id")
	want := "https://test.grafana.net/api/plugins/grafana-assistant-app/resources/api/v1/a2a/approval/test-approval-id"

	if got != want {
		t.Errorf("Approval() = %q, want %q", got, want)
	}
}

func TestA2AEndpoints_DirectAPI(t *testing.T) {
	baseURL := "https://assistant-api.example.com/api/cli/v1"
	endpoints := assistant.GetA2AEndpoints(baseURL)

	got := endpoints.Approval("test-id")
	want := "https://assistant-api.example.com/api/cli/v1/a2a/approval/test-id"

	if got != want {
		t.Errorf("Approval() = %q, want %q", got, want)
	}
}

func TestNew_BaseURL_PluginProxy(t *testing.T) {
	c := assistant.New(assistant.ClientOptions{
		GrafanaURL: "https://test.grafana.net",
		Token:      "test-token",
	})

	want := "https://test.grafana.net/api/plugins/grafana-assistant-app/resources/api/v1"
	if c.GetBaseURL() != want {
		t.Errorf("GetBaseURL() = %q, want %q", c.GetBaseURL(), want)
	}
}

func TestNew_BaseURL_DirectAPI(t *testing.T) {
	c := assistant.New(assistant.ClientOptions{
		GrafanaURL:  "https://test.grafana.net",
		Token:       "gat_token",
		APIEndpoint: "https://assistant-api.example.com",
	})

	want := "https://assistant-api.example.com/api/cli/v1"
	if c.GetBaseURL() != want {
		t.Errorf("GetBaseURL() = %q, want %q", c.GetBaseURL(), want)
	}
}

func TestNew_BaseURL_DirectAPITrailingSlash(t *testing.T) {
	c := assistant.New(assistant.ClientOptions{
		GrafanaURL:  "https://test.grafana.net",
		Token:       "gat_token",
		APIEndpoint: "https://assistant-api.example.com/",
	})

	want := "https://assistant-api.example.com/api/cli/v1"
	if c.GetBaseURL() != want {
		t.Errorf("GetBaseURL() = %q, want %q", c.GetBaseURL(), want)
	}
}

func TestNew_DefaultAgentID(t *testing.T) {
	c := assistant.New(assistant.ClientOptions{
		GrafanaURL: "https://test.grafana.net",
		Token:      "test-token",
	})

	if c.GetAgentID() != assistant.DefaultAgentID {
		t.Errorf("GetAgentID() = %q, want %q (default)", c.GetAgentID(), assistant.DefaultAgentID)
	}
}

func TestNew_CustomAgentID(t *testing.T) {
	c := assistant.New(assistant.ClientOptions{
		GrafanaURL: "https://test.grafana.net",
		Token:      "test-token",
		AgentID:    "lodestone",
	})

	if c.GetAgentID() != "lodestone" {
		t.Errorf("GetAgentID() = %q, want %q", c.GetAgentID(), "lodestone")
	}
}

func TestValidateResumableChatSource(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		source     string
		engine     string
		wantNotice bool
		wantErr    bool
	}{
		{name: "cli", source: "cli"},
		{name: "assistant", source: "assistant", wantNotice: true},
		{name: "a2a", source: "a2a", wantNotice: true},
		{name: "slack", source: "slack", wantNotice: true},
		{name: "legacy engine", source: "assistant", engine: "legacy", wantNotice: true},
		{name: "aisdk engine refused", source: "assistant", engine: "aisdk", wantErr: true},
		{name: "aisdk cli chat refused", source: "cli", engine: "aisdk", wantErr: true},
		{name: "unknown engine refused", source: "cli", engine: "future", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			notice, err := assistant.ValidateResumableChatSource("chat-id", &assistant.Chat{
				ID:     "chat-id",
				Source: tt.source,
				Engine: tt.engine,
			})

			if tt.wantErr {
				if err == nil {
					t.Fatal("expected error, got nil")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tt.wantNotice && notice == "" {
				t.Fatal("expected notice for non-cli source")
			}
			if !tt.wantNotice && notice != "" {
				t.Fatalf("expected empty notice, got %q", notice)
			}
		})
	}
}
