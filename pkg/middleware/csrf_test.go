package middleware_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/FyrmForge/hamr/pkg/middleware"
	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCSRF_defaultConfig(t *testing.T) {
	e := echo.New()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)

	handler := middleware.CSRF()(func(c *echo.Context) error {
		return c.String(http.StatusOK, "ok")
	})

	err := handler(c)
	require.NoError(t, err)

	// A GET request should set the CSRF cookie.
	cookies := rec.Result().Cookies()
	var csrfCookie *http.Cookie
	for _, cookie := range cookies {
		if cookie.Name == "csrf" {
			csrfCookie = cookie
			break
		}
	}
	require.NotNil(t, csrfCookie, "csrf cookie should be set on GET")
	assert.NotEmpty(t, csrfCookie.Value)
	// Unset SameSite must default to Lax, not be omitted (defense-in-depth).
	assert.Equal(t, http.SameSiteLaxMode, csrfCookie.SameSite,
		"default CSRF cookie must carry SameSite=Lax")
}

func TestCSRF_explicitSameSite(t *testing.T) {
	e := echo.New()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)

	handler := middleware.CSRFWithConfig(middleware.CSRFConfig{
		Secure:   true,
		SameSite: http.SameSiteStrictMode,
	})(func(c *echo.Context) error {
		return c.String(http.StatusOK, "ok")
	})
	require.NoError(t, handler(c))

	var csrfCookie *http.Cookie
	for _, cookie := range rec.Result().Cookies() {
		if cookie.Name == "csrf" {
			csrfCookie = cookie
			break
		}
	}
	require.NotNil(t, csrfCookie)
	assert.Equal(t, http.SameSiteStrictMode, csrfCookie.SameSite,
		"explicit SameSite must be honored")
}

func TestCSRF_cookiePathRoot(t *testing.T) {
	e := echo.New()
	req := httptest.NewRequest(http.MethodGet, "/admin/users", nil)
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)

	handler := middleware.CSRF()(func(c *echo.Context) error {
		return c.String(http.StatusOK, "ok")
	})
	require.NoError(t, handler(c))

	var csrfCookie *http.Cookie
	for _, cookie := range rec.Result().Cookies() {
		if cookie.Name == "csrf" {
			csrfCookie = cookie
			break
		}
	}
	require.NotNil(t, csrfCookie)
	assert.Equal(t, "/", csrfCookie.Path,
		"CSRF cookie must be scoped to / even when set from a nested URL")
}

func csrfPost(t *testing.T, h http.Handler, site string, withToken bool) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if withToken {
		req = httptest.NewRequest(http.MethodPost, "/f", strings.NewReader("csrf_token=tok"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(&http.Cookie{Name: "csrf", Value: "tok"})
	} else {
		req = httptest.NewRequest(http.MethodPost, "/f", nil)
	}
	req.Header.Set("Sec-Fetch-Site", site)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// v4 let Sec-Fetch-Site: same-site fall through to the token check; so do we.
func TestCSRF_sameSiteValidatedByToken(t *testing.T) {
	e := echo.New()
	e.Use(middleware.CSRFWithConfig(middleware.CSRFConfig{}))
	e.POST("/f", func(c *echo.Context) error { return c.String(http.StatusOK, "ok") })

	assert.Equal(t, http.StatusOK, csrfPost(t, e, "same-site", true).Code)
	assert.GreaterOrEqual(t, csrfPost(t, e, "same-site", false).Code, 400)
	assert.Equal(t, http.StatusForbidden, csrfPost(t, e, "cross-site", true).Code)
	assert.Equal(t, http.StatusForbidden, csrfPost(t, e, "cross-site", false).Code)
}
