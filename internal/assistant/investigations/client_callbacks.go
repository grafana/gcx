package investigations

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"

	"github.com/grafana/gcx/internal/assistant/assistanthttp"
)

// Stack-wide completion callback routes, on the plugin's /api/v1 settings
// surface (grafana-assistant-app#19229).
const (
	callbacksBasePath    = "/api/v1/settings/investigations/callbacks"
	callbackPathFmt      = callbacksBasePath + "/%s"
	callbackEnabledFmt   = callbacksBasePath + "/%s/enabled"
	callbacksTestPath    = callbacksBasePath + "/test"
	callbacksPreviewPath = callbacksBasePath + "/preview"
)

// RBAC actions the callback routes check. Writes also need
// grafana-assistant-app.investigations.all:read.
const (
	callbackReadPermission  = "grafana-assistant-app.settings.investigations:read"
	callbackWritePermission = "grafana-assistant-app.settings.investigations:write"
)

func withPermission(err error, permission string) error {
	if forbidden, ok := errors.AsType[*assistanthttp.ForbiddenError](err); ok && forbidden.Permission == "" {
		forbidden.Permission = permission
	}
	return err
}

// ListCallbacks returns the stack-wide callbacks.
func (c *Client) ListCallbacks(ctx context.Context) (*CallbackList, error) {
	list, err := assistanthttp.DoEnvelopeRequest[CallbackList](c.base, ctx, http.MethodGet, callbacksBasePath, nil, "list investigation callbacks")
	if err != nil {
		return nil, withPermission(err, callbackReadPermission)
	}
	if list.Callbacks == nil {
		list.Callbacks = []InvestigationCallback{}
	}
	return list, nil
}

// CreateCallback saves a new stack-wide callback.
func (c *Client) CreateCallback(ctx context.Context, body CallbackBody) (*InvestigationCallback, error) {
	saved, err := assistanthttp.DoEnvelopeRequest[InvestigationCallback](c.base, ctx, http.MethodPost, callbacksBasePath, body, "create investigation callback")
	return saved, withPermission(err, callbackWritePermission)
}

// UpdateCallback replaces a stack-wide callback's settings.
func (c *Client) UpdateCallback(ctx context.Context, id string, body CallbackBody) (*InvestigationCallback, error) {
	path := fmt.Sprintf(callbackPathFmt, url.PathEscape(id))
	saved, err := assistanthttp.DoEnvelopeRequest[InvestigationCallback](c.base, ctx, http.MethodPut, path, body, "update investigation callback")
	return saved, withPermission(err, callbackWritePermission)
}

// SetCallbackEnabled turns a callback on or off without changing anything else.
func (c *Client) SetCallbackEnabled(ctx context.Context, id string, enabled bool) (*InvestigationCallback, error) {
	path := fmt.Sprintf(callbackEnabledFmt, url.PathEscape(id))
	saved, err := assistanthttp.DoEnvelopeRequest[InvestigationCallback](c.base, ctx, http.MethodPut, path, CallbackEnabledRequest{Enabled: enabled}, "set investigation callback enabled")
	return saved, withPermission(err, callbackWritePermission)
}

// DeleteCallback deletes a stack-wide callback. The server answers 204.
func (c *Client) DeleteCallback(ctx context.Context, id string) error {
	path := fmt.Sprintf(callbackPathFmt, url.PathEscape(id))
	resp, err := c.base.DoRequest(ctx, http.MethodDelete, path, nil)
	if err != nil {
		return fmt.Errorf("delete investigation callback: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusOK {
		return withPermission(assistanthttp.HandleErrorResponse(resp), callbackWritePermission)
	}
	return nil
}

// TestCallback sends one signed test delivery and reports the endpoint's answer.
func (c *Client) TestCallback(ctx context.Context, req CallbackTestRequest) (*CallbackTestResult, error) {
	result, err := assistanthttp.DoEnvelopeRequest[CallbackTestResult](c.base, ctx, http.MethodPost, callbacksTestPath, req, "test investigation callback")
	return result, withPermission(err, callbackWritePermission)
}

// PreviewCallback counts recent investigations the sources would match.
func (c *Client) PreviewCallback(ctx context.Context, sources []string) (*CallbackPreview, error) {
	preview, err := assistanthttp.DoEnvelopeRequest[CallbackPreview](c.base, ctx, http.MethodPost, callbacksPreviewPath, CallbackPreviewRequest{Sources: sources}, "preview investigation callback")
	if err != nil {
		return nil, withPermission(err, callbackWritePermission)
	}
	if preview.Recent == nil {
		preview.Recent = []CallbackPreviewMatch{}
	}
	return preview, nil
}
