package gcp

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	googleOAuthEndpoint = "https://oauth2.googleapis.com/token"
	cloudPlatformScope  = "https://www.googleapis.com/auth/cloud-platform"
	jwtGrantType        = "urn:ietf:params:oauth:grant-type:jwt-bearer"
	tokenLifetime       = time.Hour
)

// JWTTokenSource implements KeyTokenSource with the OAuth 2.0 JWT bearer flow,
// using only the standard library. It never logs or returns key material.
type JWTTokenSource struct {
	HTTP *http.Client
	// TokenURL replaces the token endpoint named in the key file. Tests use it;
	// when empty, the key's own endpoint must be Google's.
	TokenURL string
	// Now returns the current time. It defaults to time.Now.
	Now func() time.Time
}

type keyFile struct {
	ClientEmail string `json:"client_email"`
	PrivateKey  string `json:"private_key"`
	TokenURI    string `json:"token_uri"`
}

// Token signs a short-lived assertion with the key and exchanges it for an
// access token.
func (s JWTTokenSource) Token(ctx context.Context, credentials []byte) (string, error) {
	var kf keyFile
	if err := json.Unmarshal(credentials, &kf); err != nil {
		return "", errors.New("the key file is not valid JSON")
	}
	endpoint, err := s.endpoint(kf)
	if err != nil {
		return "", err
	}
	assertion, err := s.assertion(kf, endpoint)
	if err != nil {
		return "", err
	}
	form := url.Values{"grant_type": {jwtGrantType}, "assertion": {assertion}}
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
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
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

// endpoint returns the token endpoint, refusing to send a signed assertion
// anywhere but Google.
func (s JWTTokenSource) endpoint(kf keyFile) (string, error) {
	if s.TokenURL != "" {
		return s.TokenURL, nil
	}
	if kf.TokenURI != "" && kf.TokenURI != googleOAuthEndpoint {
		return "", errors.New("the key file names an unexpected token endpoint")
	}
	return googleOAuthEndpoint, nil
}

func (s JWTTokenSource) assertion(kf keyFile, audience string) (string, error) {
	if kf.ClientEmail == "" || kf.PrivateKey == "" {
		return "", errors.New("the key file has no client email or private key")
	}
	block, _ := pem.Decode([]byte(kf.PrivateKey))
	if block == nil {
		return "", errors.New("the key file's private key is not PEM encoded")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return "", errors.New("the key file's private key cannot be parsed")
	}
	key, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return "", errors.New("the key file's private key is not an RSA key")
	}
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	issued := now()
	header, err := json.Marshal(struct {
		Alg string `json:"alg"`
		Typ string `json:"typ"`
	}{"RS256", "JWT"})
	if err != nil {
		return "", err
	}
	claims, err := json.Marshal(struct {
		Iss   string `json:"iss"`
		Scope string `json:"scope"`
		Aud   string `json:"aud"`
		Iat   int64  `json:"iat"`
		Exp   int64  `json:"exp"`
	}{kf.ClientEmail, cloudPlatformScope, audience, issued.Unix(), issued.Add(tokenLifetime).Unix()})
	if err != nil {
		return "", err
	}
	enc := base64.RawURLEncoding
	signingInput := enc.EncodeToString(header) + "." + enc.EncodeToString(claims)
	digest := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		return "", errors.New("signing the assertion failed")
	}
	return signingInput + "." + enc.EncodeToString(sig), nil
}
