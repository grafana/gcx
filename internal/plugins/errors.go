package plugins

import (
	"encoding/json"
	"fmt"
	"strings"
)

// APIError is a typed error returned by the Grafana plugin admin API. It
// implements the service API error interface that cmd/gcx/fail renders, so a
// 401 or 403 (the likely failure when installing without plugin-admin rights)
// exits with the auth failure code instead of a generic error.
type APIError struct {
	Operation  string // e.g. "install plugin"
	PluginID   string
	StatusCode int
	Message    string
}

func newAPIError(operation, pluginID string, statusCode int, body []byte) *APIError {
	return &APIError{
		Operation:  operation,
		PluginID:   pluginID,
		StatusCode: statusCode,
		Message:    extractAPIErrorMessage(body),
	}
}

func (e *APIError) Error() string {
	target := fmt.Sprintf("%s %q", e.Operation, e.PluginID)
	if e.Message != "" {
		return fmt.Sprintf("%s failed with status %d: %s", target, e.StatusCode, e.Message)
	}
	return fmt.Sprintf("%s failed with status %d", target, e.StatusCode)
}

func (e *APIError) HTTPStatusCode() int { return e.StatusCode }

func (e *APIError) APIServiceName() string { return "Plugins" }

func (e *APIError) APIUserMessage() string { return e.Message }

// extractAPIErrorMessage pulls the server's message out of a JSON error body
// ({"message": ...} or {"error": ...}) and otherwise returns the trimmed body.
func extractAPIErrorMessage(body []byte) string {
	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" {
		return ""
	}

	var payload struct {
		Message string `json:"message"`
		Error   string `json:"error"`
	}
	if err := json.Unmarshal(body, &payload); err == nil {
		switch {
		case strings.TrimSpace(payload.Message) != "":
			return strings.TrimSpace(payload.Message)
		case strings.TrimSpace(payload.Error) != "":
			return strings.TrimSpace(payload.Error)
		}
	}

	return trimmed
}
