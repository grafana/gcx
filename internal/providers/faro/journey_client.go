package faro

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/gcx/internal/retry"
	"github.com/grafana/grafana-app-sdk/logging"
)

const (
	journeysPathFmt    = basePath + "/%s/journeys"
	journeyByIDPathFmt = basePath + "/%s/journeys/%s"
)

// ErrJourneyNotFound is returned when the server reports that a journey ID does not exist.
var ErrJourneyNotFound = errors.New("journey not found")

// ErrJourneyConflict is returned when creating or updating a journey violates uniqueness.
var ErrJourneyConflict = errors.New("journey name conflict")

// ErrJourneyRouteUnavailable is returned when the stack does not expose the journeys proxy route.
var ErrJourneyRouteUnavailable = errors.New("journeys route unavailable on this stack")

func parseJourneyAPIErrorMessage(body []byte) string {
	var envelope struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(body, &envelope); err == nil {
		if msg := strings.TrimSpace(envelope.Error); msg != "" {
			return msg
		}
		if msg := strings.TrimSpace(envelope.Message); msg != "" {
			return msg
		}
	}
	return strings.TrimSpace(string(body))
}

// isJourneyRouteUnavailableBody positively identifies a missing proxy or
// backend route (e.g. Go's "404 page not found" or Grafana plugin-proxy route
// errors) so other 404s such as "app not found" are not misclassified as an
// unavailable journeys endpoint.
func isJourneyRouteUnavailableBody(body []byte) bool {
	msg := strings.ToLower(parseJourneyAPIErrorMessage(body))
	return strings.Contains(msg, "page not found") ||
		strings.Contains(msg, "plugin not found") ||
		strings.Contains(msg, "plugin route not found") ||
		strings.Contains(msg, "route not found")
}

func journeyHTTPError(statusCode int, body []byte, prefix string, cause error) error {
	serverMsg := parseJourneyAPIErrorMessage(body)
	innerMsg := fmt.Sprintf("status %d", statusCode)
	if serverMsg != "" {
		innerMsg += ", " + serverMsg
	}
	httpErr := &gcxerrors.HTTPStatusError{
		Status:        statusCode,
		Message:       innerMsg,
		ServerMessage: serverMsg,
		Cause:         cause,
	}
	wrapped := fmt.Errorf("%s: %w", prefix, httpErr)
	if errors.Is(cause, ErrJourneyRouteUnavailable) {
		return &gcxerrors.DetailedError{
			Parent:  wrapped,
			Summary: gcxerrors.SummaryEndpointNotAvailable,
			Details: wrapped.Error(),
			Suggestions: []string{
				"Confirm the selected Grafana Cloud instance with gcx config current-context",
				"Verify that Frontend Observability critical user journeys are enabled for this stack",
			},
		}
	}
	return wrapped
}

// ListJourneys retrieves all non-deleted critical user journeys for an app.
func (c *Client) ListJourneys(ctx context.Context, appID string) ([]JourneyDefinition, error) {
	path := fmt.Sprintf(journeysPathFmt, url.PathEscape(appID))
	log := logging.FromContext(ctx)
	log.Debug("Listing Faro journeys", "app_id", appID, "path", path)

	body, statusCode, err := c.doRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, fmt.Errorf("faro: list journeys for app %s: %w", appID, err)
	}
	if statusCode == http.StatusNotFound && isJourneyRouteUnavailableBody(body) {
		return nil, journeyHTTPError(
			statusCode,
			body,
			fmt.Sprintf("faro: journeys endpoint is not available for app %s (confirm Frontend Observability CUJ support is enabled on this stack)", appID),
			ErrJourneyRouteUnavailable,
		)
	}
	if statusCode >= 400 {
		return nil, journeyHTTPError(statusCode, body, "faro: list journeys for app "+appID, nil)
	}

	var wireJourneys []journeyAPI
	if err := json.Unmarshal(body, &wireJourneys); err != nil {
		return nil, fmt.Errorf("faro: decode journeys list for app %s: %w", appID, err)
	}

	out := make([]JourneyDefinition, 0, len(wireJourneys))
	for _, item := range wireJourneys {
		def, err := journeySummaryFromAPI(appID, item)
		if err != nil {
			return nil, err
		}
		out = append(out, def)
	}
	log.Debug("Listed Faro journeys", "app_id", appID, "count", len(out))
	return out, nil
}

// GetJourney retrieves a single critical user journey by app ID and journey ID.
func (c *Client) GetJourney(ctx context.Context, appID, journeyID string) (*JourneyDefinition, error) {
	path := fmt.Sprintf(journeyByIDPathFmt, url.PathEscape(appID), url.PathEscape(journeyID))
	log := logging.FromContext(ctx)
	log.Debug("Getting Faro journey", "app_id", appID, "journey_id", journeyID, "path", path)

	body, statusCode, err := c.doRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, fmt.Errorf("faro: get journey %s for app %s: %w", journeyID, appID, err)
	}
	if statusCode == http.StatusNotFound {
		if isJourneyRouteUnavailableBody(body) {
			return nil, journeyHTTPError(
				statusCode,
				body,
				"faro: journeys endpoint is not available for app "+appID,
				ErrJourneyRouteUnavailable,
			)
		}
		return nil, journeyHTTPError(
			statusCode,
			body,
			fmt.Sprintf("faro: journey %s not found for app %s", journeyID, appID),
			ErrJourneyNotFound,
		)
	}
	if statusCode >= 400 {
		return nil, journeyHTTPError(statusCode, body, fmt.Sprintf("faro: get journey %s for app %s", journeyID, appID), nil)
	}

	var wire journeyAPI
	if err := json.Unmarshal(body, &wire); err != nil {
		return nil, fmt.Errorf("faro: decode journey %s for app %s: %w", journeyID, appID, err)
	}

	def, err := journeyFromAPI(appID, wire)
	if err != nil {
		return nil, err
	}
	return &def, nil
}

// CreateJourney creates a new critical user journey for an app without automatic retries.
func (c *Client) CreateJourney(ctx context.Context, appID string, def JourneyDefinition) (*JourneyDefinition, error) {
	payload, err := journeyToAPI(def)
	if err != nil {
		return nil, err
	}

	path := fmt.Sprintf(journeysPathFmt, url.PathEscape(appID))
	log := logging.FromContext(ctx)
	log.Info("Creating Faro journey", "app_id", appID, "name", def.Name)

	body, statusCode, err := c.doRequest(retry.WithoutRetries(ctx), http.MethodPost, path, payload)
	if err != nil {
		return nil, fmt.Errorf(
			"faro: create journey %q for app %s failed with unknown outcome (automatic retries disabled): %w; run \"gcx frontend journeys list --app %s --search %q\" to check whether it was created before retrying",
			def.Name, appID, err, appID, def.Name,
		)
	}
	if statusCode == http.StatusConflict {
		return nil, journeyHTTPError(
			statusCode,
			body,
			fmt.Sprintf("faro: journey %q already exists for app %s (create never overwrites)", def.Name, appID),
			ErrJourneyConflict,
		)
	}
	if statusCode == http.StatusNotFound && isJourneyRouteUnavailableBody(body) {
		return nil, journeyHTTPError(
			statusCode,
			body,
			"faro: journeys endpoint is not available for app "+appID,
			ErrJourneyRouteUnavailable,
		)
	}
	if statusCode >= 400 {
		httpErr := journeyHTTPError(statusCode, body, fmt.Sprintf("faro: create journey %q for app %s", def.Name, appID), nil)
		return nil, routeDenied(httpErr, statusCode, body, appsWriteAction, appsWriteRole)
	}

	var createdWire journeyAPI
	if err := json.Unmarshal(body, &createdWire); err != nil {
		return nil, fmt.Errorf(
			"faro: journey %q may have been created for app %s, but decoding the response failed: %w; run \"gcx frontend journeys list --app %s --search %q\" to inspect it",
			def.Name, appID, err, appID, def.Name,
		)
	}

	created, err := journeyFromAPI(appID, createdWire)
	if err != nil {
		return nil, err
	}
	return &created, nil
}

// UpdateJourney replaces an existing critical user journey without automatic retries.
func (c *Client) UpdateJourney(ctx context.Context, appID, journeyID string, def JourneyDefinition) (*JourneyDefinition, error) {
	payload, err := journeyToAPI(def)
	if err != nil {
		return nil, err
	}

	path := fmt.Sprintf(journeyByIDPathFmt, url.PathEscape(appID), url.PathEscape(journeyID))
	log := logging.FromContext(ctx)
	log.Info("Updating Faro journey", "app_id", appID, "journey_id", journeyID, "name", def.Name)

	body, statusCode, err := c.doRequest(retry.WithoutRetries(ctx), http.MethodPut, path, payload)
	if err != nil {
		return nil, fmt.Errorf(
			"faro: update journey %s for app %s failed with unknown outcome (automatic retries disabled): %w; run \"gcx frontend journeys get %s --app %s\" to inspect the current definition before retrying",
			journeyID, appID, err, journeyID, appID,
		)
	}
	if statusCode == http.StatusNotFound {
		if isJourneyRouteUnavailableBody(body) {
			return nil, journeyHTTPError(
				statusCode,
				body,
				"faro: journeys endpoint is not available for app "+appID,
				ErrJourneyRouteUnavailable,
			)
		}
		return nil, journeyHTTPError(
			statusCode,
			body,
			fmt.Sprintf("faro: journey %s not found for app %s (update never creates a missing journey)", journeyID, appID),
			ErrJourneyNotFound,
		)
	}
	if statusCode == http.StatusConflict {
		return nil, journeyHTTPError(
			statusCode,
			body,
			fmt.Sprintf("faro: journey name %q already exists for app %s", def.Name, appID),
			ErrJourneyConflict,
		)
	}
	if statusCode >= 400 {
		httpErr := journeyHTTPError(statusCode, body, fmt.Sprintf("faro: update journey %s for app %s", journeyID, appID), nil)
		return nil, routeDenied(httpErr, statusCode, body, appsWriteAction, appsWriteRole)
	}

	var updatedWire journeyAPI
	if err := json.Unmarshal(body, &updatedWire); err != nil {
		return nil, fmt.Errorf(
			"faro: journey %s for app %s may have been updated, but decoding the response failed: %w; run \"gcx frontend journeys get %s --app %s\" to verify",
			journeyID, appID, err, journeyID, appID,
		)
	}

	updated, err := journeyFromAPI(appID, updatedWire)
	if err != nil {
		return nil, err
	}
	return &updated, nil
}
