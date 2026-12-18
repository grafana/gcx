package kg

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/grafana/gcx/internal/config"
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

// probePath is the datasource resource the client reads to confirm the
// datasource forwards app traffic. Plugin versions before v1.19.0 list the
// datasource but answer 404 on every forwarded path.
const probePath = "api-server/v1/stack/status"

// defaultProbeTimeout bounds one routing attempt: the datasource lookup and
// its probes. They run without retries: a datasource that fails them is
// skipped, not waited for.
const defaultProbeTimeout = 3 * time.Second

// maxRoutingAttempts is how many routing attempts may end in a transient
// failure (a 5xx, timeout or transport error) before the client settles on
// the app plugin proxy.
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
// plugin proxy.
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
		c.router.discover = func(ctx context.Context) string {
			// The configured UID was already tried; the context still
			// supplies the stack slug for the canonical datasource name.
			resolved, err := dsquery.ResolveDatasource(ctx, "", currentContext(ctx), c.cfg, datasourceKind)
			if err != nil {
				logging.FromContext(ctx).Debug("kg: no Knowledge Graph datasource discovered", slog.String("error", err.Error()))
				return ""
			}
			return resolved.UID
		}
	}, nil
}

// router decides, once per client, whether app proxy traffic goes through the
// Knowledge Graph datasource or the Asserts app plugin proxy.
type router struct {
	// configured returns the configured datasource UID, or "". discover
	// returns a discovered one, or "". Both nil means the client never
	// routes through a datasource.
	configured func(ctx context.Context) string
	discover   func(ctx context.Context) string

	probeTimeout time.Duration

	mu       sync.Mutex
	done     bool
	failures int
	// dsBase is "/api/datasources/uid/<uid>/resources/", or empty when
	// traffic stays on the app plugin proxy.
	dsBase string
}

// probeResult is the outcome of probing one datasource.
type probeResult int

const (
	probeOK        probeResult = iota // 2xx: the datasource serves app traffic.
	probeRejected                     // 4xx: it does not, and will not on retry.
	probeTransient                    // 5xx, timeout or transport error.
)

// URL returns the absolute URL for an app plugin proxy path. When the client
// routes through a Knowledge Graph datasource that passed its probe, a path
// under the proxy's asserts/ subtree is rewritten to the datasource's resource
// endpoint, the same rewrite the Asserts app UI applies:
//
//	/api/plugins/grafana-asserts-app/resources/asserts/api-server/v1/search
//	→ /api/datasources/uid/<uid>/resources/api-server/v1/search
//
// Every other path, and every path when no datasource is usable, is used
// unchanged.
func (c *Client) URL(ctx context.Context, path string) string {
	return c.host + c.route(ctx, path)
}

func (c *Client) route(ctx context.Context, path string) string {
	rest, ok := strings.CutPrefix(path, appProxyPrefix)
	if !ok || (c.router.configured == nil && c.router.discover == nil) {
		return path
	}
	base := c.datasourceBase(ctx)
	if base == "" {
		return path
	}
	return base + rest
}

// datasourceBase finds a usable datasource on first use and keeps the answer
// for the client's lifetime. Two outcomes are not kept, so a later request
// tries again: the caller's context ending during the attempt, and a
// transient failure before maxRoutingAttempts is reached.
func (c *Client) datasourceBase(ctx context.Context) string {
	c.router.mu.Lock()
	defer c.router.mu.Unlock()
	if c.router.done {
		return c.router.dsBase
	}
	timeout := c.router.probeTimeout
	if timeout <= 0 {
		timeout = defaultProbeTimeout
	}
	attemptCtx, cancel := context.WithTimeout(retry.WithoutRetries(ctx), timeout)
	defer cancel()
	base, result := c.findDatasource(attemptCtx)
	if ctx.Err() != nil {
		return ""
	}
	if result == probeTransient {
		c.router.failures++
		if c.router.failures < maxRoutingAttempts {
			return ""
		}
	}
	c.router.done, c.router.dsBase = true, base
	return base
}

// findDatasource probes the candidates in WithRouting's order and returns the
// first one that answers. The result is probeTransient when any candidate
// failed transiently and none answered.
func (c *Client) findDatasource(ctx context.Context) (string, probeResult) {
	if c.router.configured != nil {
		if uid := c.router.configured(ctx); uid != "" {
			return c.probeDatasource(ctx, uid)
		}
	}
	if c.router.discover == nil {
		return "", probeRejected
	}
	base, result := c.probeDatasource(ctx, ProvisionedDatasourceUID)
	if result == probeOK {
		return base, result
	}
	uid := c.router.discover(ctx)
	if uid == "" || uid == ProvisionedDatasourceUID {
		return "", result
	}
	base, discovered := c.probeDatasource(ctx, uid)
	if discovered != probeOK && result == probeTransient {
		return "", probeTransient
	}
	return base, discovered
}

// probeDatasource returns the datasource resource base when the datasource
// answers the probe with a 2xx status.
func (c *Client) probeDatasource(ctx context.Context, uid string) (string, probeResult) {
	base := "/api/datasources/uid/" + url.PathEscape(uid) + "/resources/"
	logger := logging.FromContext(ctx).With(slog.String("datasource_uid", uid))
	fail := func(result probeResult, reason slog.Attr) (string, probeResult) {
		logger.Debug("kg: Knowledge Graph datasource probe failed", reason)
		return "", result
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.host+base+probePath, nil)
	if err != nil {
		return fail(probeRejected, slog.String("error", err.Error()))
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return "", probeTransient
		}
		return fail(probeTransient, slog.String("error", err.Error()))
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	resp.Body.Close()
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		logger.Debug("kg: routing through the Knowledge Graph datasource")
		return base, probeOK
	case resp.StatusCode >= 500:
		return fail(probeTransient, slog.Int("status", resp.StatusCode))
	default:
		return fail(probeRejected, slog.Int("status", resp.StatusCode))
	}
}
