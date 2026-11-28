package server_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/FyrmForge/hamr/pkg/middleware"
	"github.com/FyrmForge/hamr/pkg/server"
	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ResponseStatus must be right for HEAD and GET at global, group and route
// level, with and without gzip (echo v5 buffers HEAD status inside the group
// chain).
func TestServer_ResponseStatusHEADAllLevels(t *testing.T) {
	seen := map[string]int{}
	probe := func(level string) echo.MiddlewareFunc {
		return func(next echo.HandlerFunc) echo.HandlerFunc {
			return func(c *echo.Context) error {
				err := next(c)
				seen[level] = middleware.ResponseStatus(c, err)
				return err
			}
		}
	}
	srv, err := server.New(server.WithMiddleware(probe("global")))
	require.NoError(t, err)
	g := srv.Group("/g", probe("group"))
	routes := map[string]echo.HandlerFunc{
		"/302": func(c *echo.Context) error { return c.Redirect(http.StatusFound, "/x") },
		"/404": func(c *echo.Context) error { return c.String(http.StatusNotFound, "nope") },
		"/500": func(c *echo.Context) error { return errors.New("boom") },
		"/204": func(c *echo.Context) error { return c.NoContent(http.StatusNoContent) },
	}
	for p, h := range routes {
		g.GET(p, h, probe("route"))
	}

	want := map[string]int{"/302": 302, "/404": 404, "/500": 500, "/204": 204}
	for _, gz := range []bool{false, true} {
		for _, m := range []string{http.MethodGet, http.MethodHead} {
			for p, code := range want {
				clear(seen)
				req := httptest.NewRequest(m, "/g"+p, nil)
				if gz {
					req.Header.Set("Accept-Encoding", "gzip")
				}
				rec := httptest.NewRecorder()
				srv.Echo().ServeHTTP(rec, req)
				id := m + " " + p
				assert.Equal(t, code, rec.Code, "wire %s gzip=%v", id, gz)
				for _, lvl := range []string{"global", "group", "route"} {
					assert.Equal(t, code, seen[lvl], "%s level, %s gzip=%v", lvl, id, gz)
				}
			}
		}
	}
}

// HEAD keeps suppressing the body and computing Content-Length, and an
// explicit HEAD route still wins over the GET one.
func TestServer_HEADStillAutoAndExplicitWins(t *testing.T) {
	srv, err := server.New()
	require.NoError(t, err)
	srv.GET("/a", func(c *echo.Context) error { return c.String(200, "hello") })
	srv.GET("/b", func(c *echo.Context) error { return c.String(200, "get") })
	srv.Echo().Add(http.MethodHead, "/b", func(c *echo.Context) error { return c.NoContent(http.StatusTeapot) })

	rec := httptest.NewRecorder()
	srv.Echo().ServeHTTP(rec, httptest.NewRequest(http.MethodHead, "/a", nil))
	assert.Equal(t, 200, rec.Code)
	assert.Empty(t, rec.Body.String())
	assert.Equal(t, "5", rec.Header().Get("Content-Length"))

	rec = httptest.NewRecorder()
	srv.Echo().ServeHTTP(rec, httptest.NewRequest(http.MethodHead, "/b", nil))
	assert.Equal(t, http.StatusTeapot, rec.Code)
}

func TestServer_TimeoutSkipsSSE(t *testing.T) {
	srv, err := server.New(server.WithTimeout(200 * time.Millisecond))
	require.NoError(t, err)
	var ctxErr error
	handler := func(c *echo.Context) error {
		select {
		case <-c.Request().Context().Done():
		case <-time.After(600 * time.Millisecond):
		}
		ctxErr = c.Request().Context().Err()
		return c.String(200, "done")
	}
	srv.GET("/stream", handler)
	srv.GET("/ws", handler)
	srv.GET("/plain", handler)

	cases := []struct {
		name, path string
		hdr        map[string]string
		timedOut   bool
	}{
		{"sse", "/stream", map[string]string{"Accept": "text/event-stream"}, false},
		{"websocket", "/ws", map[string]string{"Upgrade": "WebSocket", "Connection": "keep-alive, Upgrade"}, false},
		{"plain", "/plain", nil, true},
		{"upgrade without connection", "/plain", map[string]string{"Upgrade": "websocket"}, true},
	}
	for _, tc := range cases {
		ctxErr = nil
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		for k, v := range tc.hdr {
			req.Header.Set(k, v)
		}
		srv.Echo().ServeHTTP(httptest.NewRecorder(), req)
		if tc.timedOut {
			assert.ErrorIs(t, ctxErr, context.DeadlineExceeded, tc.name)
		} else {
			assert.NoError(t, ctxErr, tc.name)
		}
	}
}


// ResponseCommitted is true after a write even when gzip or echo's HEAD
// wrapper hold the header back, and false when nothing was written.
func TestServer_ResponseCommitted(t *testing.T) {
	var got bool
	probe := func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c *echo.Context) error {
			err := next(c)
			got = middleware.ResponseCommitted(c)
			return err
		}
	}
	srv, err := server.New()
	require.NoError(t, err)
	g := srv.Group("/g", probe)
	g.GET("/redir", func(c *echo.Context) error { return c.Redirect(http.StatusFound, "/x") })
	g.GET("/err", func(c *echo.Context) error { return errors.New("boom") })

	for _, m := range []string{http.MethodGet, http.MethodHead} {
		for _, gz := range []bool{false, true} {
			for p, want := range map[string]bool{"/redir": true, "/err": false} {
				req := httptest.NewRequest(m, "/g"+p, nil)
				if gz {
					req.Header.Set("Accept-Encoding", "gzip")
				}
				srv.Echo().ServeHTTP(httptest.NewRecorder(), req)
				assert.Equal(t, want, got, "%s %s gzip=%v", m, p, gz)
			}
		}
	}
}
