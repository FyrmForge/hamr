package server_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/FyrmForge/hamr/pkg/middleware"
	"github.com/FyrmForge/hamr/pkg/server"
	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Under gzip, middleware inside the compressor must still see the real status
// (303, 204, small bodies, HEAD), not echo v5's deferred 200.
func TestServer_ResponseStatusUnderGzip(t *testing.T) {
	var seen int
	probe := func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c *echo.Context) error {
			err := next(c)
			seen = middleware.ResponseStatus(c, err)
			return err
		}
	}
	srv, err := server.New(server.WithMiddleware(probe))
	require.NoError(t, err)
	e := srv.Echo()
	for _, m := range []string{http.MethodGet, http.MethodPost} {
		e.Add(m, "/redir", func(c *echo.Context) error { return c.Redirect(http.StatusSeeOther, "/x") })
		e.Add(m, "/nocontent", func(c *echo.Context) error { return c.NoContent(http.StatusNoContent) })
		e.Add(m, "/small404", func(c *echo.Context) error { return c.String(http.StatusNotFound, "nope") })
		e.Add(m, "/err", func(c *echo.Context) error { return echo.NewHTTPError(http.StatusTeapot, "") })
	}

	cases := []struct {
		method, path string
		want         int
	}{
		{http.MethodPost, "/redir", 303},
		{http.MethodPost, "/nocontent", 204},
		{http.MethodPost, "/small404", 404},
		{http.MethodPost, "/err", 418},
		{http.MethodHead, "/small404", 404},
		{http.MethodHead, "/redir", 303},
	}
	for _, tc := range cases {
		seen = -1
		req := httptest.NewRequest(tc.method, tc.path, nil)
		req.Header.Set("Accept-Encoding", "gzip")
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		assert.Equal(t, tc.want, rec.Code, "wire %s %s", tc.method, tc.path)
		assert.Equal(t, tc.want, seen, "middleware saw %s %s", tc.method, tc.path)
	}
}

// Audit logs the real status under gzip.
func TestServer_AuditStatusUnderGzip(t *testing.T) {
	var got []int
	l := auditFunc(func(e *middleware.AuditEntry) { got = append(got, e.Data["status"].(int)) })
	srv, err := server.New(server.WithMiddleware(middleware.Audit(l)))
	require.NoError(t, err)
	srv.POST("/redir", func(c *echo.Context) error { return c.Redirect(http.StatusSeeOther, "/x") })
	req := httptest.NewRequest(http.MethodPost, "/redir", strings.NewReader(""))
	req.Header.Set("Accept-Encoding", "gzip")
	srv.Echo().ServeHTTP(httptest.NewRecorder(), req)
	require.Equal(t, []int{303}, got)
}

type auditFunc func(*middleware.AuditEntry)

func (f auditFunc) Log(_ context.Context, e *middleware.AuditEntry) error { f(e); return nil }

func TestServer_HTTPServerDefaultsAndOption(t *testing.T) {
	var captured *http.Server
	_, err := server.New(server.WithHTTPServer(func(s *http.Server) {
		captured = s
		s.ReadTimeout = 5 * time.Second
	}))
	require.NoError(t, err)
	require.NotNil(t, captured)
	assert.Equal(t, 10*time.Second, captured.ReadHeaderTimeout)
	assert.Equal(t, 120*time.Second, captured.IdleTimeout)
	assert.Equal(t, 5*time.Second, captured.ReadTimeout)
	assert.Zero(t, captured.WriteTimeout)
}
