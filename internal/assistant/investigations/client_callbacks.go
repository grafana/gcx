package investigations

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"

	"github.com/grafana/gcx/internal/assistant/assistanthttp"
	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/gcx/internal/httputils"
	"github.com/grafana/gcx/internal/retry"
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

// CheckCallbacksSupported reports whether this stack's Assistant serves
// completion callbacks. Assistant versions before callbacks accept a
// per-request callback field and drop it, so check before sending one. It
// fails closed: a 403 does not say whether Assistant or something in front of
// it refused, so it stops the create too.
func (c *Client) CheckCallbacksSupported(ctx context.Context) error {
	_, err := c.ListCallbacks(ctx)
	if _, forbidden := errors.AsType[*assistanthttp.ForbiddenError](err); forbidden {
		return gcxerrors.DetailedError{
			Summary: "Could not confirm that this stack serves completion callbacks",
			Details: "Before it sends a callback, gcx checks that the stack's Grafana Assistant serves them, because older versions drop the callback and start the investigation anyway. " +
				"Listing callbacks was refused.",
			Suggestions: []string{
				"Ask your administrator for " + callbackReadPermission + " (included in the Assistant Investigation User role)",
			},
			Parent: err,
		}
	}
	return err
}

// CreateCallback saves a new stack-wide callback. It is not retried: each
// POST saves a new callback with a new ID, so a retry after a lost response
// could register the endpoint twice.
func (c *Client) CreateCallback(ctx context.Context, body CallbackBody) (*InvestigationCallback, error) {
	saved, err := assistanthttp.DoEnvelopeRequest[InvestigationCallback](c.base, secretWrite(ctx), http.MethodPost, callbacksBasePath, body, "create investigation callback")
	switch {
	case err != nil && createOutcomeUnknown(err):
		return nil, callbackMayExistError(err)
	case err != nil:
		return nil, withPermission(err, callbackWritePermission)
	case saved.ID == "":
		return nil, callbackMayExistError(errors.New("create investigation callback: the response has no callback ID"))
	}
	return saved, nil
}

// createOutcomeUnknown reports whether a failed create may still have saved
// the callback: no usable answer came back, or a gateway answered for a
// server that may have finished.
func createOutcomeUnknown(err error) bool {
	statusErr, answered := errors.AsType[*gcxerrors.HTTPStatusError](err)
	if !answered {
		return true
	}
	return statusErr.Status == http.StatusBadGateway || statusErr.Status == http.StatusGatewayTimeout
}

func callbackMayExistError(err error) error {
	return gcxerrors.DetailedError{
		Summary:     "Investigation callback may have been created",
		Details:     "The request was sent but no usable answer came back, so the callback may have been saved.",
		Suggestions: []string{"Check before trying again: gcx assistant investigations callbacks list"},
		Parent:      err,
	}
}

// UpdateCallback replaces a stack-wide callback's settings.
func (c *Client) UpdateCallback(ctx context.Context, id string, body CallbackBody) (*InvestigationCallback, error) {
	path := fmt.Sprintf(callbackPathFmt, url.PathEscape(id))
	saved, err := assistanthttp.DoEnvelopeRequest[InvestigationCallback](c.base, httputils.WithSecretRequestBody(ctx), http.MethodPut, path, body, "update investigation callback")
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

// TestCallback sends one signed test delivery and reports the endpoint's
// answer. It is not retried, so the endpoint gets one delivery per call.
func (c *Client) TestCallback(ctx context.Context, req CallbackTestRequest) (*CallbackTestResult, error) {
	result, err := assistanthttp.DoEnvelopeRequest[CallbackTestResult](c.base, secretWrite(ctx), http.MethodPost, callbacksTestPath, req, "test investigation callback")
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

// secretWrite prepares a request whose body carries callback credentials and
// whose side effect must not repeat: it is sent once, and the payload debug
// log leaves its body out.
func secretWrite(ctx context.Context) context.Context {
	return httputils.WithSecretRequestBody(retry.WithoutRetries(ctx))
}
