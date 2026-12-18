package gcp_test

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
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/grafana/gcx/internal/datasources/onboard/gcp"
)

// testKeyFile returns a key file holding a freshly generated throwaway RSA key.
func testKeyFile(t *testing.T, tokenURI string) ([]byte, *rsa.PublicKey) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	pemKey := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	file, err := json.Marshal(map[string]string{
		"client_email": "gcx-grafana@example-proj-a.iam.gserviceaccount.com",
		"private_key":  string(pemKey),
		"token_uri":    tokenURI,
	})
	if err != nil {
		t.Fatal(err)
	}
	return file, &key.PublicKey
}

func TestJWTTokenSourceSignsAndExchanges(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_800_000_000, 0)
	var pub *rsa.PublicKey
	var gotClaims map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.Form.Get("grant_type") != "urn:ietf:params:oauth:grant-type:jwt-bearer" {
			t.Errorf("unexpected grant %q", r.Form.Get("grant_type"))
		}
		parts := strings.Split(r.Form.Get("assertion"), ".")
		if len(parts) != 3 {
			t.Fatalf("assertion has %d parts", len(parts))
		}
		sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
		digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
		if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, digest[:], sig); err != nil {
			t.Errorf("signature does not verify: %v", err)
		}
		raw, _ := base64.RawURLEncoding.DecodeString(parts[1])
		_ = json.Unmarshal(raw, &gotClaims)
		writeJSON(w, map[string]string{"access_token": "sa-token"})
	}))
	t.Cleanup(srv.Close)
	file, pk := testKeyFile(t, "https://oauth2.googleapis.com/token")
	pub = pk

	src := gcp.JWTTokenSource{HTTP: srv.Client(), TokenURL: srv.URL, Now: func() time.Time { return now }}
	token, err := src.Token(context.Background(), file)
	if err != nil || token != "sa-token" {
		t.Fatalf("token %q, err %v", token, err)
	}
	if gotClaims["iss"] != "gcx-grafana@example-proj-a.iam.gserviceaccount.com" || gotClaims["aud"] != srv.URL {
		t.Errorf("unexpected claims %v", gotClaims)
	}
	exp, _ := gotClaims["exp"].(float64)
	iat, _ := gotClaims["iat"].(float64)
	if exp-iat != 3600 {
		t.Errorf("assertion must be short lived: %v", gotClaims)
	}
}

func TestJWTTokenSourceRefusesForeignEndpoint(t *testing.T) {
	t.Parallel()
	called := false
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	t.Cleanup(srv.Close)
	file, _ := testKeyFile(t, srv.URL)
	_, err := gcp.JWTTokenSource{HTTP: srv.Client()}.Token(context.Background(), file)
	if err == nil || called {
		t.Fatalf("a key naming a non-Google endpoint must be refused without any request (err %v, called %v)", err, called)
	}
}

func TestJWTTokenSourceRejectsBadKeys(t *testing.T) {
	t.Parallel()
	tests := map[string]string{
		"not json":    `nope`,
		"no key":      `{"client_email":"a@b"}`,
		"not pem":     `{"client_email":"a@b","private_key":"zzz"}`,
		"unparseable": "{\"client_email\":\"a@b\",\"private_key\":\"-----BEGIN PRIVATE KEY-----\\nAAAA\\n-----END PRIVATE KEY-----\\n\"}",
	}
	for name, file := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := (gcp.JWTTokenSource{HTTP: http.DefaultClient}).Token(context.Background(), []byte(file)); err == nil {
				t.Error("expected an error")
			}
		})
	}
}

func TestJWTTokenSourceErrorsHideTheResponseBody(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"echoed-secret-detail"}`))
	}))
	t.Cleanup(srv.Close)
	file, _ := testKeyFile(t, "")
	_, err := gcp.JWTTokenSource{HTTP: srv.Client(), TokenURL: srv.URL}.Token(context.Background(), file)
	if err == nil || !strings.Contains(err.Error(), "invalid_grant") || strings.Contains(err.Error(), "echoed-secret-detail") {
		t.Errorf("error should carry only the OAuth error code, got %v", err)
	}
}
