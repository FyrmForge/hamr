// Package server wraps Echo v5 with functional options, production-safe
// defaults, and graceful shutdown.
package server

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/FyrmForge/hamr/pkg/logging"
	"github.com/FyrmForge/hamr/pkg/middleware"
	"github.com/labstack/echo/v5"
	echoMw "github.com/labstack/echo/v5/middleware"
	"github.com/labstack/gommon/bytes"
)

// Server wraps an Echo instance with lifecycle management.
type Server struct {
	echo *echo.Echo
	srv  *http.Server

	host            string
	port            int
	devMode         bool
	noIndex         bool
	gzipConfig      GzipConfig
	timeout         time.Duration
	maxBodySize     string
	shutdownTimeout time.Duration

	trustedProxies  []string // CIDRs only; the cloudflare/railway keywords are stripped in New
	cloudflare      bool
	railway         bool
	ipExtractor     atomic.Pointer[echo.IPExtractor]
	schemeExtractor atomic.Pointer[echo.SchemeExtractor]

	originSecret   OriginSecretConfig
	userMiddleware []echo.MiddlewareFunc
	errorHandler   echo.HTTPErrorHandler
	httpServerFn   func(*http.Server)
	staticDir      string
	staticDistDir  string
	embeddedFS     fs.FS
	embeddedPrefix string
	generatedDir   string
	staticPages    []staticRoute
}

// New creates a Server with sensible defaults, applies options, and configures
// production middleware. It returns an error if any option value is invalid.
func New(opts ...Option) (*Server, error) {
	s := &Server{
		host:            "",
		port:            8080,
		gzipConfig:      GzipConfig{Enabled: true},
		timeout:         30 * time.Second,
		maxBodySize:     "2M",
		shutdownTimeout: 10 * time.Second,
	}

	for _, o := range opts {
		o(s)
	}

	// Validate configuration.
	if s.port < 1 || s.port > 65535 {
		return nil, fmt.Errorf("server: invalid port %d: must be between 1 and 65535", s.port)
	}
	if s.timeout <= 0 {
		return nil, fmt.Errorf("server: timeout must be positive, got %v", s.timeout)
	}
	if s.shutdownTimeout <= 0 {
		return nil, fmt.Errorf("server: shutdown timeout must be positive, got %v", s.shutdownTimeout)
	}
	maxBodyBytes, err := bytes.Parse(s.maxBodySize)
	if err != nil {
		return nil, fmt.Errorf("server: invalid max body size %q: %w", s.maxBodySize, err)
	}
	if s.embeddedFS != nil && s.embeddedPrefix == "" {
		return nil, fmt.Errorf("server: embedded static path prefix must not be empty")
	}
	if s.staticDistDir != "" && s.staticDir == "" {
		return nil, fmt.Errorf("server: WithStaticDistDir requires WithStaticDir")
	}

	s.trustedProxies, s.cloudflare, s.railway = stripProxyKeywords(s.trustedProxies)
	var cfCIDRs []string
	if s.cloudflare {
		cfCIDRs = CloudflareCIDRs
	}
	if err := s.installExtractors(cfCIDRs); err != nil {
		return nil, err
	}

	// Echo's router answers HEAD from the GET route (an explicit HEAD route
	// still wins), so curl -I, uptime monitors and link checkers work. The
	// handler runs once with Method HEAD and the body is discarded.
	// AllowOverwritingRoute keeps echo's default of re-registering a route.
	e := echo.NewWithConfig(echo.Config{
		Logger: slog.Default(),
		Router: headStatusRouter{echo.NewRouter(echo.RouterConfig{AllowOverwritingRoute: true, AutoHandleHEAD: true})},
		// Controls how c.RealIP() derives the client IP, which is the default
		// rate-limit key. Without trusted proxies this ignores X-Forwarded-For,
		// closing the spoof-a-header-to-get-a-fresh-bucket bypass. Read through a
		// pointer so the Cloudflare refresh can swap it while serving.
		IPExtractor: func(r *http.Request) string { return (*s.ipExtractor.Load())(r) },
		// Same trust set for c.Scheme(): X-Forwarded-Proto is honoured only from the
		// configured proxies (echo's default trusts any private/loopback peer).
		SchemeExtractor: func(r *http.Request) string { return (*s.schemeExtractor.Load())(r) },
	})

	// Origin lock runs first so nothing (routing, static files, other Pre
	// middleware) answers a request that skipped the CDN/proxy.
	if s.originSecret.Secret != "" {
		e.Pre(originLock(s.originSecret))
		slog.Default().Info("server: origin lock enabled",
			"header", originHeader(s.originSecret), "exempt_paths", s.originSecret.ExemptPaths)
	}

	// X-Robots-Tag goes in Pre so responses written by Pre middleware
	// (redirects, locale handling) and 404s carry it too.
	if s.noIndex {
		e.Pre(func(next echo.HandlerFunc) echo.HandlerFunc {
			return func(c *echo.Context) error {
				c.Response().Header().Set("X-Robots-Tag", "noindex, nofollow")
				return next(c)
			}
		})
	}

	// Production defaults — applied in order.
	// echo v5 Recover turns a panic into an echo PanicStackError; log it and
	// hand the plain panic error on so the stack never reaches error pages.
	e.Use(func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c *echo.Context) error {
			err := next(c)
			if pse, ok := errors.AsType[*echoMw.PanicStackError](err); ok {
				logging.FromContext(c.Request().Context()).Error("panic recovered",
					"error", pse.Err.Error(),
					"stack", string(pse.Stack),
				)
				return pse.Err
			}
			return err
		}
	})
	e.Use(echoMw.Recover())
	e.Use(echoMw.BodyLimit(maxBodyBytes))
	// Long-lived streams (SSE, websockets) are exempt: the timeout would cancel
	// their request context mid-stream.
	e.Use(echoMw.ContextTimeoutWithConfig(echoMw.ContextTimeoutConfig{
		Timeout: s.timeout,
		Skipper: isLongLived,
	}))
	// Dev mode disables caching entirely: static URLs aren't fingerprinted
	// in dev, so a cached stylesheet would survive rebuilds for its whole
	// max-age and serve day-old styles.
	e.Use(middleware.CacheControl(s.devMode))
	if s.gzipConfig.Enabled {
		userSkip := s.gzipConfig.Skipper
		e.Use(echoMw.GzipWithConfig(echoMw.GzipConfig{
			// Never wrap protocol upgrades: the gzip writer holds the 101
			// status back across Hijack, so websockets never open.
			Skipper: func(c *echo.Context) bool {
				return c.Request().Header.Get("Upgrade") != "" ||
					(userSkip != nil && userSkip(c))
			},
			Level:     s.gzipConfig.Level,
			MinLength: s.gzipConfig.MinLength,
		}))
	}
	// Inside gzip, which defers WriteHeader: record the real status so
	// Audit, ErrorPages and request logging see what the client gets.
	e.Use(middleware.RecordResponseStatus())
	if !s.devMode {
		e.Use(middleware.Secure())
	}

	// User-supplied middleware.
	for _, mw := range s.userMiddleware {
		e.Use(mw)
	}

	// Custom error handler.
	if s.errorHandler != nil {
		e.HTTPErrorHandler = s.errorHandler
	}

	// Static file serving.
	if s.staticDir != "" {
		if s.staticDistDir != "" {
			e.StaticFS("/static", newLayeredFS(
				os.DirFS(s.staticDistDir),
				os.DirFS(s.staticDir),
			))
		} else {
			e.Static("/static", s.staticDir)
		}
	}
	if s.embeddedFS != nil {
		e.StaticFS(s.embeddedPrefix, s.embeddedFS)
	}

	s.echo = e
	// Read/WriteTimeout stay unset on purpose: SSE, websockets and long
	// uploads need open-ended connections. Customise via WithHTTPServer.
	s.srv = &http.Server{
		Handler:           e,
		ErrorLog:          slog.NewLogLogger(slog.Default().Handler(), slog.LevelError),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	if s.httpServerFn != nil {
		s.httpServerFn(s.srv)
	}
	return s, nil
}

// isLongLived reports whether the request is an SSE stream or a websocket
// upgrade, which must outlive the request timeout.
func isLongLived(c *echo.Context) bool {
	h := c.Request().Header
	return strings.Contains(strings.ToLower(h.Get("Accept")), "text/event-stream") ||
		(strings.EqualFold(h.Get("Upgrade"), "websocket") &&
			strings.Contains(strings.ToLower(h.Get("Connection")), "upgrade"))
}

// headStatusRouter puts a status recorder just inside echo's HEAD wrapper.
// With AutoHandleHEAD echo wraps each GET route (group and route middleware
// included) in a writer that buffers WriteHeader until the handler returns, so
// the global recorder never sees the status that group- and route-level
// middleware need. The inner recorder is registered as the outermost
// route-level middleware, so it sits inside that wrapper.
type headStatusRouter struct{ echo.Router }

func (r headStatusRouter) Add(route echo.Route) (echo.RouteInfo, error) {
	if route.Method == http.MethodGet {
		route.Middlewares = append([]echo.MiddlewareFunc{middleware.RecordResponseStatus()}, route.Middlewares...)
	}
	return r.Router.Add(route)
}

// stripProxyKeywords removes the "cloudflare" and "railway" keywords
// (case-insensitive, whitespace-trimmed) from cidrs and reports which were
// present.
func stripProxyKeywords(cidrs []string) (out []string, cloudflare, railway bool) {
	for _, c := range cidrs {
		switch strings.ToLower(strings.TrimSpace(c)) {
		case cloudflareKeyword:
			cloudflare = true
		case railwayKeyword:
			railway = true
		default:
			out = append(out, c)
		}
	}
	return out, cloudflare, railway
}

// buildIPExtractor returns the echo.IPExtractor implied by the configured
// trusted-proxy CIDRs. With none, X-Forwarded-For/X-Real-IP are ignored and
// the direct TCP peer is used (spoof-proof default). With CIDRs, only those
// ranges are trusted for X-Forwarded-For — auto-trust of loopback/link-local/
// private ranges is disabled so the trust set is exactly what was configured.
func buildIPExtractor(cidrs []string) (echo.IPExtractor, error) {
	opts, err := trustOptions(cidrs)
	if err != nil {
		return nil, err
	}
	if len(opts) == 3 {
		return echo.ExtractIPDirect(), nil
	}
	return echo.ExtractIPFromXFFHeader(opts...), nil
}

// buildSchemeExtractor is the c.Scheme() counterpart of buildIPExtractor. With
// no trusted proxies it keeps echo's default (X-Forwarded-Proto trusted only
// from loopback/link-local/private/unix peers) so apps behind a private-range
// proxy work without TRUSTED_PROXIES. Railway's proxy connects from
// 100.64.0.0/10 (CGNAT), which is not a private range, so on Railway
// c.Scheme() needs the "railway" keyword (or that range) to report https.
// With CIDRs, exactly that list is trusted. Unlike the client IP, a spoofed
// scheme can only mis-set a cookie Secure flag.
func buildSchemeExtractor(cidrs []string) (echo.SchemeExtractor, error) {
	opts, err := trustOptions(cidrs)
	if err != nil {
		return nil, err
	}
	if len(opts) == 3 {
		return echo.ExtractSchemeFromHeaders(), nil
	}
	return echo.ExtractSchemeFromHeaders(opts...), nil
}

// trustOptions returns the three auto-trust disablers plus one TrustIPRange per
// CIDR, so the trust set is exactly what was configured. len == 3 means no CIDRs.
func trustOptions(cidrs []string) ([]echo.TrustOption, error) {
	opts := []echo.TrustOption{
		echo.TrustLoopback(false),
		echo.TrustLinkLocal(false),
		echo.TrustPrivateNet(false),
	}
	for _, raw := range cidrs {
		cidr := strings.TrimSpace(raw)
		if cidr == "" {
			continue
		}
		_, ipNet, err := net.ParseCIDR(cidr)
		if err != nil {
			return nil, fmt.Errorf("server: invalid trusted proxy CIDR %q: %w", cidr, err)
		}
		opts = append(opts, echo.TrustIPRange(ipNet))
	}
	return opts, nil
}

// Echo returns the underlying Echo instance for direct access.
func (s *Server) Echo() *echo.Echo { return s.echo }

// Addr returns the listen address as host:port.
func (s *Server) Addr() string {
	return fmt.Sprintf("%s:%d", s.host, s.port)
}

// GET registers a GET route.
func (s *Server) GET(path string, h echo.HandlerFunc, m ...echo.MiddlewareFunc) echo.RouteInfo {
	return s.echo.GET(path, h, m...)
}

// POST registers a POST route.
func (s *Server) POST(path string, h echo.HandlerFunc, m ...echo.MiddlewareFunc) echo.RouteInfo {
	return s.echo.POST(path, h, m...)
}

// PUT registers a PUT route.
func (s *Server) PUT(path string, h echo.HandlerFunc, m ...echo.MiddlewareFunc) echo.RouteInfo {
	return s.echo.PUT(path, h, m...)
}

// DELETE registers a DELETE route.
func (s *Server) DELETE(path string, h echo.HandlerFunc, m ...echo.MiddlewareFunc) echo.RouteInfo {
	return s.echo.DELETE(path, h, m...)
}

// PATCH registers a PATCH route.
func (s *Server) PATCH(path string, h echo.HandlerFunc, m ...echo.MiddlewareFunc) echo.RouteInfo {
	return s.echo.PATCH(path, h, m...)
}

// Group creates a route group with the given prefix and optional middleware.
func (s *Server) Group(prefix string, m ...echo.MiddlewareFunc) *echo.Group {
	return s.echo.Group(prefix, m...)
}

// Start begins listening and blocks until SIGINT/SIGTERM or a listener error.
// It performs graceful shutdown when a signal is received.
func (s *Server) Start() error {
	addr := s.Addr()

	// Pre-bind the listener before starting the server.
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("server: listen %s: %w", addr, err)
	}

	if s.cloudflare {
		refreshCtx, stopRefresh := context.WithCancel(context.Background())
		defer stopRefresh()
		go s.refreshCloudflare(refreshCtx)
	}

	errCh := make(chan error, 1)
	go func() {
		if err := s.srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	// Wait for signal or listener error.
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(quit)

	select {
	case err := <-errCh:
		if err != nil {
			return fmt.Errorf("server: listener: %w", err)
		}
	case <-quit:
	}

	ctx, cancel := context.WithTimeout(context.Background(), s.shutdownTimeout)
	defer cancel()

	if err := s.Shutdown(ctx); err != nil {
		// Drain any listener error that arrived during shutdown.
		if listenErr := <-errCh; listenErr != nil {
			slog.Default().Error("server: listener error during shutdown", "error", listenErr)
		}
		return err
	}

	// Drain any listener error that arrived during shutdown.
	if listenErr := <-errCh; listenErr != nil {
		return fmt.Errorf("server: listener: %w", listenErr)
	}
	return nil
}

// Shutdown shuts down the HTTP server gracefully.
func (s *Server) Shutdown(ctx context.Context) error {
	return s.srv.Shutdown(ctx)
}
