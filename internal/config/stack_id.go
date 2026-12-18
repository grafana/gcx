package config

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	authlib "github.com/grafana/authlib/types"
	"github.com/grafana/gcx/internal/auth"
	"github.com/grafana/gcx/internal/httputils"
	"github.com/grafana/grafana-app-sdk/logging"
)

var (
	errBootdataNonOK = errors.New("bootdata request failed")
	errWhoamiNonOK   = errors.New("whoami request failed")
	errNotCloudStack = errors.New("whoami namespace is not a cloud stack")
	// errExecAuth marks a failure to set up the exec credential client.
	errExecAuth = errors.New("grafana exec authentication")

	// errDiscoveryUnreachable wraps network-level failures (connection
	// refused, DNS, TLS, timeout) where the server never answered.
	errDiscoveryUnreachable = errors.New("discovery request failed")
	// errDiscoveryTransient marks HTTP answers that may succeed on retry
	// (5xx, 429), so they are never memoized as "not a cloud stack".
	errDiscoveryTransient = errors.New("discovery request failed transiently")
	// errDiscoveryAnswered marks a probe that got a non-transient HTTP
	// response without a stack ID. Only these failures are memoized.
	errDiscoveryAnswered = errors.New("server answered without a stack ID")
	// errCachedNotCloudStack is returned for servers memoized as not being a
	// cloud stack.
	errCachedNotCloudStack = errors.New("server is memoized as not a Grafana Cloud stack")
)

// stackIDCache memoizes stack-ID discoveries per server for the lifetime of
// the process, so repeated REST-config builds in a single invocation don't
// repay the network round-trip. A zero value records that the server answered
// both probes without a stack ID (e.g. on-prem Grafana).
//
//nolint:gochecknoglobals // process-wide discovery cache.
var (
	stackIDCacheMu sync.Mutex
	stackIDCache   = map[string]int64{}
)

// StackID returns the Grafana Cloud stack ID encoded in the resolved namespace
// (e.g. "stacks-12345" -> 12345), or 0 when the namespace is not a cloud stack
// namespace (on-prem org namespaces, or an unresolved/empty namespace). It lets
// callers recover the discovered stack ID without a second discovery round-trip.
func (n *NamespacedRESTConfig) StackID() int64 {
	info, err := authlib.ParseNamespace(n.Namespace)
	if err != nil {
		return 0
	}
	return info.StackID
}

// resolveNamespace returns the Kubernetes namespace for a Grafana context.
// A configured StackID is authoritative and resolves locally with no network
// call. Otherwise the cloud stack ID is discovered (memoized per server), with
// OrgID as the on-prem fallback when discovery fails.
func resolveNamespace(ctx context.Context, cfg GrafanaConfig, mode grafanaAuthMode) string {
	// A configured StackID is authoritative; Validate already guards mismatches
	// against discovery, so trust it here and skip the network round-trip.
	if cfg.StackID != 0 {
		return authlib.CloudNamespaceFormatter(cfg.StackID)
	}

	// No StackID configured: discover it (cached). Discovery takes precedence
	// over OrgID, matching prior behavior.
	if discoveredStackID, err := discoverStackIDCached(ctx, cfg, mode); err == nil {
		return authlib.CloudNamespaceFormatter(discoveredStackID)
	}

	if cfg.OrgID != 0 {
		return authlib.OrgNamespaceFormatter(cfg.OrgID)
	}
	return authlib.CloudNamespaceFormatter(cfg.StackID)
}

// cachedStackID peeks the process-lifetime discovery cache for a server without
// issuing a network round-trip. ok is false when no stack ID has been memoized
// for the server, including servers memoized as not being a cloud stack.
func cachedStackID(server string) (int64, bool) {
	key := strings.TrimSuffix(server, "/")
	stackIDCacheMu.Lock()
	defer stackIDCacheMu.Unlock()
	id, ok := stackIDCache[key]
	return id, ok && id != 0
}

// discoverStackIDCached discovers the stack ID with a process-lifetime cache
// keyed by server URL.
//
// The authenticated whoami endpoint is tried first; the unauthenticated
// /bootdata endpoint is only used when whoami is unavailable (older Grafana,
// missing or expired credentials, or a non-stack namespace). A non-stack whoami
// namespace is not treated as final: /bootdata still gets the last word so a
// deployment answering whoami with an org namespace keeps resolving its stack.
//
// When whoami cannot reach the server at all, /bootdata (same host, same
// client) is skipped so an unreachable server fails after one timeout, not two.
// When both probes get an HTTP response without a stack ID, that outcome is
// memoized too. Network errors, transient statuses (5xx, 429) and local
// failures (such as a bad TLS config) are not, so a blip does not pin a
// missing stack ID for the rest of the process.
func discoverStackIDCached(ctx context.Context, cfg GrafanaConfig, mode grafanaAuthMode) (int64, error) {
	key := strings.TrimSuffix(cfg.Server, "/")

	stackIDCacheMu.Lock()
	cached, ok := stackIDCache[key]
	stackIDCacheMu.Unlock()
	if ok {
		if cached == 0 {
			return 0, errCachedNotCloudStack
		}
		return cached, nil
	}

	id, whoamiErr := discoverStackIDWhoami(ctx, cfg, mode)
	if whoamiErr != nil && stopsDiscoveryAfterWhoami(mode, whoamiErr) {
		return 0, whoamiErr
	}
	if whoamiErr != nil {
		var bootdataErr error
		id, bootdataErr = DiscoverStackID(ctx, cfg)
		if bootdataErr != nil {
			if errors.Is(whoamiErr, errDiscoveryAnswered) && errors.Is(bootdataErr, errDiscoveryAnswered) {
				stackIDCacheMu.Lock()
				stackIDCache[key] = 0
				stackIDCacheMu.Unlock()
			}
			return 0, bootdataErr
		}
	}

	stackIDCacheMu.Lock()
	stackIDCache[key] = id
	stackIDCacheMu.Unlock()
	return id, nil
}

// stopsDiscoveryAfterWhoami reports whether a whoami failure makes /bootdata
// pointless. In OAuth mode whoami goes through the assistant proxy, so an
// unreachable proxy says nothing about cfg.Server and /bootdata is still
// tried. An exec helper that cannot run is surfaced instead of masked.
func stopsDiscoveryAfterWhoami(mode grafanaAuthMode, whoamiErr error) bool {
	if mode != grafanaAuthOAuth && errors.Is(whoamiErr, errDiscoveryUnreachable) {
		return true
	}
	return mode == grafanaAuthExec && errors.Is(whoamiErr, errExecAuth)
}

const whoamiPath = "/apis/iam.grafana.app/v0alpha1/whoami"

// discoverStackIDWhoami resolves the cloud stack ID from the authenticated
// iam.grafana.app whoami endpoint, whose "namespace" field is "stacks-<id>" on
// Grafana Cloud. A successful response with a non-stack namespace returns an
// error wrapping errNotCloudStack.
//
// The request carries the selected credentials directly rather than going
// through the OAuth RefreshTransport: token-persistence hooks are only wired
// after the REST config is built, so a refresh here would rotate the refresh
// token without saving it. An expired access token simply fails the probe.
func discoverStackIDWhoami(ctx context.Context, cfg GrafanaConfig, mode grafanaAuthMode) (int64, error) {
	base := strings.TrimSuffix(cfg.Server, "/")
	if mode == grafanaAuthOAuth {
		if cfg.OAuthToken == "" || cfg.ProxyEndpoint == "" {
			return 0, errors.New("whoami: no OAuth access token")
		}
		base = strings.TrimSuffix(cfg.ProxyEndpoint, "/") + "/api/cli/v1/proxy"
	}

	var client *http.Client
	var err error
	if mode == grafanaAuthExec {
		client, err = newExecDiscoveryHTTPClient(ctx, cfg)
	} else {
		client, err = newDiscoveryHTTPClient(ctx, cfg)
	}
	if err != nil {
		return 0, err
	}
	// Only whoami sends credentials; /bootdata keeps following any redirect.
	client.CheckRedirect = sameOriginRedirect

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+whoamiPath, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Accept", "application/json")
	switch mode {
	case grafanaAuthOAuth:
		req.Header.Set("Authorization", "Bearer "+cfg.OAuthToken)
	case grafanaAuthToken:
		req.Header.Set("Authorization", "Bearer "+cfg.APIToken)
	case grafanaAuthBasic:
		req.SetBasicAuth(cfg.User, cfg.Password)
	case grafanaAuthExec:
		// The exec transport attaches the minted bearer token.
	case grafanaAuthMTLS, grafanaAuthUnknown:
		// Client certificate (if any) is carried by the TLS config.
	}

	resp, err := doDiscoveryRequest(client, req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()

	return markAnswered(parseWhoamiResponse(resp))
}

func parseWhoamiResponse(resp *http.Response) (int64, error) {
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("%w: %w", errWhoamiNonOK, discoveryStatusError(resp.StatusCode))
	}

	var payload struct {
		Namespace string `json:"namespace"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return 0, err
	}
	namespace := strings.TrimSpace(payload.Namespace)
	if namespace == "" {
		// Not a whoami payload we understand; let the caller fall back.
		return 0, errors.New("whoami: empty namespace")
	}
	ns, err := authlib.ParseNamespace(namespace)
	if err != nil {
		return 0, err
	}
	if ns.StackID == 0 {
		return 0, fmt.Errorf("%w: %q", errNotCloudStack, namespace)
	}
	return ns.StackID, nil
}

// DiscoverStackID attempts to discover a Grafana Cloud stack namespace via the
// unauthenticated /bootdata endpoint (legacy fallback for whoami).
// It returns the parsed stack ID when the response matches the expected format.
func DiscoverStackID(ctx context.Context, cfg GrafanaConfig) (int64, error) {
	bootdataURL, err := buildBootdataURL(cfg.Server)
	if err != nil {
		return 0, err
	}

	client, err := newDiscoveryHTTPClient(ctx, cfg)
	if err != nil {
		return 0, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, bootdataURL.String(), nil)
	if err != nil {
		return 0, err
	}

	resp, err := doDiscoveryRequest(client, req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()

	return markAnswered(parseBootdataResponse(resp))
}

func parseBootdataResponse(resp *http.Response) (int64, error) {
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("%w: %w", errBootdataNonOK, discoveryStatusError(resp.StatusCode))
	}

	var payload struct {
		Settings struct {
			Namespace string `json:"namespace"`
		} `json:"settings"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return 0, err
	}

	namespace := strings.TrimSpace(payload.Settings.Namespace)
	if namespace == "" {
		return 0, errors.New("empty namespace")
	}

	ns, err := authlib.ParseNamespace(namespace)
	if err != nil {
		return 0, err
	}

	if ns.StackID == 0 {
		return 0, errors.New("discovered stack id is 0")
	}

	return ns.StackID, nil
}

// doDiscoveryRequest sends a discovery probe, wrapping network-level failures
// in errDiscoveryUnreachable.
func doDiscoveryRequest(client *http.Client, req *http.Request) (*http.Response, error) {
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errDiscoveryUnreachable, err)
	}
	return resp, nil
}

// discoveryStatusError describes a non-OK discovery status, wrapping
// errDiscoveryTransient for statuses that may succeed on retry.
func discoveryStatusError(status int) error {
	if status >= http.StatusInternalServerError || status == http.StatusTooManyRequests {
		return fmt.Errorf("%w: status %d", errDiscoveryTransient, status)
	}
	return fmt.Errorf("status %d", status)
}

// markAnswered wraps a failure parsing an HTTP response in
// errDiscoveryAnswered, unless the status was transient.
func markAnswered(id int64, err error) (int64, error) {
	if err != nil && !errors.Is(err, errDiscoveryTransient) {
		return 0, fmt.Errorf("%w: %w", errDiscoveryAnswered, err)
	}
	return id, err
}

func buildBootdataURL(server string) (*url.URL, error) {
	parsed, err := url.Parse(server)
	if err != nil {
		return nil, err
	}

	trimmedPath := strings.TrimSuffix(parsed.Path, "/")
	parsed.Path = trimmedPath + "/bootdata"
	parsed.RawQuery = ""
	parsed.Fragment = ""

	return parsed, nil
}

// sameOriginRedirect refuses redirects that leave the original origin: whoami
// sets credentials itself, and Go keeps them on subdomain, scheme and port
// changes. A same-host upgrade from http to https on default ports is
// allowed, since the first request already sent the credentials over http.
func sameOriginRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	from := via[len(via)-1].URL
	if auth.SameOrigin(req.URL, from) || isHTTPSUpgrade(from, req.URL) {
		return nil
	}
	logging.FromContext(req.Context()).Debug("refusing cross-origin whoami redirect", "from", from.Redacted(), "to", req.URL.Redacted())
	return fmt.Errorf("refusing redirect to %s", req.URL.Redacted())
}

func isHTTPSUpgrade(from, to *url.URL) bool {
	return strings.EqualFold(from.Scheme, "http") && strings.EqualFold(to.Scheme, "https") &&
		strings.EqualFold(from.Hostname(), to.Hostname()) &&
		(from.Port() == "" || from.Port() == "80") && (to.Port() == "" || to.Port() == "443")
}

// newExecDiscoveryHTTPClient is the 5s no-retry discovery client for exec
// auth. It builds the exec transport directly instead of going through
// NewNamespacedRESTConfig, which would recurse into stack discovery. The 5s
// timeout is applied inside WrapTransport rather than Client.Timeout so
// interactive exec helpers (for example, a browser SSO login) can finish
// before the HTTP discovery deadline starts.
func newExecDiscoveryHTTPClient(ctx context.Context, cfg GrafanaConfig) (*http.Client, error) {
	client, err := newExecHTTPClient(ctx, cfg.Server, cfg.TLS, cfg.Exec, false, 5*time.Second)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errExecAuth, err)
	}
	return client, nil
}

func newDiscoveryHTTPClient(ctx context.Context, cfg GrafanaConfig) (*http.Client, error) {
	// No retry: discovery is optional (callers fall back to the org
	// namespace) and runs on most commands, so it must fail fast.
	opts := httputils.ClientOpts{Timeout: 5 * time.Second, DisableRetry: true}
	if cfg.TLS != nil {
		tlsCfg, err := cfg.TLS.ToStdTLSConfig()
		if err != nil {
			return nil, fmt.Errorf("TLS configuration: %w", err)
		}
		opts.TLSConfig = tlsCfg
	}

	return httputils.NewClient(ctx, opts), nil
}
