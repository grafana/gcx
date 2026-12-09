// Package githubaccount reads and changes the link between the caller's
// Grafana user and their GitHub account in Grafana Assistant.
package githubaccount

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/grafana/gcx/internal/assistant/assistanthttp"
)

const (
	identityPath  = "/api/v1/github/comment-sessions/identity"
	authorizePath = identityPath + "/authorize"

	// completionReturnPath lands GitHub's callback on the plugin page that
	// completes the link in the browser, rather than on the settings page.
	completionReturnPath = "/a/grafana-assistant-app/github-link?popup=1"
)

// Identity is a linked GitHub account.
type Identity struct {
	GitHubLogin  string    `json:"githubLogin"`
	GitHubUserID int64     `json:"githubUserId"`
	UserID       string    `json:"userId,omitempty"`
	UserSubject  string    `json:"userSubject,omitempty"`
	CreatedAt    time.Time `json:"createdAt"`
	UpdatedAt    time.Time `json:"updatedAt"`
}

// Status is the caller's link. Linked is false when no account is linked or
// when the stored GitHub authorization no longer works.
type Status struct {
	Available bool      `json:"available"`
	Linked    bool      `json:"linked"`
	Identity  *Identity `json:"identity,omitempty"`
}

type Client struct {
	base *assistanthttp.Client
}

func NewClient(base *assistanthttp.Client) *Client {
	return &Client{base: base}
}

func (c *Client) Status(ctx context.Context) (*Status, error) {
	return assistanthttp.DoEnvelopeRequest[Status](c.base, ctx, http.MethodGet, identityPath, nil, "read GitHub account link")
}

// AuthorizationURL starts a link and returns the GitHub page to approve it on.
// The link completes when the caller approves it there while signed in to
// Grafana as the same user.
func (c *Client) AuthorizationURL(ctx context.Context) (string, error) {
	body := map[string]string{"returnPath": completionReturnPath}
	resp, err := assistanthttp.DoEnvelopeRequest[struct {
		AuthorizationURL string `json:"authorizationUrl"`
	}](c.base, ctx, http.MethodPost, authorizePath, body, "start GitHub account link")
	if err != nil {
		return "", err
	}
	if resp.AuthorizationURL == "" {
		return "", errors.New("start GitHub account link: response has no authorization URL")
	}
	return resp.AuthorizationURL, nil
}

// Unlink removes the caller's link and revokes its GitHub authorization. It
// succeeds when nothing is linked.
func (c *Client) Unlink(ctx context.Context) error {
	resp, err := c.base.DoRequest(ctx, http.MethodDelete, identityPath, nil)
	if err != nil {
		return fmt.Errorf("unlink GitHub account: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return assistanthttp.HandleErrorResponse(resp)
	}
	return nil
}
