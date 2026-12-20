package gcp

import (
	"fmt"
	"testing"
)

func TestSpecForTokenEndpoint(t *testing.T) {
	t.Parallel()
	const keyFmt = `{"client_email":"gcx-grafana@example-proj-a.iam.gserviceaccount.com","private_key":"-----PLACEHOLDER-----","token_uri":%q}`
	tests := []struct {
		name     string
		tokenURI string
		wantErr  bool
		wantURI  string
	}{
		{name: "google endpoint", tokenURI: googleOAuthEndpoint, wantURI: googleOAuthEndpoint},
		{name: "missing endpoint defaults to google", tokenURI: "", wantURI: googleOAuthEndpoint},
		{name: "other host is refused", tokenURI: "https://example.invalid/token", wantErr: true},
		{name: "plain http is refused", tokenURI: "http://oauth2.googleapis.com/token", wantErr: true},
		{name: "look-alike host is refused", tokenURI: "https://oauth2.googleapis.com.example.invalid/token", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			spec, err := specFor(ServiceMonitoring, "example-proj-a", []byte(fmt.Sprintf(keyFmt, tt.tokenURI)))
			if (err != nil) != tt.wantErr {
				t.Fatalf("error = %v, wantErr %v", err, tt.wantErr)
			}
			if !tt.wantErr && spec.JSONData["tokenUri"] != tt.wantURI {
				t.Errorf("tokenUri = %v, want %v", spec.JSONData["tokenUri"], tt.wantURI)
			}
		})
	}
}
