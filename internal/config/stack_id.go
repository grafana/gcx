package config

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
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
	if whoamiErr != nil {
		// In OAuth mode whoami goes through the assistant proxy, so an
		// unreachable proxy says nothing about cfg.Server; still try /bootdata.
		if mode != grafanaAuthOAuth && errors.Is(whoamiErr, errDiscoveryUnreachable) {
			return 0, whoamiErr
		}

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

	client, err := newDiscoveryHTTPClient(ctx, cfg)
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
	case grafanaAuthMTLS, grafanaAuthUnknown:
		// Client certificate (if any) is carried by the TLS config.
	}

	// The whoami request targets the Grafana server itself (or the OAuth proxy
	// endpoint that fronts it); configured headers are attached by the shared
	// discovery client's host-scoped transport, which keeps them off any other
	// host a redirect points at.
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

	// The bootdata request targets the Grafana server itself; configured
	// headers (e.g. behind a gateway that requires one) are attached by the
	// shared discovery client's host-scoped transport, which keeps them off a
	// cross-host redirect target.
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

	client := httputils.NewClient(ctx, opts)
	// Configured gateway headers ride on a host-scoped transport rather than
	// the request: Go's default redirect policy strips only
	// Authorization/Cookie-style headers when the host changes, so custom
	// headers set on the request would follow a discovery redirect to any
	// host. Each hop re-enters RoundTrip, where the host check scopes them to
	// the configured server (and, in OAuth mode, the proxy endpoint that
	// fronts it).
	if len(cfg.Headers) > 0 {
		client.Transport = &httputils.HeadersTransport{
			Base:    client.Transport,
			Headers: cfg.Headers,
			Hosts:   discoveryHeaderHosts(cfg),
		}
	}
	return client, nil
}

// discoveryHeaderHosts returns the lowercase authorities the discovery probes
// may reach: the Grafana server itself and, in OAuth mode, the proxy endpoint
// that fronts it (whoami goes through the proxy). Unlike HeaderHosts for the
// REST config, the proxy endpoint is included because the whoami probe is
// deliberately routed through it. The port is part of the match so a
// same-hostname different-port endpoint never receives the credential.
// Deduplicated.
func discoveryHeaderHosts(cfg GrafanaConfig) []string {
	var hosts []string
	for _, raw := range []string{cfg.Server, cfg.ProxyEndpoint} {
		if raw == "" {
			continue
		}
		parsed, err := url.Parse(raw)
		if err != nil {
			continue
		}
		if host := strings.ToLower(parsed.Host); host != "" {
			hosts = append(hosts, host)
		}
	}
	return slices.Compact(hosts)
}
