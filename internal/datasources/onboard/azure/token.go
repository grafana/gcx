package azure

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// ClientTokenSource gets a Resource Manager token for an app registration from
// its client ID and secret. It is the seam that lets tests avoid the real
// login endpoint.
type ClientTokenSource interface {
	Token(ctx context.Context, tenant, clientID string, secret SecretValue) (string, error)
}

// ClientCredentialsSource implements ClientTokenSource with the OAuth 2.0
// client credentials flow. It never logs or returns the secret.
type ClientCredentialsSource struct {
	HTTP *http.Client
	// LoginURL is the base URL of the login endpoint.
	LoginURL string
}

// Token exchanges the client secret for a Resource Manager access token.
func (s ClientCredentialsSource) Token(ctx context.Context, tenant, clientID string, secret SecretValue) (string, error) {
	if !guidPattern.MatchString(tenant) || !guidPattern.MatchString(clientID) {
		return "", errors.New("the tenant and client IDs must be GUIDs")
	}
	form := url.Values{
		"grant_type":    {"client_credentials"},
		"client_id":     {clientID},
		"client_secret": {secret.Reveal()},
		"scope":         {"https://management.azure.com/.default"},
	}
	endpoint := strings.TrimSuffix(s.LoginURL, "/") + "/" + tenant + "/oauth2/v2.0/token"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := s.HTTP.Do(req)
	if err != nil {
		return "", fmt.Errorf("token request failed: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return "", err
	}
	var out struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
	}
	_ = json.Unmarshal(data, &out)
	if resp.StatusCode != http.StatusOK || out.AccessToken == "" {
		// Only the OAuth error code is reported, never the response body.
		return "", fmt.Errorf("token endpoint returned HTTP %d (%s)", resp.StatusCode, out.Error)
	}
	return out.AccessToken, nil
}
