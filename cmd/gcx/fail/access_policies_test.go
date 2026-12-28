package fail_test

import (
	"fmt"
	"strconv"
	"testing"

	"github.com/grafana/gcx/internal/cloud"
	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAccessPolicyErrors(t *testing.T) {
	for _, tc := range []struct {
		status     int
		summary    string
		exit       int
		suggestion string
	}{
		{401, gcxerrors.SummaryAuthenticationFailed, gcxerrors.ExitAuthFailure, "gcx cloud login --cloud-token"},
		{403, gcxerrors.SummaryAuthorizationFailed, gcxerrors.ExitAuthFailure, "accesspolicies:read"},
		{404, gcxerrors.SummaryResourceNotFound, gcxerrors.ExitGeneralError, "--region"},
		{409, gcxerrors.SummaryResourceConflict, gcxerrors.ExitGeneralError, "invalid arguments"},
		{429, gcxerrors.SummaryAPIError, gcxerrors.ExitGeneralError, "rate limited"},
	} {
		t.Run(strconv.Itoa(tc.status), func(t *testing.T) {
			err := fmt.Errorf("failed to get access policy: %w", &cloud.GCOMHTTPError{Status: tc.status, Body: `{"code":"X","message":"server says no"}`})
			got := toDetailedError(t, err)
			require.NotNil(t, got)
			assert.Equal(t, tc.summary, got.Summary)
			exit := gcxerrors.ExitGeneralError
			if got.ExitCode != nil {
				exit = *got.ExitCode
			}
			assert.Equal(t, tc.exit, exit)
			assert.Contains(t, got.Details, "server says no")
			assert.Contains(t, fmt.Sprint(got.Suggestions), tc.suggestion)
		})
	}
}

func TestAccessPolicyMissingOrgIDSuggestsOrg(t *testing.T) {
	body := `{"code":"InvalidArgument","message":"Field is required when logged in: orgId"}`
	got := toDetailedError(t, fmt.Errorf("failed to list access policies: %w", &cloud.GCOMHTTPError{Status: 409, Body: body}))
	require.NotNil(t, got)
	assert.Contains(t, fmt.Sprint(got.Suggestions), "--org <org-slug>")

	got = toDetailedError(t, fmt.Errorf("failed to create access policy: %w", &cloud.GCOMHTTPError{Status: 409, Body: `{"code":"AlreadyExists","message":"name taken"}`}))
	require.NotNil(t, got)
	assert.NotContains(t, fmt.Sprint(got.Suggestions), "--org")
}

func TestAccessPolicyErrorsKeyOnPrefix(t *testing.T) {
	// Server text containing an operation phrase must not select this converter.
	err := fmt.Errorf("failed to list stacks: %w", &cloud.GCOMHTTPError{Status: 403, Body: "failed to get access policy"})
	got := toDetailedError(t, err)
	require.NotNil(t, got)
	assert.NotContains(t, fmt.Sprint(got.Suggestions), "accesspolicies:")
}
