package fail

import (
	"errors"
	"net/http"
	"strings"

	"github.com/grafana/gcx/internal/cloud"
	"github.com/grafana/gcx/internal/gcxerrors"
)

// accessPolicyOperations are the wrap prefixes of gcx cloud access-policies
// commands. Dispatch keys on the prefix because the rest of the message embeds
// the server-controlled response body.
//
//nolint:gochecknoglobals // fixed dispatch table.
var accessPolicyOperations = []string{
	"failed to list access polic",
	"failed to get access polic",
	"failed to create access polic",
	"failed to update access polic",
	"failed to delete access polic",
}

func convertAccessPolicyErrors(err error) (*gcxerrors.DetailedError, bool) {
	msg := err.Error()
	matched := false
	for _, prefix := range accessPolicyOperations {
		if strings.HasPrefix(msg, prefix) {
			matched = true
			break
		}
	}
	if !matched {
		return nil, false
	}
	var httpErr *cloud.GCOMHTTPError
	if !errors.As(err, &httpErr) {
		return nil, false
	}
	details := gcomErrorDetails(httpErr, msg)
	switch httpErr.Status {
	case http.StatusUnauthorized:
		return &gcxerrors.DetailedError{
			Summary:  gcxerrors.SummaryAuthenticationFailed,
			Details:  details,
			ExitCode: new(gcxerrors.ExitAuthFailure),
			Suggestions: []string{
				"Check your cloud token is valid and not expired",
				"Save a Cloud Access Policy token with the accesspolicies scopes: gcx cloud login --cloud-token <token>",
			},
		}, true
	case http.StatusForbidden:
		return &gcxerrors.DetailedError{
			Summary:  gcxerrors.SummaryAuthorizationFailed,
			Details:  details,
			ExitCode: new(gcxerrors.ExitAuthFailure),
			Suggestions: []string{
				"Ensure your Cloud Access Policy includes the required scopes:",
				"  accesspolicies:read   - for list, get",
				"  accesspolicies:write  - for create, update",
				"  accesspolicies:delete - for delete",
				"Signed in with gcx cloud login? Pass --org <org-slug>, and sign in again if the consent page did not grant those scopes",
			},
		}, true
	case http.StatusNotFound:
		return &gcxerrors.DetailedError{
			Summary: gcxerrors.SummaryResourceNotFound,
			Details: details,
			Suggestions: []string{
				"Check the ID and that --region is the region the access policy was created in",
				"List access policies in the region: gcx cloud access-policies list --region <region>",
			},
		}, true
	case http.StatusConflict:
		suggestions := []string{"Check the details: the API rejects invalid arguments and names already used in the organisation and region"}
		// GCOM answers a gcx cloud login token without orgId with a 409.
		if strings.Contains(httpErr.Body, "orgId") {
			suggestions = append(suggestions, "Signed in with gcx cloud login? Pass --org <org-slug> (list with gcx cloud orgs list)")
		}
		return &gcxerrors.DetailedError{
			Summary:     gcxerrors.SummaryResourceConflict,
			Details:     details,
			Suggestions: suggestions,
		}, true
	case http.StatusTooManyRequests:
		return &gcxerrors.DetailedError{
			Summary:     gcxerrors.SummaryAPIError,
			Details:     details,
			Suggestions: []string{"The access policy API is rate limited: wait a few minutes, then retry"},
		}, true
	default:
		return &gcxerrors.DetailedError{
			Summary: httpStatusSummary(httpErr.Status),
			Details: details,
		}, true
	}
}
