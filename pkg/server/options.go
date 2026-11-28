package server

import (
	"io/fs"
	"net/http"
	"time"

	"github.com/labstack/echo/v5"
	echoMw "github.com/labstack/echo/v5/middleware"
)

// Option configures a Server.
type Option func(*Server)

// GzipConfig configures gzip response compression.
type GzipConfig struct {
	// Enabled enables or disables gzip response compression.
	Enabled bool

	// Level is the gzip compression level. Zero uses Echo's default.
	Level int

	// MinLength is the minimum response size before compression is applied.
	MinLength int

	// Skipper skips gzip for matching requests. Upgrade requests
	// (websockets) are always skipped.
	Skipper echoMw.Skipper
}

// WithHost sets the bind address.
func WithHost(host string) Option {
	return func(s *Server) { s.host = host }
}

// WithPort sets the listen port. Must be between 1 and 65535.
func WithPort(port int) Option {
	return func(s *Server) { s.port = port }
}

// WithDevMode enables or disables development mode.
// In dev mode, security headers middleware is skipped.
func WithDevMode(dev bool) Option {
	return func(s *Server) { s.devMode = dev }
}

// WithNoIndex adds "X-Robots-Tag: noindex, nofollow" to every response, so
// search engines don't index staging or preview deploys. Header-based, so it
// covers HTML, images, PDFs and static files. Default: off.
func WithNoIndex(on bool) Option {
	return func(s *Server) { s.noIndex = on }
}

// WithGzipConfig configures gzip response compression.
// Default: Gzip enabled with Echo defaults.
func WithGzipConfig(cfg GzipConfig) Option {
	return func(s *Server) { s.gzipConfig = cfg }
}

// WithMiddleware appends global middleware to the server.
func WithMiddleware(mw ...echo.MiddlewareFunc) Option {
	return func(s *Server) { s.userMiddleware = append(s.userMiddleware, mw...) }
}

// WithStaticDir serves static files from the given filesystem path at /static.
func WithStaticDir(path string) Option {
	return func(s *Server) { s.staticDir = path }
}

// WithStaticDistDir sets a dist directory that takes priority over the static
// directory when serving files at /static. Files are looked up in distDir first;
// if not found, the request falls back to the regular static directory.
func WithStaticDistDir(path string) Option {
	return func(s *Server) { s.staticDistDir = path }
}

// WithEmbeddedStatic serves static files from an embed.FS at the given path prefix.
// The pathPrefix must not be empty.
func WithEmbeddedStatic(fsys fs.FS, pathPrefix string) Option {
	return func(s *Server) {
		s.embeddedFS = fsys
		s.embeddedPrefix = pathPrefix
	}
}

// WithErrorHandler sets a custom Echo error handler.
func WithErrorHandler(h echo.HTTPErrorHandler) Option {
	return func(s *Server) { s.errorHandler = h }
}

// WithHTTPServer customises the underlying *http.Server before it starts, for
// example to set ReadTimeout or TLSConfig. hamr defaults to ReadHeaderTimeout
// 10s and IdleTimeout 120s; Handler is set by hamr, do not replace it.
func WithHTTPServer(fn func(*http.Server)) Option {
	return func(s *Server) { s.httpServerFn = fn }
}

// WithTimeout sets the request context timeout (default 30s). Must be positive.
// Requests with Accept: text/event-stream and websocket upgrades are exempt so
// long-lived streams are not cut off.
func WithTimeout(d time.Duration) Option {
	return func(s *Server) { s.timeout = d }
}

// WithMaxBodySize sets the maximum request body size in Echo BodyLimit format
// (e.g. "2M", "500K"). Validated at construction time.
func WithMaxBodySize(size string) Option {
	return func(s *Server) { s.maxBodySize = size }
}

// WithShutdownTimeout sets the graceful shutdown timeout (default 10s). Must be positive.
func WithShutdownTimeout(d time.Duration) Option {
	return func(s *Server) { s.shutdownTimeout = d }
}

// WithGeneratedDir sets the directory for pre-rendered static pages.
// Routes registered via StaticPage serve files from this directory
// when available, falling back to the handler otherwise.
func WithGeneratedDir(dir string) Option {
	return func(s *Server) { s.generatedDir = dir }
}

// WithTrustedProxies configures which upstream proxy CIDRs are trusted to set
// the X-Forwarded-For header, controlling how c.RealIP() (and therefore the
// default rate-limit key) derives the client IP.
//
//   - Default (this option unset / no CIDRs): the client IP is the direct TCP
//     peer; X-Forwarded-For / X-Real-IP are IGNORED. This is the safe default —
//     a client cannot spoof its IP to evade rate limiting.
//   - With one or more CIDRs: X-Forwarded-For is honored, but ONLY the configured
//     ranges are trusted (loopback/link-local/private auto-trust is disabled), so
//     the left-most untrusted hop is used as the client IP.
//
// Set this to your load balancer / reverse-proxy ranges when running behind one.
//
// The entry "cloudflare" expands to CloudflareCIDRs and makes Start refresh
// that list from Cloudflare every 24h (a failed or implausible fetch keeps the
// current list). Combine it with your own proxy's CIDR when stacking proxies.
// For a static list with no outbound fetch, pass CloudflareCIDRs instead.
// Empty or blank entries are ignored; non-empty entries must be valid CIDRs or
// New returns an error.
//
// The entry "railway" is for apps on Railway. Railway's proxy connects from
// 100.64.0.0/10 and rewrites X-Forwarded-For to "<visitor>, <unpublished edge
// address>", so no CIDR list can recover the visitor from it. With "railway":
//   - X-Forwarded-Proto from 100.64.0.0/10 peers is honoured for c.Scheme().
//     Like any non-empty trusted list, "railway" replaces the loopback/private
//     default: the scheme is then trusted only from 100.64.0.0/10 plus
//     whatever else is listed, so e.g. a local nginx must be listed too.
//   - If the direct peer is in 100.64.0.0/10, the client IP is the X-Real-IP
//     header (Railway sets it to the visitor and overwrites client-sent values);
//     a missing, unparseable or repeated (several values) X-Real-IP yields the
//     peer address, and IPv6 zones are stripped. Peers outside
//     that range are handled exactly as without the keyword (X-Forwarded-For
//     only from the configured CIDRs), so their headers are never trusted.
//   - With "railway,cloudflare" together: if X-Real-IP is itself a Cloudflare
//     address (the request provably came through Cloudflare) and a valid
//     CF-Connecting-IP is present, that is the client IP; if it is missing or
//     not an IP, the result is the (Cloudflare) X-Real-IP address. This follows the
//     refreshed Cloudflare list. Passing CloudflareCIDRs as a static list does
//     NOT enable this; only the keyword does.
//
// Keywords are case-insensitive and can be mixed with CIDRs.
func WithTrustedProxies(cidrs ...string) Option {
	return func(s *Server) { s.trustedProxies = append(s.trustedProxies, cidrs...) }
}
