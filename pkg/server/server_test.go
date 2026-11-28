package server_test

import (
	"context"
	"bytes"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/FyrmForge/hamr/pkg/server"
	"github.com/coder/websocket"
	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNew_productionDefaults(t *testing.T) {
	srv, err := server.New()
	require.NoError(t, err)
	srv.GET("/test", func(c *echo.Context) error {
		return c.String(http.StatusOK, "ok")
	})

	req := httptest.NewRequest(http.MethodGet, "/test", nil)
	rec := httptest.NewRecorder()
	srv.Echo().ServeHTTP(rec, req)

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "nosniff", rec.Header().Get("X-Content-Type-Options"))
}

func TestNew_recoverMiddleware(t *testing.T) {
	srv, err := server.New(server.WithDevMode(true))
	require.NoError(t, err)
	srv.GET("/panic", func(c *echo.Context) error {
		panic("test panic")
	})

	req := httptest.NewRequest(http.MethodGet, "/panic", nil)
	rec := httptest.NewRecorder()
	srv.Echo().ServeHTTP(rec, req)

	assert.Equal(t, http.StatusInternalServerError, rec.Code)
}

// echo v5's Recover returns the panic as an error carrying the stack; the
// server must log the stack and keep it out of the error the client-facing
// handlers see.
func TestNew_recoverLogsStackAndHidesIt(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	var got error
	srv, err := server.New(server.WithDevMode(true), server.WithErrorHandler(func(c *echo.Context, err error) {
		got = err
		_ = c.NoContent(http.StatusInternalServerError)
	}))
	require.NoError(t, err)
	srv.GET("/panic", func(c *echo.Context) error { panic("kaboom") })

	rec := httptest.NewRecorder()
	srv.Echo().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/panic", nil))

	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	require.Error(t, got)
	assert.Equal(t, "kaboom", got.Error(), "error handler gets the plain panic error, not the stack")
	assert.Contains(t, buf.String(), "panic recovered")
	assert.Contains(t, buf.String(), "kaboom")
	assert.Contains(t, buf.String(), "goroutine")
}

func TestStart_servesUntilShutdown(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	port := ln.Addr().(*net.TCPAddr).Port
	require.NoError(t, ln.Close())

	srv, err := server.New(server.WithDevMode(true), server.WithHost("127.0.0.1"), server.WithPort(port))
	require.NoError(t, err)
	srv.GET("/ping", func(c *echo.Context) error { return c.String(http.StatusOK, "pong") })

	done := make(chan error, 1)
	go func() { done <- srv.Start() }()

	url := "http://" + srv.Addr() + "/ping"
	require.Eventually(t, func() bool {
		resp, err := http.Get(url)
		if err != nil {
			return false
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode == http.StatusOK && string(b) == "pong"
	}, 3*time.Second, 20*time.Millisecond)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	require.NoError(t, srv.Shutdown(ctx))

	select {
	case err := <-done:
		assert.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("Start did not return after Shutdown")
	}
	_, err = http.Get(url)
	assert.Error(t, err, "listener closed after shutdown")
}

func TestRouteGET(t *testing.T) {
	srv, err := server.New(server.WithDevMode(true))
	require.NoError(t, err)
	srv.GET("/hello", func(c *echo.Context) error {
		return c.String(http.StatusOK, "get")
	})

	req := httptest.NewRequest(http.MethodGet, "/hello", nil)
	rec := httptest.NewRecorder()
	srv.Echo().ServeHTTP(rec, req)

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "get", rec.Body.String())
}

func TestRoutePOST(t *testing.T) {
	srv, err := server.New(server.WithDevMode(true))
	require.NoError(t, err)
	srv.POST("/hello", func(c *echo.Context) error {
		return c.String(http.StatusCreated, "post")
	})

	req := httptest.NewRequest(http.MethodPost, "/hello", nil)
	rec := httptest.NewRecorder()
	srv.Echo().ServeHTTP(rec, req)

	assert.Equal(t, http.StatusCreated, rec.Code)
	assert.Equal(t, "post", rec.Body.String())
}

func TestRoutePUT(t *testing.T) {
	srv, err := server.New(server.WithDevMode(true))
	require.NoError(t, err)
	srv.PUT("/hello", func(c *echo.Context) error {
		return c.String(http.StatusOK, "put")
	})

	req := httptest.NewRequest(http.MethodPut, "/hello", nil)
	rec := httptest.NewRecorder()
	srv.Echo().ServeHTTP(rec, req)

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "put", rec.Body.String())
}

func TestRouteDELETE(t *testing.T) {
	srv, err := server.New(server.WithDevMode(true))
	require.NoError(t, err)
	srv.DELETE("/hello", func(c *echo.Context) error {
		return c.String(http.StatusOK, "delete")
	})

	req := httptest.NewRequest(http.MethodDelete, "/hello", nil)
	rec := httptest.NewRecorder()
	srv.Echo().ServeHTTP(rec, req)

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "delete", rec.Body.String())
}

func TestRoutePATCH(t *testing.T) {
	srv, err := server.New(server.WithDevMode(true))
	require.NoError(t, err)
	srv.PATCH("/hello", func(c *echo.Context) error {
		return c.String(http.StatusOK, "patch")
	})

	req := httptest.NewRequest(http.MethodPatch, "/hello", nil)
	rec := httptest.NewRecorder()
	srv.Echo().ServeHTTP(rec, req)

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "patch", rec.Body.String())
}

func TestGroup(t *testing.T) {
	srv, err := server.New(server.WithDevMode(true))
	require.NoError(t, err)
	g := srv.Group("/api")
	g.GET("/items", func(c *echo.Context) error {
		return c.String(http.StatusOK, "items")
	})

	req := httptest.NewRequest(http.MethodGet, "/api/items", nil)
	rec := httptest.NewRecorder()
	srv.Echo().ServeHTTP(rec, req)

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "items", rec.Body.String())
}

func TestGroup_withMiddleware(t *testing.T) {
	srv, err := server.New(server.WithDevMode(true))
	require.NoError(t, err)
	groupMw := func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c *echo.Context) error {
			c.Response().Header().Set("X-Group", "yes")
			return next(c)
		}
	}

	g := srv.Group("/api", groupMw)
	g.GET("/items", func(c *echo.Context) error {
		return c.String(http.StatusOK, "items")
	})

	req := httptest.NewRequest(http.MethodGet, "/api/items", nil)
	rec := httptest.NewRecorder()
	srv.Echo().ServeHTTP(rec, req)

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "yes", rec.Header().Get("X-Group"))
}

func TestEcho_escapeHatch(t *testing.T) {
	srv, err := server.New(server.WithDevMode(true))
	require.NoError(t, err)

	// Register route directly on the Echo instance.
	srv.Echo().GET("/direct", func(c *echo.Context) error {
		return c.String(http.StatusOK, "direct")
	})

	req := httptest.NewRequest(http.MethodGet, "/direct", nil)
	rec := httptest.NewRecorder()
	srv.Echo().ServeHTTP(rec, req)

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "direct", rec.Body.String())
}

func TestAddr(t *testing.T) {
	tests := []struct {
		name string
		opts []server.Option
		want string
	}{
		{"defaults", nil, ":8080"},
		{"host only", []server.Option{server.WithHost("0.0.0.0")}, "0.0.0.0:8080"},
		{"port only", []server.Option{server.WithPort(9090)}, ":9090"},
		{"both", []server.Option{server.WithHost("localhost"), server.WithPort(3000)}, "localhost:3000"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, err := server.New(tt.opts...)
			require.NoError(t, err)
			assert.Equal(t, tt.want, srv.Addr())
		})
	}
}

func TestServer_RealIPDefaultIgnoresXFF(t *testing.T) {
	srv, err := server.New()
	require.NoError(t, err)
	ext := srv.Echo().IPExtractor
	require.NotNil(t, ext, "IPExtractor must be configured")

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "203.0.113.7:5555"
	req.Header.Set("X-Forwarded-For", "1.2.3.4")
	// No trusted proxies: the spoofed header is ignored; direct peer wins.
	assert.Equal(t, "203.0.113.7", ext(req))
}

func TestServer_TrustedProxyHonorsXFF(t *testing.T) {
	srv, err := server.New(server.WithTrustedProxies("203.0.113.0/24"))
	require.NoError(t, err)
	ext := srv.Echo().IPExtractor

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "203.0.113.7:5555" // a trusted proxy
	req.Header.Set("X-Forwarded-For", "1.2.3.4")
	assert.Equal(t, "1.2.3.4", ext(req), "XFF honored when forwarded by a trusted proxy")
}

func TestServer_UntrustedPeerIgnoresXFF(t *testing.T) {
	srv, err := server.New(server.WithTrustedProxies("10.0.0.0/8"))
	require.NoError(t, err)
	ext := srv.Echo().IPExtractor

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "203.0.113.7:5555" // NOT in the trusted range
	req.Header.Set("X-Forwarded-For", "1.2.3.4")
	assert.Equal(t, "203.0.113.7", ext(req), "XFF from an untrusted peer must be ignored")
}

func TestServer_InvalidTrustedProxyCIDR(t *testing.T) {
	_, err := server.New(server.WithTrustedProxies("not-a-cidr"))
	require.Error(t, err)
}

func TestServer_BlankTrustedProxiesIgnored(t *testing.T) {
	srv, err := server.New(server.WithTrustedProxies("", "  "))
	require.NoError(t, err)
	ext := srv.Echo().IPExtractor

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "203.0.113.7:5555"
	req.Header.Set("X-Forwarded-For", "1.2.3.4")
	assert.Equal(t, "203.0.113.7", ext(req), "blank entries leave the safe direct default")
}

func TestGzip_websocketUpgradeNotBlocked(t *testing.T) {
	srv, err := server.New(server.WithDevMode(true))
	require.NoError(t, err)
	srv.GET("/ws", func(c *echo.Context) error {
		conn, err := websocket.Accept(c.Response(), c.Request(), nil)
		if err != nil {
			return err
		}
		return conn.Close(websocket.StatusNormalClosure, "")
	})
	srv.GET("/big", func(c *echo.Context) error {
		return c.String(http.StatusOK, strings.Repeat("hello ", 500))
	})
	ts := httptest.NewServer(srv.Echo())
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(ts.URL, "http")+"/ws", &websocket.DialOptions{
		HTTPHeader: http.Header{"Accept-Encoding": {"gzip"}},
	})
	require.NoError(t, err)
	_ = conn.CloseNow()

	// Normal routes are still compressed.
	req := httptest.NewRequest(http.MethodGet, "/big", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	srv.Echo().ServeHTTP(rec, req)
	assert.Equal(t, "gzip", rec.Header().Get("Content-Encoding"))
}

func schemeFor(srv *server.Server, peer, proto string) string {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = peer
	req.Header.Set("X-Forwarded-Proto", proto)
	return srv.Echo().NewContext(req, httptest.NewRecorder()).Scheme()
}

func TestServer_SchemeHonorsTrustedProxyOnly(t *testing.T) {
	srv, err := server.New(server.WithTrustedProxies("203.0.113.0/24"))
	require.NoError(t, err)
	assert.Equal(t, "https", schemeFor(srv, "203.0.113.7:5555", "https"), "trusted public proxy")
	assert.Equal(t, "http", schemeFor(srv, "198.51.100.7:5555", "https"), "untrusted peer")
	assert.Equal(t, "http", schemeFor(srv, "10.0.0.1:5555", "https"), "private peer not auto-trusted")

	none, err := server.New()
	require.NoError(t, err)
	// No config: echo's default, private/loopback peers trusted, public not.
	assert.Equal(t, "https", schemeFor(none, "10.0.0.1:5555", "https"), "no config, private peer")
	assert.Equal(t, "https", schemeFor(none, "127.0.0.1:5555", "https"), "no config, loopback peer")
	assert.Equal(t, "http", schemeFor(none, "203.0.113.7:5555", "https"), "no config, public peer")
}

func TestHEAD_answersLikeGET(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "hello.txt"), []byte("hello static"), 0o644))

	srv, err := server.New(server.WithStaticDir(dir))
	require.NoError(t, err)
	srv.GET("/plain", func(c *echo.Context) error { return c.String(http.StatusOK, "plain body") })
	srv.POST("/post-only", func(c *echo.Context) error { return c.String(http.StatusOK, "x") })
	grp := srv.Group("/x", func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c *echo.Context) error {
			c.Response().Header().Set("X-Group", "1")
			return next(c)
		}
	})
	grp.GET("/page", func(c *echo.Context) error { return c.HTML(http.StatusOK, "<p>grouped</p>") })

	var mu sync.Mutex
	var seen string
	srv.GET("/method", func(c *echo.Context) error {
		mu.Lock()
		seen = c.Request().Method
		mu.Unlock()
		return c.String(http.StatusOK, "m")
	})
	// Explicit HEAD routes win over the GET handler, also inside a group.
	srv.GET("/explicit", func(c *echo.Context) error { return c.String(http.StatusOK, "get") })
	srv.Echo().HEAD("/explicit", func(c *echo.Context) error {
		c.Response().Header().Set("X-Handler", "head")
		return c.NoContent(http.StatusAccepted)
	})
	grp.GET("/explicit", func(c *echo.Context) error { return c.String(http.StatusOK, "get") })
	grp.HEAD("/explicit", func(c *echo.Context) error {
		c.Response().Header().Set("X-Handler", "head")
		return c.NoContent(http.StatusAccepted)
	})

	ts := httptest.NewServer(srv.Echo())
	defer ts.Close()

	for _, path := range []string{"/plain", "/x/page", "/static/hello.txt"} {
		t.Run(path, func(t *testing.T) {
			getResp, err := http.Get(ts.URL + path)
			require.NoError(t, err)
			_ = getResp.Body.Close()
			require.Equal(t, http.StatusOK, getResp.StatusCode)

			req, err := http.NewRequest(http.MethodHead, ts.URL+path, nil)
			require.NoError(t, err)
			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			defer func() { _ = resp.Body.Close() }()
			body, err := io.ReadAll(resp.Body)
			require.NoError(t, err)

			assert.Equal(t, http.StatusOK, resp.StatusCode)
			assert.Equal(t, getResp.Header.Get("Content-Type"), resp.Header.Get("Content-Type"))
			assert.Empty(t, body)
		})
	}

	t.Run("handler sees HEAD", func(t *testing.T) {
		req, err := http.NewRequest(http.MethodHead, ts.URL+"/method", nil)
		require.NoError(t, err)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		_ = resp.Body.Close()
		mu.Lock()
		defer mu.Unlock()
		assert.Equal(t, http.MethodHead, seen)
	})

	for _, path := range []string{"/explicit", "/x/explicit"} {
		t.Run("explicit HEAD route wins "+path, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodHead, ts.URL+path, nil)
			require.NoError(t, err)
			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			_ = resp.Body.Close()
			assert.Equal(t, http.StatusAccepted, resp.StatusCode)
			assert.Equal(t, "head", resp.Header.Get("X-Handler"))
		})
	}

	t.Run("POST-only route is not 200", func(t *testing.T) {
		req, err := http.NewRequest(http.MethodHead, ts.URL+"/post-only", nil)
		require.NoError(t, err)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		_ = resp.Body.Close()
		assert.NotEqual(t, http.StatusOK, resp.StatusCode)
	})
}

func TestWithNoIndex(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a"), 0o644))

	for _, on := range []bool{true, false} {
		srv, err := server.New(server.WithStaticDir(dir), server.WithNoIndex(on))
		require.NoError(t, err)
		srv.GET("/plain", func(c *echo.Context) error { return c.String(http.StatusOK, "x") })
		ts := httptest.NewServer(srv.Echo())
		defer ts.Close()

		for _, tc := range []struct {
			path string
			code int
		}{{"/plain", 200}, {"/static/a.txt", 200}, {"/nope", 404}} {
			resp, err := http.Get(ts.URL + tc.path)
			require.NoError(t, err)
			_ = resp.Body.Close()
			require.Equal(t, tc.code, resp.StatusCode)
			want := ""
			if on {
				want = "noindex, nofollow"
			}
			assert.Equal(t, want, resp.Header.Get("X-Robots-Tag"), "noindex=%v %s", on, tc.path)
		}

		// HEAD carries it too.
		req, err := http.NewRequest(http.MethodHead, ts.URL+"/plain", nil)
		require.NoError(t, err)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		_ = resp.Body.Close()
		want := ""
		if on {
			want = "noindex, nofollow"
		}
		assert.Equal(t, want, resp.Header.Get("X-Robots-Tag"), "noindex=%v HEAD", on)

		// Responses written by an app Pre middleware carry it too.
		srv.Echo().Pre(func(next echo.HandlerFunc) echo.HandlerFunc {
			return func(c *echo.Context) error {
				if c.Request().URL.Path == "/pre-redirect" {
					return c.Redirect(http.StatusFound, "/plain")
				}
				return next(c)
			}
		})
		noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		resp, err = noFollow.Get(ts.URL + "/pre-redirect")
		require.NoError(t, err)
		_ = resp.Body.Close()
		require.Equal(t, http.StatusFound, resp.StatusCode)
		assert.Equal(t, want, resp.Header.Get("X-Robots-Tag"), "noindex=%v pre redirect", on)
	}
}
