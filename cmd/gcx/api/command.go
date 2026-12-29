package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"strings"

	cmdconfig "github.com/grafana/gcx/cmd/gcx/config"
	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/gcx/internal/httputils"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/telemetry"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"k8s.io/client-go/rest"
)

type apiOpts struct {
	IO      cmdio.Options
	Method  string
	Data    string
	Headers []string
}

func (opts *apiOpts) setup(flags *pflag.FlagSet) {
	opts.IO.DefaultFormat("json")
	opts.IO.BindFlags(flags)

	// Clarify that -o only shapes JSON-parseable responses (non-JSON bodies
	// pass through raw), while keeping the codec list accurate: the full
	// registry (including agents) is accepted, so the menu must not
	// understate it. Only the leading sentence is replaced.
	if f := flags.Lookup("output"); f != nil {
		f.Usage = strings.Replace(f.Usage, "Output format.", "Output format for JSON responses.", 1)
	}

	flags.StringVarP(&opts.Method, "method", "X", "", "HTTP method (default: GET, or POST if -d is set)")
	flags.StringVarP(&opts.Data, "data", "d", "", "Request body (use @file for file, @- for stdin). Implies POST.")
	flags.StringArrayVarP(&opts.Headers, "header", "H", nil, "Custom headers (repeatable)")
}

func (opts *apiOpts) Validate() error {
	if err := opts.IO.Validate(); err != nil {
		return err
	}
	if opts.Method != "" {
		// The verb vocabulary is shared with the usage event, so a method
		// that validates here is always one telemetry can record.
		method := strings.ToUpper(opts.Method)
		if !telemetry.IsKnownHTTPMethod(method) {
			return &gcxerrors.UsageError{Message: fmt.Sprintf("invalid method %q: must be one of %s", opts.Method, strings.Join(telemetry.HTTPMethods(), ", "))}
		}
	}
	return nil
}

func (opts *apiOpts) effectiveMethod() string {
	if opts.Method != "" {
		return strings.ToUpper(opts.Method)
	}
	if opts.Data != "" {
		return "POST"
	}
	return "GET"
}

// Command returns the api command.
func Command() *cobra.Command {
	configOpts := &cmdconfig.Options{}
	opts := &apiOpts{}

	cmd := &cobra.Command{
		Use:   "api PATH",
		Short: "Make direct HTTP requests to the Grafana API",
		Long:  "Send HTTP requests to a path on the configured Grafana stack using its authentication. PATH must be stack-relative, such as /api/health. Absolute URLs are not supported. Supports GET, POST, PUT, PATCH, DELETE with custom headers and request bodies.",
		Example: `  # List all datasources
  gcx api /api/datasources

  # Get a specific datasource by UID
  gcx api /api/datasources/uid/my-prometheus

  # Get Grafana health status
  gcx api /api/health

  # Create a folder (POST implied by -d)
  gcx api /api/folders -d '{"title":"My Folder"}'

  # Create a dashboard from a file
  gcx api /api/dashboards/db -d @dashboard.json

  # Delete a dashboard
  gcx api /api/dashboards/uid/my-dashboard -X DELETE

  # Output as YAML
  gcx api /api/datasources -o yaml`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.Validate(); err != nil {
				return err
			}

			path := args[0]
			if err := validateAPIPath(path); err != nil {
				usageErr := gcxerrors.NewCommandUsageError(cmd, "", err)
				usageErr.Suggestions = append([]string{"Use a stack-relative path: gcx api /api/health"}, usageErr.Suggestions...)
				return usageErr
			}
			if !strings.HasPrefix(path, "/") {
				path = "/" + path
			}

			body, err := resolveBody(cmd, opts.Data)
			if err != nil {
				return err
			}

			// Record the anonymous usage shape before anything that can fail
			// on config or network, so failed invocations keep their route
			// detail. RecordAPIRequest reduces the path to a known-route
			// template and the body to allowlisted datasource types; the raw
			// path and body are never recorded.
			telemetry.RecordAPIRequest(opts.effectiveMethod(), path, body)

			cfg, err := configOpts.LoadGrafanaConfig(cmd.Context())
			if err != nil {
				return err
			}

			resp, err := doRequest(cmd.Context(), cfg, opts.effectiveMethod(), path, body, opts.Headers)
			if err != nil {
				return err
			}
			defer resp.Body.Close()

			return outputResponse(cmd, opts, resp)
		},
	}

	configOpts.BindFlags(cmd.PersistentFlags())
	opts.setup(cmd.Flags())
	return cmd
}

func validateAPIPath(path string) error {
	if strings.TrimSpace(path) == "" {
		return fmt.Errorf("invalid PATH %q: PATH is empty; use a path on the configured stack", path)
	}
	parsed, err := url.Parse(path)
	if err != nil {
		return fmt.Errorf("invalid PATH %q: malformed path: %w", path, err)
	}
	if parsed.IsAbs() || parsed.Host != "" || strings.HasPrefix(path, "//") {
		return fmt.Errorf("invalid PATH %q: URL is not relative to the configured stack; use 'gcx irm' commands for IRM resources", path)
	}
	return nil
}

// resolveBody returns the request body bytes, or nil when no body was given.
// The body is materialized (rather than streamed) so the telemetry recording
// can inspect it without consuming the reader the request needs.
func resolveBody(cmd *cobra.Command, data string) ([]byte, error) {
	if data == "" {
		return nil, nil
	}
	if data == "@-" {
		b, err := io.ReadAll(cmd.InOrStdin())
		if err != nil {
			return nil, fmt.Errorf("failed to read stdin: %w", err)
		}
		return b, nil
	}
	if strings.HasPrefix(data, "@") {
		b, err := os.ReadFile(data[1:])
		if err != nil {
			return nil, fmt.Errorf("failed to read file: %w", err)
		}
		return b, nil
	}
	return []byte(data), nil
}

func doRequest(ctx context.Context, cfg config.NamespacedRESTConfig, method, path string, body []byte, headers []string) (*http.Response, error) {
	httpClient, err := rest.HTTPClientFor(&cfg.Config)
	if err != nil {
		return nil, fmt.Errorf("failed to create HTTP client: %w", err)
	}

	// Ad-hoc headers are parsed up front so the JSON default below and the
	// host-scoped transport can honor an explicit -H 'Content-Type: ...'.
	scoped := make(map[string]string, len(headers))
	for i, h := range headers {
		parts := strings.SplitN(h, ":", 2)
		if len(parts) != 2 {
			return nil, fmt.Errorf("invalid header %d of %d: expected Key: value (e.g. Content-Type: application/json)", i+1, len(headers))
		}
		scoped[textproto.CanonicalMIMEHeaderKey(strings.TrimSpace(parts[0]))] = strings.TrimSpace(parts[1])
	}

	var reqBody io.Reader = http.NoBody
	if body != nil {
		reqBody = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, cfg.Host+path, reqBody)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	// Bodies default to JSON, but only when the caller did not pass an
	// explicit Content-Type: the host-scoped transport below leaves an
	// existing header alone, so this default would otherwise clobber -H.
	if body != nil {
		if _, ok := scoped["Content-Type"]; !ok {
			req.Header.Set("Content-Type", "application/json")
		}
	}

	// Ad-hoc headers are attached by a host-scoped transport instead of the
	// request: Go's default redirect policy strips only Authorization/Cookie-
	// style headers when the host changes, so custom headers on the request
	// would follow a redirect to any host. Each hop re-enters RoundTrip, where
	// the host check keeps them on the configured stack host. The REST client
	// chain's configured gateway headers run below this transport and do not
	// clobber a header already set here. Keys are canonicalized so
	// case-differing duplicate flags (e.g. -H 'content-type: ...' -H
	// 'Content-Type: ...') collapse into one map entry: the last flag wins
	// deterministically instead of iterating the map in random order.
	if len(headers) > 0 {
		// Same scheme-qualified authority rule as the configured gateway
		// headers (HeaderHosts): the -H credential stays on the request's own
		// scheme://host and never follows an https-to-http downgrade or a
		// cross-host redirect.
		httpClient.Transport = &httputils.HeadersTransport{
			Base:    httpClient.Transport,
			Headers: scoped,
			Hosts:   config.HeaderHosts(config.GrafanaConfig{Server: cfg.Host}),
		}
	}

	return httpClient.Do(req)
}

func outputResponse(cmd *cobra.Command, opts *apiOpts, resp *http.Response) error {
	// A server-sent event stream may never end, so pass it through as it
	// arrives instead of reading it whole.
	if resp.StatusCode < 400 && isEventStream(resp) {
		if _, err := io.Copy(cmd.OutOrStdout(), resp.Body); err != nil {
			return fmt.Errorf("failed to read response stream: %w", err)
		}
		return nil
	}

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("failed to read response: %w", err)
	}

	if resp.StatusCode >= 400 {
		if len(respBody) == 0 {
			return &gcxerrors.HTTPStatusError{
				Status:  resp.StatusCode,
				Message: fmt.Sprintf("HTTP %d %s", resp.StatusCode, http.StatusText(resp.StatusCode)),
			}
		}
		return &gcxerrors.HTTPStatusError{
			Status:  resp.StatusCode,
			Message: fmt.Sprintf("HTTP %d: %s", resp.StatusCode, string(respBody)),
		}
	}

	// HTML means we hit the Grafana frontend SPA, not an API endpoint.
	if isHTMLResponse(resp) {
		finalURL := ""
		if resp.Request != nil && resp.Request.URL != nil {
			finalURL = resp.Request.URL.String()
		}
		if finalURL != "" {
			cmdio.Warning(cmd.ErrOrStderr(),
				"Response is not JSON. Ensure the API path is valid (requested: %s).",
				finalURL)
		} else {
			cmdio.Warning(cmd.ErrOrStderr(),
				"Response is not JSON. Ensure the API path is valid.")
		}
	}

	// Try to parse as JSON for structured output
	var data any
	if err := json.Unmarshal(respBody, &data); err != nil {
		// Not JSON - output as-is
		_, err := cmd.OutOrStdout().Write(respBody)
		return err
	}

	return opts.IO.Encode(cmd.OutOrStdout(), data)
}

// isHTMLResponse reports whether the response Content-Type indicates HTML.
func isHTMLResponse(resp *http.Response) bool { return hasMediaType(resp, "text/html") }

func isEventStream(resp *http.Response) bool { return hasMediaType(resp, "text/event-stream") }

func hasMediaType(resp *http.Response, want string) bool {
	ct := resp.Header.Get("Content-Type")
	// Strip parameters like `; charset=utf-8`.
	if i := strings.IndexByte(ct, ';'); i >= 0 {
		ct = ct[:i]
	}
	return strings.EqualFold(strings.TrimSpace(ct), want)
}
