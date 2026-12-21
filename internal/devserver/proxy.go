package devserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
)

//go:embed reload.js
var reloadJS []byte

//go:embed logo.png
var logoPNG []byte

// clientJSPath serves reload.js as a file so apps with a strict CSP
// (script-src 'self') still run it; inlining would be blocked.
const clientJSPath = "/__hamr/client.js"

var reloadScript = []byte("\n<script src=\"" + clientJSPath + "\"></script>\n")

var reloadJSETag = func() string {
	sum := sha256.Sum256(reloadJS)
	return `"` + hex.EncodeToString(sum[:8]) + `"`
}()

// NewProxyHandler creates an HTTP handler that reverse-proxies to the target
// address, optionally injecting the live reload script into HTML responses.
// The SSE broker handler is mounted at /__hamr/reload.
// If errorState is non-nil, HTML requests are intercepted with an error page
// when there are active build errors.
// If mailMock is non-nil, the mail inbox UI and ingest endpoint are mounted
// under /__hamr/mail. If smsMock is non-nil, the SMS equivalents are mounted
// under /__hamr/sms.
// If console is non-nil, the browser console transport is mounted as a
// WebSocket at /__hamr/console; the injected reload script connects to it
// and pipes window.console.* + uncaught errors back into the dev TUI/log.
func NewProxyHandler(target string, broker *SSEBroker, errorState *ErrorState, logBuf *LogBuffer, actions *DevActions, mailMock *MailMock, smsMock *SMSMock, stripeMock *StripeMock, console *ConsoleSink, gateway *mcpGateway, requestLog *RequestLog, appActions *AppActions, injectReload bool) http.Handler {
	return newProxyHandler(target, proxyOpts{headerTimeout: 2 * time.Second}, broker, errorState, logBuf, actions, mailMock, smsMock, stripeMock, console, gateway, requestLog, appActions, injectReload)
}

// loopbackOnlyHamr refuses /__hamr/* requests whose Host is a DNS name other
// than localhost/*.localhost. Under DNS rebinding a hostile site's own domain
// resolves to this server, so Origin and Host match and checkSameOrigin passes;
// only the Host name betrays it. IP-literal hosts (127.0.0.1, ::1, LAN IPs)
// cannot be rebound and pass. Wrap only the local hamr dev listener: the tunnel
// (public Host) and the front door (public domain) must not use it.
func loopbackOnlyHamr(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/__hamr/") && !localDevHost(r.Host) {
			http.Error(w, "hamr dev tools are only served on localhost", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func localDevHost(hostport string) bool {
	h := hostport
	if sh, _, err := net.SplitHostPort(hostport); err == nil {
		h = sh
	}
	h = strings.ToLower(strings.Trim(h, "[]"))
	if _, err := netip.ParseAddr(h); err == nil {
		return true
	}
	return h == "localhost" || strings.HasSuffix(h, ".localhost")
}

// proxyOpts tunes newProxyHandler for callers other than the dev loop.
type proxyOpts struct {
	// headerTimeout bounds the wait for upstream response headers.
	headerTimeout time.Duration
	// extraRoutes, if set, registers more routes on the handler's mux.
	extraRoutes func(*http.ServeMux)
	// forwardedProto, if set, overrides X-Forwarded-Proto. Behind a platform
	// edge that terminates TLS (Railway, Fly) hamr itself sees plain http, so
	// without this the app would think every request is insecure.
	forwardedProto string
	// keepForwardedFor keeps the incoming X-Forwarded-For chain (set by that
	// edge) and appends to it, instead of starting a new one at the edge's IP.
	keepForwardedFor bool
}

func newProxyHandler(target string, opts proxyOpts, broker *SSEBroker, errorState *ErrorState, logBuf *LogBuffer, actions *DevActions, mailMock *MailMock, smsMock *SMSMock, stripeMock *StripeMock, console *ConsoleSink, gateway *mcpGateway, requestLog *RequestLog, appActions *AppActions, injectReload bool) http.Handler {
	targetURL := &url.URL{
		Scheme: "http",
		Host:   normalizeHost(target),
	}

	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(targetURL)
			// Keep the browser's Host header; SetURL would replace it with the target's.
			pr.Out.Host = pr.In.Host
			if opts.keepForwardedFor {
				if xff := pr.In.Header.Values("X-Forwarded-For"); len(xff) > 0 {
					pr.Out.Header["X-Forwarded-For"] = xff
				}
			}
			pr.SetXForwarded()
			if opts.forwardedProto != "" {
				pr.Out.Header.Set("X-Forwarded-Proto", opts.forwardedProto)
			}
			if injectReload {
				// Force identity responses so HTML injection can safely mutate bytes.
				pr.Out.Header.Del("Accept-Encoding")
			}
		},
	}
	dialer := &net.Dialer{Timeout: 2 * time.Second, KeepAlive: 30 * time.Second}
	proxy.Transport = &http.Transport{
		// Disable compression so upstream sends uncompressed HTML,
		// making body injection straightforward.
		DisableCompression: true,
		// Short timeouts so a half-up backend (port open, not serving) fails
		// fast into ErrorHandler instead of stalling browser requests.
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return dialer.DialContext(ctx, network, addr)
		},
		ResponseHeaderTimeout: opts.headerTimeout,
		IdleConnTimeout:       30 * time.Second,
		MaxIdleConns:          100,
	}

	if injectReload {
		proxy.ModifyResponse = injectReloadScript
	}
	// Flush immediately so streaming responses (SSE, chunked HTMX) aren't
	// buffered end-to-end by the proxy.
	proxy.FlushInterval = -1

	// Handle transport errors (backend down / connection refused).
	waitingPage := renderWaitingPage(target)
	proxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		if acceptsHTML(r) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("X-Hamr-Waiting", "1")
			w.WriteHeader(http.StatusBadGateway)
			w.Write(waitingPage) //nolint:errcheck
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Hamr-Waiting", "1")
		w.WriteHeader(http.StatusBadGateway)
		w.Write([]byte(`{"error":"backend unavailable"}`)) //nolint:errcheck
	}

	var rootHandler http.Handler = proxy
	if errorState != nil {
		rootHandler = &errorInterceptor{errorState: errorState, next: proxy}
	}

	mux := http.NewServeMux()
	mux.Handle("/__hamr/reload", broker.Handler())
	mux.HandleFunc("GET "+clientJSPath, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("ETag", reloadJSETag)
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(reloadJS))
	})
	mux.HandleFunc("/__hamr/logo.png", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "public, max-age=86400")
		w.Write(logoPNG) //nolint:errcheck
	})
	if actions != nil {
		actions.RegisterRoutes(mux)
	}
	if mailMock != nil {
		mailMock.RegisterRoutes(mux)
	}
	if smsMock != nil {
		smsMock.RegisterRoutes(mux)
	}
	if stripeMock != nil {
		stripeMock.RegisterRoutes(mux)
	}
	if logBuf != nil {
		mux.HandleFunc("/__hamr/logs", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(logBuf.Lines()) //nolint:errcheck
		})
	}
	if console != nil {
		mux.Handle("/__hamr/console", console.Handler())
	}
	if gateway != nil {
		gateway.RegisterRoutes(mux)
	}
	appActions.RegisterRoutes(mux)
	if opts.extraRoutes != nil {
		opts.extraRoutes(mux)
	}
	mux.Handle("/", rootHandler)

	// Record every served request (incl. /__hamr/*, static, SSE/WS) for the
	// MCP http.read tool. Wraps the whole mux so nothing is missed; recording
	// no-ops until the gateway is enabled.
	if requestLog != nil {
		return recordRequests(mux, requestLog, gateway)
	}
	return mux
}

// errorInterceptor serves a build error page for HTML requests when there are
// active build errors. Non-HTML and HTMX requests pass through to the backend.
type errorInterceptor struct {
	errorState *ErrorState
	next       http.Handler
}

func (e *errorInterceptor) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if e.errorState.HasErrors() && acceptsHTML(r) {
		errs := e.errorState.Snapshot()
		if isTunnelRequest(r) {
			for rule := range errs {
				errs[rule] = tunnelHiddenOutput
			}
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusBadGateway)
		w.Write(renderErrorPage(errs)) //nolint:errcheck
		return
	}
	e.next.ServeHTTP(w, r)
}

// acceptsHTML returns true if the request is a browser navigation requesting
// HTML (not an HTMX partial or API call).
func acceptsHTML(r *http.Request) bool {
	if r.Header.Get("HX-Request") != "" {
		return false
	}
	return strings.Contains(r.Header.Get("Accept"), "text/html")
}

// normalizeHost rewrites a listen/target address into a client-reachable
// host:port. The raw config values (":3000", "0.0.0.0:3000", "[::]:3000")
// are valid bind addresses but not valid client destinations — they mean
// "listen on every interface." A browser or a spawned app process needs an
// actual reachable host, so we substitute "localhost" for the unspecified
// forms. Loopback addresses and hostnames are returned untouched.
func normalizeHost(addr string) string {
	if strings.HasPrefix(addr, ":") {
		return "localhost" + addr
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return addr
	}
	switch host {
	case "0.0.0.0", "::", "[::]":
		return "localhost:" + port
	}
	return addr
}

// maxInjectBody caps how large a response we're willing to buffer in-memory
// for reload-script injection. Responses above this pass through untouched
// so slow or large streams don't stall the proxy.
const maxInjectBody = 5 * 1024 * 1024

func injectReloadScript(resp *http.Response) error {
	if resp.Request != nil && resp.Request.Method == http.MethodHead {
		return nil
	}
	// HTMX partials don't need (and shouldn't contain) the reload script —
	// injection would also force full-body buffering, stalling slow handlers.
	if resp.Request != nil && resp.Request.Header.Get("HX-Request") != "" {
		return nil
	}
	switch resp.StatusCode {
	case http.StatusNoContent, http.StatusNotModified:
		return nil
	}
	if resp.StatusCode >= 100 && resp.StatusCode < 200 {
		return nil
	}

	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if !strings.Contains(ct, "text/html") {
		return nil
	}

	encoding := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Encoding")))
	if encoding != "" && encoding != "identity" {
		return nil
	}

	// Skip injection when the upstream advertises a response larger than we're
	// willing to buffer. Chunked responses (Content-Length -1) ARE buffered up
	// to maxInjectBody — the LimitReader + post-read size check below guard
	// against runaway payloads. Buffering localhost dev responses here is the
	// price for getting the reload script into templ's chunked output.
	if resp.ContentLength > maxInjectBody {
		return nil
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxInjectBody+1))
	if err != nil {
		_ = resp.Body.Close()
		return err
	}
	if int64(len(body)) > maxInjectBody {
		// Larger than we're willing to buffer for injection. Stream the original
		// response through UNTOUCHED: the prefix we already read, followed by the
		// rest of the still-open body. Closing resp.Body here (and serving only
		// the prefix) would silently truncate the page — instead keep it open and
		// let the proxy drain + close it.
		orig := resp.Body
		resp.Body = struct {
			io.Reader
			io.Closer
		}{io.MultiReader(bytes.NewReader(body), orig), orig}
		return nil
	}
	// Fully buffered (<= maxInjectBody, EOF reached) — safe to close now.
	_ = resp.Body.Close()

	// Find </body> and inject script before it.
	lower := bytes.ToLower(body)
	idx := bytes.LastIndex(lower, []byte("</body>"))
	if idx >= 0 {
		var buf bytes.Buffer
		buf.Grow(len(body) + len(reloadScript))
		buf.Write(body[:idx])
		buf.Write(reloadScript)
		buf.Write(body[idx:])
		body = buf.Bytes()
	} else {
		// No </body> found — append script at the end.
		body = append(body, reloadScript...)
	}

	resp.Body = io.NopCloser(bytes.NewReader(body))
	resp.ContentLength = int64(len(body))
	resp.Header.Set("Content-Length", strconv.Itoa(len(body)))
	// Remove Content-Encoding since we've modified the body.
	resp.Header.Del("Content-Encoding")

	return nil
}

// ListenAndServeProxy starts the proxy server. It blocks until the context
// is cancelled or an error occurs. Kept for tests and external callers
// that don't need the +1-on-busy port walking — the dev runner uses
// listenWalk + serveProxy directly so it can react to EADDRINUSE before
// constructing the handler.
func ListenAndServeProxy(addr string, handler http.Handler) (*http.Server, net.Listener, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, nil, err
	}
	return serveProxy(ln, handler), ln, nil
}

// serveProxy attaches handler to a fresh *http.Server and serves on the
// already-bound listener in a goroutine. Returns the server so the caller
// can Close it on shutdown. The listener's lifetime is owned by the
// caller; Close on the returned server will close the listener too.
func serveProxy(ln net.Listener, handler http.Handler) *http.Server {
	// Server.Close skips hijacked connections. Cancel their request contexts
	// when this listener stops so reload WebSockets reconnect to the new proxy.
	ctx, cancel := context.WithCancel(context.Background())
	srv := &http.Server{
		BaseContext: func(net.Listener) context.Context { return ctx },
		Handler:     handler,
		// Slowloris guard without capping body or long-lived (SSE) writes.
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	go func() {
		defer cancel()
		_ = srv.Serve(ln)
	}()
	return srv
}
