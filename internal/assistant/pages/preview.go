package pages

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// Bundle is a build of a page as the stack serves it: one script, one
// stylesheet and the page's named queries.
type Bundle struct {
	Version    int             `json:"version"`
	JavaScript string          `json:"javascript"`
	CSS        string          `json:"css"`
	Bindings   json.RawMessage `json:"bindings,omitempty"`
}

// Bundle reads a version of a draft page as it was built.
func (c *Client) Bundle(ctx context.Context, chatID, pageID, releaseID string) (*Bundle, error) {
	var out struct {
		Bundle Bundle `json:"bundle"`
	}
	err := c.do(ctx, http.MethodGet, c.draftPath(chatID, pageID)+"/releases/"+url.PathEscape(releaseID), nil, &out, "read page build")
	if routeMissing(err) {
		return nil, fmt.Errorf("%w: it cannot read a page's build (%w)", ErrRefused, err)
	}
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(out.Bundle.JavaScript) == "" {
		return nil, errors.New("the page's build has no script")
	}
	return &out.Bundle, nil
}

// previewDocument is the envelope the stack serves a build in: its content
// security policy, startup error reporting and fragment links. Keep it in
// step with the Assistant's page document.
//
//go:embed preview_document.html
var previewDocument string

//go:embed preview_host.html
var previewHostTemplate string

var previewHost = template.Must(template.New("preview").Parse(previewHostTemplate)) //nolint:gochecknoglobals // Parsed once from an embedded file.

// PreviewDocument returns the page document for a build, with the bundle
// inlined as the stack inlines it.
func PreviewDocument(bundle *Bundle) (string, error) {
	// json.Marshal escapes <, > and &, so the bundle can't end the script.
	data, err := json.Marshal(bundle)
	if err != nil {
		return "", err
	}
	prefix, suffix, ok := strings.Cut(previewDocument, "__PAGES_BUNDLE__")
	if !ok {
		return "", errors.New("the preview document has no bundle placeholder")
	}
	return prefix + string(data) + suffix, nil
}

// PreviewEvent is something the previewed page reported: that it is ready,
// an error, a query or an action it needs Grafana for, or a link it opened.
type PreviewEvent struct {
	Kind    string `json:"kind"`
	Message string `json:"message"`
}

// PreviewOptions describes the page a preview shows.
type PreviewOptions struct {
	Title     string
	ReleaseID string
	// ColorMode is light or dark.
	ColorMode string
	// Events receives what the page reports.
	Events func(PreviewEvent)
}

// NewPreview serves a build of a page at /, in a sandboxed frame whose host
// answers the page's requests without Grafana: queries, native panels and
// actions fail with an explanation. It holds no credentials, so it only
// needs a loopback listener.
func NewPreview(bundle *Bundle, opts PreviewOptions) (http.Handler, error) {
	document, err := PreviewDocument(bundle)
	if err != nil {
		return nil, err
	}
	if opts.ColorMode != "light" {
		opts.ColorMode = "dark"
	}
	nonce, err := randomHex(16)
	if err != nil {
		return nil, err
	}
	// Only the host page may report events, not another site the browser has open.
	token, err := randomHex(32)
	if err != nil {
		return nil, err
	}
	context := map[string]any{
		"range":     map[string]string{"from": "now-6h", "to": "now"},
		"colorMode": opts.ColorMode,
		"timezone":  "browser",
		"locale":    "en-US",
		"refresh":   0,
	}
	var page bytes.Buffer
	err = previewHost.Execute(&page, map[string]any{
		"Title": opts.Title, "Release": opts.ReleaseID, "ColorMode": opts.ColorMode, "Nonce": nonce,
		"Config": map[string]any{"document": document, "context": context, "token": token},
	})
	if err != nil {
		return nil, err
	}
	// The page's frame is srcdoc, which inherits this policy: allow its own
	// bootstrap nonce as well as the host's.
	policy := "default-src 'none'; script-src 'nonce-" + nonce + "' 'nonce-pages-bootstrap'; style-src 'unsafe-inline'; " +
		"img-src data: blob:; font-src data:; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Security-Policy", policy)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = w.Write(page.Bytes())
	})
	mux.HandleFunc("POST /events", func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Preview-Token")), []byte(token)) != 1 {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		var event PreviewEvent
		if err := json.NewDecoder(io.LimitReader(r.Body, 8<<10)).Decode(&event); err != nil || event.Kind == "" {
			http.Error(w, "bad event", http.StatusBadRequest)
			return
		}
		if opts.Events != nil {
			opts.Events(event)
		}
		w.WriteHeader(http.StatusNoContent)
	})
	return mux, nil
}

func randomHex(n int) (string, error) {
	data := make([]byte, n)
	if _, err := rand.Read(data); err != nil {
		return "", err
	}
	return hex.EncodeToString(data), nil
}
