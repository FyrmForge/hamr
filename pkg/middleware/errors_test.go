package middleware_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"fmt"

	"github.com/a-h/templ"
	"github.com/labstack/echo/v5"
	echomw "github.com/labstack/echo/v5/middleware"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/FyrmForge/hamr/pkg/middleware"
)

// stubPage returns a simple ErrorPage that renders "<error CODE: MSG>".
func stubPage(code int, message string) templ.Component {
	return templ.ComponentFunc(func(_ context.Context, w io.Writer) error {
		_, err := io.WriteString(w, "<error "+http.StatusText(code)+": "+message+">")
		return err
	})
}

func stubAltPage(code int, message string) templ.Component {
	return templ.ComponentFunc(func(_ context.Context, w io.Writer) error {
		_, err := io.WriteString(w, "<custom "+http.StatusText(code)+": "+message+">")
		return err
	})
}

func TestErrorPages_handlerError(t *testing.T) {
	e := echo.New()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)

	mw := middleware.ErrorPages(stubPage)
	handler := mw(func(c *echo.Context) error {
		return echo.NewHTTPError(http.StatusNotFound, "page not found")
	})

	err := handler(c)
	require.NoError(t, err)
	assert.Equal(t, http.StatusNotFound, rec.Code)
	assert.Contains(t, rec.Body.String(), "<error Not Found: page not found>")
}

func TestErrorPages_defaultsTo500(t *testing.T) {
	e := echo.New()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)

	mw := middleware.ErrorPages(stubPage)
	handler := mw(func(c *echo.Context) error {
		return errors.New("unexpected")
	})

	err := handler(c)
	require.NoError(t, err)
	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.Contains(t, rec.Body.String(), "Internal Server Error")
}

func TestErrorPages_override(t *testing.T) {
	e := echo.New()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)

	mw := middleware.ErrorPages(stubPage,
		middleware.Page(http.StatusNotFound, stubAltPage),
	)
	handler := mw(func(c *echo.Context) error {
		return echo.NewHTTPError(http.StatusNotFound, "gone")
	})

	err := handler(c)
	require.NoError(t, err)
	assert.Equal(t, http.StatusNotFound, rec.Code)
	assert.Contains(t, rec.Body.String(), "<custom Not Found: gone>")
}

// echo v5 router 404/405 and echo.ErrNotFound are not *echo.HTTPError; they
// must still render their own status, not fall through to 500.
func TestErrorPages_sentinelErrorsKeepStatus(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code int
	}{
		{echo.ErrNotFound, http.StatusNotFound},
		{echo.ErrMethodNotAllowed, http.StatusMethodNotAllowed},
		{fmt.Errorf("wrapped: %w", error(echo.ErrForbidden)), http.StatusForbidden},
	} {
		e := echo.New()
		rec := httptest.NewRecorder()
		c := e.NewContext(httptest.NewRequest(http.MethodGet, "/", nil), rec)

		handler := middleware.ErrorPages(stubPage)(func(*echo.Context) error { return tc.err })
		require.NoError(t, handler(c))
		assert.Equal(t, tc.code, rec.Code)
		assert.Contains(t, rec.Body.String(), "<error "+http.StatusText(tc.code)+": "+http.StatusText(tc.code)+">")
	}
}

func TestErrorPages_wrappedHTTPError(t *testing.T) {
	e := echo.New()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)

	mw := middleware.ErrorPages(stubPage,
		middleware.Page(http.StatusNotFound, stubAltPage),
	)
	handler := mw(func(c *echo.Context) error {
		return fmt.Errorf("load product: %w", echo.NewHTTPError(http.StatusNotFound, ""))
	})

	err := handler(c)
	require.NoError(t, err)
	assert.Equal(t, http.StatusNotFound, rec.Code)
	assert.Contains(t, rec.Body.String(), "<custom Not Found: Not Found>")
}

func TestErrorPages_wrappedHTTPErrorKeepsMessage(t *testing.T) {
	e := echo.New()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)

	mw := middleware.ErrorPages(stubPage)
	handler := mw(func(c *echo.Context) error {
		return fmt.Errorf("load: %w", echo.NewHTTPError(http.StatusForbidden, "denied"))
	})

	err := handler(c)
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, rec.Code)
	assert.Contains(t, rec.Body.String(), "<error Forbidden: denied>")
}

func TestErrorPages_noOverrideFallsToDefault(t *testing.T) {
	e := echo.New()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)

	mw := middleware.ErrorPages(stubPage,
		middleware.Page(http.StatusNotFound, stubAltPage),
	)
	handler := mw(func(c *echo.Context) error {
		return echo.NewHTTPError(http.StatusForbidden, "denied")
	})

	err := handler(c)
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, rec.Code)
	assert.Contains(t, rec.Body.String(), "<error Forbidden: denied>")
}

func TestErrorPages_noErrorPassesThrough(t *testing.T) {
	e := echo.New()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)

	mw := middleware.ErrorPages(stubPage)
	handler := mw(func(c *echo.Context) error {
		return c.String(http.StatusOK, "ok")
	})

	err := handler(c)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "ok", rec.Body.String())
}

func TestErrorPages_committedResponseSkipped(t *testing.T) {
	e := echo.New()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)

	mw := middleware.ErrorPages(stubPage)
	handler := mw(func(c *echo.Context) error {
		_ = c.String(http.StatusOK, "already sent")
		return echo.NewHTTPError(http.StatusNotFound, "too late")
	})

	err := handler(c)
	// Error is returned as-is when response is committed.
	assert.Error(t, err)
	assert.Equal(t, http.StatusOK, rec.Code)
}

// End-to-end version of the nil-context guard: an ErrorPage renders without a
// request context (that is the signature ErrorPages gives it), so a page whose
// layout reads flash/subject must produce the intended status, not a recovered
// panic and a 500. This is the scaffolded @Layout(nil, ...) path.
func TestErrorPages_PageReadingContextAccessorsWithNilContext(t *testing.T) {
	e := echo.New()
	e.Use(echomw.Recover())
	e.Use(middleware.ErrorPages(func(code int, message string) templ.Component {
		return templ.ComponentFunc(func(_ context.Context, w io.Writer) error {
			// Exactly what the scaffold's layout.templ does with @Layout(nil, …).
			flash := middleware.GetFlash(nil)
			subject := middleware.GetSubject(nil)
			_, err := fmt.Fprintf(w, "<h1>%d %s</h1><!--%v %v-->", code, message, flash, subject)
			return err
		})
	}))

	req := httptest.NewRequest(http.MethodGet, "/favicon.ico", nil)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusNotFound, rec.Code, "a miss must render the 404 page, not 500 on a panic")
	assert.Contains(t, rec.Body.String(), "404")
}
