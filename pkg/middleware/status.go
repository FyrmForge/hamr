package middleware

import (
	"net/http"

	"github.com/labstack/echo/v5"
)

const statusRecorderKey = "hamr.response_status"

// statusRecorder remembers the first status written through it. Echo v5's gzip
// writer wraps *echo.Response and defers WriteHeader, so middleware running
// inside gzip would otherwise see 200 / not-committed for redirects, 204s,
// small bodies and HEAD.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	if r.status == 0 {
		r.status = code
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController and echo.UnwrapResponse reach the
// underlying writers (Flush, Hijack, ...).
func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// RecordResponseStatus records the status the handler chain below it writes so
// ResponseStatus (and ErrorPages/Audit) report what the client gets even when
// an outer writer, such as gzip, defers WriteHeader. hamr's server installs it
// right after gzip; install it yourself only when you build your own stack.
func RecordResponseStatus() echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c *echo.Context) error {
			rec := &statusRecorder{ResponseWriter: c.Response()}
			c.SetResponse(rec)
			c.Set(statusRecorderKey, rec)
			return next(c)
		}
	}
}

// ResponseStatus returns the status the client got or will get for a handler
// that returned err: the first status written, else what echo's default error
// handler will send for err. Use it instead of reading c.Response() in
// middleware that runs after next(c). Falls back to echo.ResolveResponseStatus
// when RecordResponseStatus is not installed.
func ResponseStatus(c *echo.Context, err error) int {
	if rec, ok := c.Get(statusRecorderKey).(*statusRecorder); ok && rec.status != 0 {
		return rec.status
	}
	_, status := echo.ResolveResponseStatus(c.Response(), err)
	return status
}

// ResponseCommitted reports whether response headers have been sent (or
// queued by an outer writer such as gzip or echo's HEAD wrapper). Use it
// instead of echo.UnwrapResponse(c.Response()).Committed, which under-reports
// there. Falls back to that check when RecordResponseStatus is not installed.
func ResponseCommitted(c *echo.Context) bool {
	if rec, ok := c.Get(statusRecorderKey).(*statusRecorder); ok && rec.status != 0 {
		return true
	}
	r, err := echo.UnwrapResponse(c.Response())
	return err == nil && r.Committed
}
