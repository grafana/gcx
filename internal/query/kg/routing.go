package kg

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/datasources"
	dsquery "github.com/grafana/gcx/internal/datasources/query"
	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/gcx/internal/retry"
	"github.com/grafana/grafana-app-sdk/logging"
)

// appProxyPrefix is the app plugin proxy subtree that the Knowledge Graph
// datasource serves under its own resource endpoint. Paths outside it, such as
// the KG Write API under /apis/kg.grafana.com, have no datasource route and
// stay on the app plugin proxy.
const appProxyPrefix = PluginResourcePath + "/asserts/"

// routedPrefix is the part of appProxyPrefix that is routed through the
// datasource: the api-server upstream, which the probe checks. kg-quality/
// stays on the app plugin proxy: datasource plugin versions v1.21 to v1.27
// forward it to the api-server upstream, which on a multi-tenant stack can
// answer for another tenant, and the probe cannot tell.
const routedPrefix = "api-server/"

// probePath is the datasource resource the client reads to confirm the
// datasource forwards app traffic. Plugin versions before v1.19.0 list the
// datasource but answer 404 on every forwarded path.
const probePath = "api-server/v1/stack/status"

// defaultProbeTimeout bounds one routing attempt: the datasource lookup and
// its probes. They run without retries: a datasource that fails them is
// skipped, not waited for.
const defaultProbeTimeout = 3 * time.Second

// maxRoutingAttempts is how many routing attempts run when each ends in a
// transient failure (a 5xx, timeout or transport error). They all run before
// the first routed request, so every request a client sends takes one route.
const maxRoutingAttempts = 2

// ProvisionedDatasourceUID is the UID Grafana Cloud provisions the Knowledge
// Graph datasource under. The Asserts app UI routes through it when a stack
// has several Knowledge Graph datasources.
const ProvisionedDatasourceUID = "grafanacloud-knowledgegraph"

// Route config: the kg provider key RouteConfigKey chooses how gcx reaches the
// Knowledge Graph API. RouteAuto (the default) goes through the Knowledge
// Graph datasource when one resolves and answers, and through the Asserts app
// plugin proxy otherwise. RoutePlugin always uses the app plugin proxy.
const (
	RouteConfigKey = "route"
	RouteAuto      = "auto"
	RoutePlugin    = "plugin"
)

// datasourceKind is the dsquery kind of the Knowledge Graph datasource. It
// equals knowledgegraph.Kind, which this package cannot import without
// pulling in the unified query client.
const datasourceKind = "knowledgegraph"

// RouteLoader is the config access route resolution needs.
// *providers.ConfigLoader satisfies it.
type RouteLoader interface {
	LoadFullConfig(ctx context.Context) (*config.Config, error)
	LoadProviderConfig(ctx context.Context, providerName string) (map[string]string, string, error)
}

// Option configures a Client.
type Option func(*Client)

// WithRouting routes app plugin proxy traffic as the current context's config
// says. It reads the kg provider's route key now, so an invalid value fails
// client construction. Finding the datasource waits for the first request that
// could use it, and tries in this order:
//
//  1. contexts.<name>.datasources.knowledgegraph, when set;
//  2. the provisioned datasource, ProvisionedDatasourceUID;
//  3. dsquery.ResolveDatasource, as `gcx kg kpi` uses: the only Knowledge
//     Graph datasource, or the stack's canonical one.
//
// Each candidate must answer a probe. When none does, requests use the app
// plugin proxy, except when the datasource is configured: then requests that
// would have used it fail, since the configured datasource may read another
// stack and the plugin proxy would send them to this one.
func WithRouting(ctx context.Context, loader RouteLoader) (Option, error) {
	providerCfg, _, err := loader.LoadProviderConfig(ctx, "kg")
	if err != nil {
		logging.FromContext(ctx).Debug("kg: using the app plugin proxy: could not load provider config", slog.String("error", err.Error()))
		return func(*Client) {}, nil
	}
	raw := providerCfg[RouteConfigKey]
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", RouteAuto:
	case RoutePlugin:
		return func(*Client) {}, nil
	default:
		return nil, &gcxerrors.DetailedError{
			Summary: gcxerrors.SummaryInvalidConfiguration,
			Details: fmt.Sprintf("kg provider config %s=%q is not %q or %q", RouteConfigKey, raw, RouteAuto, RoutePlugin),
			Suggestions: []string{
				"Route through the Knowledge Graph datasource when available: gcx config set stacks.<name>.providers.kg.route auto",
				"Always use the Knowledge Graph app plugin: gcx config set stacks.<name>.providers.kg.route plugin",
				"Check GRAFANA_PROVIDER_KG_ROUTE, which overrides the config file",
			},
		}
	}
	return func(c *Client) {
		currentContext := func(ctx context.Context) *config.Context {
			full, err := loader.LoadFullConfig(ctx)
			if err != nil || full == nil {
				return nil
			}
			return full.GetCurrentContext()
		}
		c.router.configured = func(ctx context.Context) string {
			if cur := currentContext(ctx); cur != nil {
				return config.DefaultDatasourceUID(*cur, datasourceKind)
			}
			return ""
		}
		c.router.discover = func(ctx context.Context) (string, probeResult) {
			// The configured UID was already tried and the provisioned one
			// probed; the context still supplies the stack slug for the
			// canonical datasource name.
			resolved, err := dsquery.DiscoverDatasource(ctx, currentContext(ctx), c.cfg, datasourceKind, ProvisionedDatasourceUID)
			if err != nil {
				logging.FromContext(ctx).Debug("kg: no Knowledge Graph datasource discovered", slog.String("error", err.Error()))
				return "", discoveryFailure(err)
			}
			return resolved.UID, probeOK
		}
	}, nil
}

// router decides, once per client, whether app proxy traffic goes through the
// Knowledge Graph datasource or the Asserts app plugin proxy.
type router struct {
	// configured returns the configured datasource UID, or "". discover
	// returns a discovered one other than ProvisionedDatasourceUID, or ""
	// with the reason none was found. Both nil means the client never
	// routes through a datasource.
	configured func(ctx context.Context) string
	discover   func(ctx context.Context) (string, probeResult)

	probeTimeout time.Duration

	mu   sync.Mutex
	done bool
	// dsBase is "/api/datasources/uid/<uid>/resources/", or empty when
	// traffic stays on the app plugin proxy. err is set instead when the
	// configured datasource failed its probe.
	dsBase string
	err    error
}

// probeResult is the outcome of probing one datasource.
type probeResult int

const (
	probeOK        probeResult = iota // 2xx: the datasource serves app traffic.
	probeRejected                     // 4xx: it does not, and will not on retry.
	probeTransient                    // 5xx, 408, 429, timeout or transport error.
)

// attempt is the outcome of one routing attempt. configuredUID is set when
// the configured datasource was the only candidate; status is its probe's
// HTTP status, or 0 when the probe got no response.
type attempt struct {
	base          string
	result        probeResult
	configuredUID string
	status        int
}

// URL returns the absolute URL for an app plugin proxy path. When the client
// routes through a Knowledge Graph datasource that passed its probe, a path
// under the proxy's asserts/api-server/ subtree is rewritten to the datasource's resource
// endpoint, the same rewrite the Asserts app UI applies:
//
//	/api/plugins/grafana-asserts-app/resources/asserts/api-server/v1/search
//	→ /api/datasources/uid/<uid>/resources/api-server/v1/search
//
// Every other path, and every path when no datasource is usable, is used
// unchanged. The error is set when a configured datasource failed its probe and
// the path would have gone through it.
func (c *Client) URL(ctx context.Context, path string) (string, error) {
	routed, err := c.route(ctx, path)
	if err != nil {
		return "", err
	}
	return c.host + routed, nil
}

func (c *Client) route(ctx context.Context, path string) (string, error) {
	rest, ok := strings.CutPrefix(path, appProxyPrefix)
	if !ok || !strings.HasPrefix(rest, routedPrefix) || (c.router.configured == nil && c.router.discover == nil) {
		return path, nil
	}
	base, err := c.datasourceBase(ctx)
	if err != nil {
		return "", err
	}
	if base == "" {
		return path, nil
	}
	return base + rest, nil
}

// datasourceBase decides the route on first use, before any routed request
// is sent, and keeps it for the client's lifetime, so one command never splits
// its requests across two routes. A transient failure is retried at once, up
// to maxRoutingAttempts. Only the caller's context ending leaves the route
// undecided: the request fails with the context's error and a later request
// decides afresh. A configured datasource that fails gives an error, never the
// app plugin proxy.
func (c *Client) datasourceBase(ctx context.Context) (string, error) {
	c.router.mu.Lock()
	defer c.router.mu.Unlock()
	if c.router.done {
		return c.router.dsBase, c.router.err
	}
	var a attempt
	for range maxRoutingAttempts {
		a = c.routingAttempt(ctx)
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if a.result != probeTransient {
			break
		}
	}
	var err error
	if a.configuredUID != "" && a.result != probeOK {
		err = configuredDatasourceError(a.configuredUID, a.status)
	}
	c.router.done, c.router.dsBase, c.router.err = true, a.base, err
	return a.base, err
}

// routingAttempt runs findDatasource once within the probe timeout.
func (c *Client) routingAttempt(ctx context.Context) attempt {
	timeout := c.router.probeTimeout
	if timeout <= 0 {
		timeout = defaultProbeTimeout
	}
	attemptCtx, cancel := context.WithTimeout(retry.WithoutRetries(ctx), timeout)
	defer cancel()
	return c.findDatasource(attemptCtx)
}

// findDatasource probes the candidates in WithRouting's order and returns the
// first one that answers. The result is probeTransient when any candidate
// failed transiently and none answered. A configured datasource is the only
// candidate when there is one.
func (c *Client) findDatasource(ctx context.Context) attempt {
	if c.router.configured != nil {
		if uid := c.router.configured(ctx); uid != "" {
			base, result, status := c.probeDatasource(ctx, uid)
			return attempt{base: base, result: result, configuredUID: uid, status: status}
		}
	}
	if c.router.discover == nil {
		return attempt{result: probeRejected}
	}
	base, result, _ := c.probeDatasource(ctx, ProvisionedDatasourceUID)
	if result == probeOK {
		return attempt{base: base, result: result}
	}
	uid, found := c.router.discover(ctx)
	if uid == "" {
		if found == probeTransient {
			result = probeTransient
		}
		return attempt{result: result}
	}
	base, discovered, _ := c.probeDatasource(ctx, uid)
	if discovered != probeOK && result == probeTransient {
		return attempt{result: probeTransient}
	}
	return attempt{base: base, result: discovered}
}

// discoveryFailure classifies a datasource lookup error: a server error,
// timeout or transport error is transient; anything else, such as no or
// several matching datasources, is final.
func discoveryFailure(err error) probeResult {
	if apiErr, ok := errors.AsType[*datasources.APIError](err); ok {
		if apiErr.StatusCode >= 500 {
			return probeTransient
		}
		return probeRejected
	}
	if _, ok := errors.AsType[net.Error](err); ok || errors.Is(err, context.DeadlineExceeded) {
		return probeTransient
	}
	return probeRejected
}

// configuredDatasourceError explains why requests fail when the configured
// Knowledge Graph datasource does not answer its probe, classified by the
// probe's status (0 when it got no response), as docs/design/errors.md asks.
func configuredDatasourceError(uid string, status int) error {
	const fallbackNote = "gcx does not fall back to the app plugin, which may serve another stack"
	otherDatasource := "Set another datasource: gcx config set contexts.<name>.datasources.knowledgegraph <uid>"
	usePlugin := "Always use the Knowledge Graph app plugin: gcx config set stacks.<name>.providers.kg.route plugin"
	retry := "Retry the command: the datasource may be briefly unavailable"
	check := fmt.Sprintf("the Knowledge Graph datasource %q set in datasources.knowledgegraph", uid)

	e := &gcxerrors.DetailedError{}
	switch {
	case status == http.StatusUnauthorized:
		e.Summary = gcxerrors.SummaryAuthenticationFailed
		e.Details = fmt.Sprintf("%s rejected the credentials (HTTP 401); %s", check, fallbackNote)
		e.Suggestions = []string{"Check the context's credentials: gcx config check"}
		e.ExitCode = new(gcxerrors.ExitAuthFailure)
	case status == http.StatusForbidden:
		e.Summary = gcxerrors.SummaryAuthorizationFailed
		e.Details = fmt.Sprintf("%s denied access (HTTP 403); %s", check, fallbackNote)
		e.Suggestions = []string{
			fmt.Sprintf("Ask a stack admin for the Query permission (datasources:query) on datasource %q", uid),
			otherDatasource, usePlugin,
		}
		e.ExitCode = new(gcxerrors.ExitAuthFailure)
	case status == 0:
		e.Summary = gcxerrors.SummaryNetworkError
		e.Details = fmt.Sprintf("%s did not answer the check (a timeout or connection error); %s", check, fallbackNote)
		e.Suggestions = []string{retry, usePlugin}
	case status >= 500 || isTransientStatus(status):
		e.Summary = gcxerrors.SummaryAPIError
		e.Details = fmt.Sprintf("%s failed the check with HTTP %d; %s", check, status, fallbackNote)
		e.Suggestions = []string{retry, usePlugin}
	default:
		e.Summary = gcxerrors.SummaryInvalidConfiguration
		e.Details = fmt.Sprintf("%s rejected the check with HTTP %d: it may not exist, not be a Knowledge Graph datasource, or run a plugin older than v1.19.0; %s", check, status, fallbackNote)
		e.Suggestions = []string{otherDatasource, usePlugin}
	}
	return e
}

// isTransientStatus reports a 4xx status that a later request may not get:
// a request timeout or rate limiting.
func isTransientStatus(status int) bool {
	return status == http.StatusRequestTimeout || status == http.StatusTooManyRequests
}

// probeDatasource returns the datasource resource base when the datasource
// answers the probe with a 2xx status, and the probe's HTTP status, or 0 when
// it got no response.
func (c *Client) probeDatasource(ctx context.Context, uid string) (string, probeResult, int) {
	base := "/api/datasources/uid/" + url.PathEscape(uid) + "/resources/"
	logger := logging.FromContext(ctx).With(slog.String("datasource_uid", uid))
	fail := func(result probeResult, status int, reason slog.Attr) (string, probeResult, int) {
		logger.Debug("kg: Knowledge Graph datasource probe failed", reason)
		return "", result, status
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.host+base+probePath, nil)
	if err != nil {
		return fail(probeRejected, 0, slog.String("error", err.Error()))
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return "", probeTransient, 0
		}
		return fail(probeTransient, 0, slog.String("error", err.Error()))
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	resp.Body.Close()
	status := resp.StatusCode
	switch {
	case status >= 200 && status < 300:
		logger.Debug("kg: routing through the Knowledge Graph datasource")
		return base, probeOK, status
	case status >= 500 || isTransientStatus(status):
		return fail(probeTransient, status, slog.Int("status", status))
	default:
		return fail(probeRejected, status, slog.Int("status", status))
	}
}
