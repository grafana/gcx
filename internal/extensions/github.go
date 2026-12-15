package extensions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
)

// ErrGitHubAuth is returned when GitHub rejects the token gcx found.
var ErrGitHubAuth = errors.New("GitHub rejected the token")

// ErrNoGitHubToken is returned when a GitHub release download needs a token
// and gcx finds none.
var ErrNoGitHubToken = errors.New("gcx found no GitHub token")

// githubAssetURL matches a GitHub release download URL, whose tag may hold
// slashes. A private
// repository's URL answers 404 even with a token, so gcx fetches those assets
// through the REST API instead.
var githubAssetURL = regexp.MustCompile(`^https://github\.com/([^/]+)/([^/]+)/releases/download/(.+)/([^/]+)$`)

// openGitHubAsset downloads a release asset from a private GitHub repository.
func (s *Store) openGitHubAsset(ctx context.Context, m []string) (io.ReadCloser, error) {
	owner, repo := m[1], m[2]
	tag, err := url.PathUnescape(m[3])
	if err != nil {
		return nil, err
	}
	name, err := url.PathUnescape(m[4])
	if err != nil {
		return nil, err
	}
	token := githubToken(ctx)
	if token == "" {
		return nil, fmt.Errorf("404 Not Found; %s/%s may be private, and %w", owner, repo, ErrNoGitHubToken)
	}

	release := "https://api.github.com/repos/" + owner + "/" + repo + "/releases/tags/" + url.PathEscape(tag)
	resp, err := s.githubGet(ctx, release, token, "application/vnd.github+json")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if err := githubAuthError(resp); err != nil {
		return nil, fmt.Errorf("find release %s of %s/%s: %w", tag, owner, repo, err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("find release %s of %s/%s: %s; check that it's published and your GitHub token can read the repository", tag, owner, repo, resp.Status)
	}
	var body struct {
		Assets []struct {
			Name string `json:"name"`
			URL  string `json:"url"`
		} `json:"assets"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, fmt.Errorf("read release %s of %s/%s: %w", tag, owner, repo, err)
	}
	for _, a := range body.Assets {
		if a.Name != name {
			continue
		}
		// The API redirects to a signed URL on another host, and the client
		// drops the Authorization header when it follows the redirect.
		resp, err := s.githubGet(ctx, a.URL, token, "application/octet-stream")
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			if err := githubAuthError(resp); err != nil {
				return nil, err
			}
			return nil, errors.New(resp.Status)
		}
		return resp.Body, nil
	}
	return nil, fmt.Errorf("release %s of %s/%s has no asset %s", tag, owner, repo, name)
}

// githubAuthError returns an ErrGitHubAuth error when GitHub rejected the
// token or denied it access, and nil otherwise. A 403 from an exhausted rate
// limit isn't a credentials problem.
func githubAuthError(resp *http.Response) error {
	switch {
	case resp.StatusCode == http.StatusUnauthorized,
		resp.StatusCode == http.StatusForbidden && resp.Header.Get("X-Ratelimit-Remaining") != "0":
		return fmt.Errorf("%w: %s", ErrGitHubAuth, resp.Status)
	}
	return nil
}

func (s *Store) githubGet(ctx context.Context, url, token, accept string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", accept)
	return s.HTTPClient.Do(req)
}

// githubToken returns a GitHub token from the environment, as gh reads it, or
// from the git credential helper that authenticated the clone. It returns ""
// when there is none.
func githubToken(ctx context.Context) string {
	for _, env := range []string{"GH_TOKEN", "GITHUB_TOKEN"} {
		if token := os.Getenv(env); token != "" {
			return token
		}
	}
	// A credential helper may open a dialog or browser sign-in, which would
	// surprise a user who installed over SSH or from a public repository.
	noPrompt := []string{"GIT_ASKPASS=true", "SSH_ASKPASS=true", "GCM_INTERACTIVE=never"}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := runGit(ctx, strings.NewReader("protocol=https\nhost=github.com\n\n"), noPrompt, "credential", "fill")
	if err != nil {
		return ""
	}
	for line := range strings.Lines(out) {
		if token, ok := strings.CutPrefix(strings.TrimSpace(line), "password="); ok {
			return token
		}
	}
	return ""
}
