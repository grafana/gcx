package server

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/gorilla/websocket"
	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/httputils"
	"github.com/grafana/gcx/internal/logs"
	"github.com/grafana/gcx/internal/resources"
	"github.com/grafana/gcx/internal/server/handlers"
	"github.com/grafana/gcx/internal/server/livereload"
	"github.com/grafana/gcx/internal/version"
	"github.com/grafana/grafana-app-sdk/logging"
	"k8s.io/client-go/rest"
)

type Config struct {
	ListenAddr string
	Port       int
	NoColor    bool
}

type Server struct {
	config           Config
	context          *config.Context
	transport        http.RoundTripper
	proxyTarget      *url.URL
	resources        *resources.Resources
	resourceHandlers []handlers.ResourceHandler
	proxy            *httputil.ReverseProxy
	subpath          string
}

// New builds a Server. restCfg supplies the Grafana connection (Host and
// auth/TLS transport) — it must already be wired for OAuth token refresh via
// restCfg.WireTokenPersistence when the context uses OAuth, since Server
// reuses restCfg's transport chain (Basic, service-account bearer, or OAuth
// with refresh) for every proxied request instead of handling auth itself.
func New(config Config, context *config.Context, resources *resources.Resources, restCfg config.NamespacedRESTConfig) (*Server, error) {
	transport, err := rest.TransportFor(&restCfg.Config)
	if err != nil {
		return nil, fmt.Errorf("building grafana transport: %w", err)
	}

	// ProxyTarget owns the per-auth-mode meaning of the Grafana host/path, so
	// both proxy paths (the ReverseProxy below and the dashboard handler) assemble
	// outgoing URLs the same way regardless of direct vs OAuth proxy mode.
	proxyTarget, err := restCfg.ProxyTarget()
	if err != nil {
		return nil, err
	}

	return &Server{
		config:      config,
		context:     context,
		transport:   transport,
		proxyTarget: proxyTarget,
		resources:   resources,
		resourceHandlers: []handlers.ResourceHandler{
			handlers.NewDashboardProxy(proxyTarget, transport, resources),
			handlers.NewFoldersProxy(resources),
		},
	}, nil
}

func (s *Server) newReverseProxy() *httputil.ReverseProxy {
	return &httputil.ReverseProxy{
		Transport: s.transport,
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(s.proxyTarget)

			// Never forward a browser-supplied credential. The REST transport
			// skips adding the configured credential when the request already
			// carries an Authorization header, and mTLS intentionally sends none.
			r.Out.Header.Del("Authorization")
			r.Out.Header.Del("Origin")
			r.Out.Header.Set("User-Agent", version.UserAgent())
		},
	}
}

// makeOriginChecker returns a CheckOrigin function that allows only loopback
// origins and the configured listen address. All other origins are rejected to
// prevent cross-site WebSocket hijacking of the livereload endpoint.
// checkRequestOrigin runs first and is stricter, so it is the real gate.
func makeOriginChecker(listenAddr string) func(r *http.Request) bool {
	return func(r *http.Request) bool {
		origin := r.Header.Get("Origin")
		if origin == "" {
			return true
		}
		u, err := url.Parse(origin)
		if err != nil {
			return false
		}
		host := u.Hostname()
		switch host {
		case "localhost", "127.0.0.1", "::1":
			return true
		}
		// Honor an exact match against the configured listen address, but skip
		// wildcard binds: an attacker could otherwise pass `Origin: http://0.0.0.0`
		// (which historical/edge-case browser behavior routes to loopback) and be
		// whitelisted, defeating the cross-site WebSocket hijacking protection.
		switch listenAddr {
		case "", "0.0.0.0", "::":
			// wildcard binds: do not accept host == listenAddr
		default:
			if host == listenAddr {
				return true
			}
		}
		return false
	}
}

func checkRequestOrigin(listenAddr string, logger logging.Logger) func(http.Handler) http.Handler {
	listenAddr = strings.Trim(listenAddr, "[]")
	listenIP := net.ParseIP(listenAddr)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			host, _, err := net.SplitHostPort(r.Host)
			if err != nil {
				host = strings.Trim(r.Host, "[]")
			}
			ip := net.ParseIP(host)
			allowed := strings.EqualFold(host, "localhost") || (ip != nil && ip.IsLoopback())
			switch {
			case listenAddr == "" || (listenIP != nil && listenIP.IsUnspecified()):
				allowed = allowed || ip != nil
			case listenIP != nil:
				allowed = allowed || (ip != nil && listenIP.Equal(ip))
			default:
				allowed = allowed || strings.EqualFold(host, listenAddr)
			}
			if !allowed {
				logger.Warn("rejected request with untrusted host", "host", logValue(r.Host), "listen", listenAddr)
				http.Error(w, fmt.Sprintf("untrusted request host %q: open the preview through a loopback address or the host passed to --address", r.Host), http.StatusForbidden)
				return
			}
			// Browsers omit Origin on cross-site GETs, but send Sec-Fetch-Site.
			// A link to the preview page is let through so it opens, but only
			// without a query: the page loads proxied Grafana routes with the
			// configured credentials, so another site must not choose its
			// parameters. frame-ancestors stops other sites framing it.
			switch site := r.Header.Get("Sec-Fetch-Site"); site {
			case "cross-site", "same-site":
				if isPreviewNavigation(r) {
					break
				}
				logger.Warn("rejected cross-origin request", "path", logValue(r.URL.Path), "sec-fetch-site", logValue(site))
				http.Error(w, "cross-origin request blocked: open the preview URL directly", http.StatusForbidden)
				return
			}
			if origin := r.Header.Get("Origin"); origin != "" {
				scheme := "http"
				if r.TLS != nil {
					scheme = "https"
				}
				u, err := url.Parse(origin)
				if err != nil || u.User != nil || u.Scheme != scheme || !strings.EqualFold(u.Host, r.Host) || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
					logger.Warn("rejected cross-origin request", "path", logValue(r.URL.Path), "origin", logValue(origin))
					http.Error(w, "cross-origin request blocked: open the preview URL directly", http.StatusForbidden)
					return
				}
			}
			w.Header().Set("Content-Security-Policy", "frame-ancestors 'self'")
			next.ServeHTTP(w, r)
		})
	}
}

// logValue drops line breaks from request values before they are logged.
func logValue(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "\n", ""), "\r", "")
}

func isPreviewNavigation(r *http.Request) bool {
	return r.Method == http.MethodGet && r.URL.RawQuery == "" &&
		r.Header.Get("Sec-Fetch-Mode") == "navigate" &&
		r.Header.Get("Sec-Fetch-Dest") == "document" &&
		(r.URL.Path == "/" || strings.HasPrefix(r.URL.Path, "/gcx/"))
}

func (s *Server) Start(ctx context.Context) error {
	assetsFS, err := fs.Sub(embedFS, "embed/assets")
	if err != nil {
		return fmt.Errorf("could not create a sub-tree from the embedded assets FS: %w", err)
	}

	grafanaURL, err := url.Parse(s.context.Grafana.Server)
	if err != nil {
		return err
	}

	s.subpath = strings.TrimSuffix(grafanaURL.Path, "/")

	s.proxy = s.newReverseProxy()

	r := chi.NewRouter()
	r.Use(checkRequestOrigin(s.config.ListenAddr, logging.FromContext(ctx)))

	// Log HTTP requests/responses at debug level
	r.Use(middleware.RequestLogger(&middleware.DefaultLogFormatter{
		Logger:  logs.DecorateAtLevel(logging.FromContext(ctx), slog.LevelInfo),
		NoColor: s.config.NoColor,
	}))
	// Inject the logger in HTTP requests context
	r.Use(func(h http.Handler) http.Handler {
		fn := func(w http.ResponseWriter, r *http.Request) {
			r = r.WithContext(logging.Context(r.Context(), logging.FromContext(ctx))) //nolint:contextcheck // Keep request cancellation while using the server logger.
			h.ServeHTTP(w, r)
		}

		return http.HandlerFunc(fn)
	})

	s.applyStaticProxyConfig(r, s.staticProxyConfig())

	for _, handler := range s.resourceHandlers {
		logging.FromContext(ctx).Debug("registering proxy handler")

		for _, endpoint := range handler.Endpoints(s.proxy) {
			switch endpoint.Method {
			case http.MethodGet:
				r.Get(s.subpath+endpoint.URL, endpoint.Handler)
			case http.MethodPost:
				r.Post(s.subpath+endpoint.URL, endpoint.Handler)
			case http.MethodPut:
				r.Put(s.subpath+endpoint.URL, endpoint.Handler)
			default:
				return fmt.Errorf("unknown endpoint method %s", endpoint.Method)
			}
		}

		s.applyStaticProxyConfig(r, handler.StaticEndpoints())
	}

	// Livereload setup
	var upgrader = &websocket.Upgrader{
		ReadBufferSize:  1024,
		WriteBufferSize: 1024,
		CheckOrigin:     makeOriginChecker(s.config.ListenAddr),
	}

	livereload.Initialize()
	r.Get("/livereload", livereload.Handler(upgrader))

	s.resources.OnChange(func(resource *resources.Resource) {
		logging.FromContext(ctx).Debug("Resource changed in memory", slog.String("component", "livereload"), slog.String("resource", string(resource.Ref())))
		livereload.ReloadResource(resource)
	})

	r.Get("/", s.rootHandler)
	r.Get("/gcx/{group}/{version}/{kind}/{name}", s.iframeHandler)
	r.Handle("/gcx/assets/*", http.StripPrefix("/gcx/assets/", http.FileServer(http.FS(assetsFS))))

	httpServer := &http.Server{
		Addr:              fmt.Sprintf("%s:%d", s.config.ListenAddr, s.config.Port),
		Handler:           r,
		ReadHeaderTimeout: 30 * time.Second,
	}

	go func() {
		<-ctx.Done()
		if err := httpServer.Shutdown(context.WithoutCancel(ctx)); err != nil {
			logging.FromContext(ctx).Warn("server shutdown error", "err", err)
		}
	}()

	if err := httpServer.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func (s *Server) applyStaticProxyConfig(r chi.Router, config handlers.StaticProxyConfig) {
	for _, pattern := range config.ProxyGet {
		r.Get(s.subpath+pattern, s.proxy.ServeHTTP)
	}
	for _, pattern := range config.ProxyPost {
		r.Post(s.subpath+pattern, s.proxy.ServeHTTP)
	}
	for pattern, response := range config.MockGet {
		r.Get(s.subpath+pattern, s.mockHandler(response))
	}
	for pattern, response := range config.MockPost {
		r.Post(s.subpath+pattern, s.mockHandler(response))
	}
}

func (s *Server) staticProxyConfig() handlers.StaticProxyConfig {
	return handlers.StaticProxyConfig{
		ProxyGet: []string{
			"/public/*",
			"/avatar/*",
		},
		MockGet: map[string]string{
			"/api/login/ping":      `{"message":"Logged in"}`,
			"/api/ma/events":       "[]",
			"/api/live/publish":    "[]",
			"/api/live/list":       "[]",
			"/api/user/orgs":       "[]",
			"/api/search":          "[]",
			"/api/usage/*":         "[]",
			"/api/frontend/assets": "{}",
			"/api/org/preferences": "{}",
			"/api/org/users":       "[]",

			"/api/prometheus/grafana/api/v1/rules": `{
      "status": "success",
      "data": { "groups": [] }
    }`,
			"/api/folders": "[]",
			"/api/recording-rules/writer": `{
      "id": "cojWep7Vz",
      "data_source_uid": "grafanacloud-prom",
      "remote_write_path": "/api/prom/push"
    }`,

			"/apis/banners.grafana.app/v0alpha1/namespaces/{stack}/announcement-banners": `{
      "kind": "AnnouncementBannerList",
      "apiVersion": "banners.grafana.app/v0alpha1",
      "metadata": {"resourceVersion": "29"}
    }`,
		},
		MockPost: map[string]string{
			"/api/frontend-metrics": "[]",
			"/api/search-v2":        "[]",
			"/api/live/publish":     "{}",
			"/api/ma/events":        "null",
		},
	}
}

func (s *Server) rootHandler(w http.ResponseWriter, r *http.Request) {
	templateVars := map[string]any{
		"CurrentContext": s.context,
		"Resources":      s.resources,
	}

	templates = templates.Funcs(template.FuncMap{
		"kindHasProxy": func(kind string) bool {
			for _, handler := range s.resourceHandlers {
				if handler.ResourceType().Kind == kind && handler.ProxyURL("foo") != "" {
					return true
				}
			}
			return false
		},
	})

	err := renderTemplate(w, "proxy/index.html.tmpl", templateVars)
	if err != nil {
		httputils.Error(r, w, "Error while executing template", err, http.StatusInternalServerError)
		return
	}
}

func (s *Server) mockHandler(response string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		httputils.Write(r, w, []byte(response))
	}
}

func (s *Server) iframeHandler(w http.ResponseWriter, r *http.Request) {
	group := chi.URLParam(r, "group")
	version := chi.URLParam(r, "version")
	kind := chi.URLParam(r, "kind")
	name := chi.URLParam(r, "name")

	var handler handlers.ResourceHandler
	for _, candidate := range s.resourceHandlers {
		candidateResourceType := candidate.ResourceType()
		groupVersion := candidateResourceType.GroupVersion

		if candidateResourceType.Kind == kind &&
			groupVersion.Group == group &&
			(groupVersion.Version == version || groupVersion.Version == "") {
			handler = candidate
			break
		}
	}

	msg := fmt.Sprintf("Could not find handler for group=%s, version=%s, kind=%s", group, version, kind)
	if handler == nil {
		httputils.Error(r, w, msg, errors.New(msg), http.StatusInternalServerError)
		return
	}

	iframeURL := s.subpath + handler.ProxyURL(name)

	// Sync URL params for dashboard variables down to the iframe URL
	if r.URL.RawQuery != "" {
		iframeURL += "?" + r.URL.RawQuery
	}

	templateVars := map[string]any{
		"IframeURL":      iframeURL,
		"CurrentContext": s.context,
		"Port":           s.config.Port,
	}

	if err := renderTemplate(w, "proxy/iframe.html.tmpl", templateVars); err != nil {
		httputils.Error(r, w, "Error while executing template", err, http.StatusInternalServerError)
		return
	}
}
