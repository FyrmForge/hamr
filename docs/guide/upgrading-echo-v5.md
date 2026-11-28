# Upgrading to Echo v5

hamr now builds on `github.com/labstack/echo/v5` (v5.4.7) instead of
`github.com/labstack/echo/v4`. hamr exposes Echo's types directly, so every
handler, middleware and test in an app changes. Work through the checklist
below; humans and coding agents can follow it step by step. The mechanical
steps (1 to 3) cover most of the diff.

## Checklist

### 1. Bump dependencies

```sh
go get github.com/FyrmForge/hamr@v0.49.0
go get github.com/labstack/echo/v5@v5.4.7
go mod edit -droprequire github.com/labstack/echo/v4
```

Pin the version: the module proxy also lists old `v1.6.x` tags, and the
`retract [v1.0.0, v1.6.3]` in hamr's `go.mod` only takes effect when the highest
version carries it, so `@latest` can resolve to a retracted tag.

hamr's `go.mod` also moves `templ` to v0.3.1118: after the bump run
`templ generate` (`go tool templ` / your Makefile target) so generated files
match. Indirect bumps (for example `pflag`) can change CLI help output, so
regenerate golden files of any CLI tests.

Run `go mod tidy` only after step 2: while your code still imports
`echo/v4`, tidy adds it straight back. After step 2, `echo/v4` must be gone
from `go.mod`. Echo v5 no longer depends on
`labstack/gommon`; hamr still uses `gommon/bytes` to parse
`server.WithMaxBodySize("2M")`, so it stays an indirect dependency of hamr.

### 2. Rewrite the import path

Before: `"github.com/labstack/echo/v4"` and `".../echo/v4/middleware"`.
After: the same with `/v5`.

```sh
grep -rl 'labstack/echo/v4' --include='*.go' --include='*.templ' --include='*.tmpl' . \
  | xargs perl -pi -e 's#labstack/echo/v4#labstack/echo/v5#g'
go mod tidy
```

The one-liners use `perl -pi -e` because it behaves the same on Linux and
macOS; BSD/macOS `sed` needs `sed -i ''` and does not support `\b`.

### 3. `echo.Context` becomes `*echo.Context`

`Context` is a struct in v5. Every handler, middleware, templ component and
helper takes a pointer.

```go
// before
func (h *handler) Show(c echo.Context) error { ... }
// after
func (h *handler) Show(c *echo.Context) error { ... }
```

```sh
grep -rl 'echo\.Context' --include='*.go' --include='*.templ' . \
  | xargs perl -pi -e 's/(^|[^*A-Za-z_.])echo\.Context\b/$1*echo.Context/g'
templ generate   # regenerate *_templ.go
```

The expression is idempotent (it skips occurrences already preceded by `*`).
Do not use `gofmt -r 'echo.Context -> *echo.Context'`: it also rewrites the
ones you already fixed into `**echo.Context`.

Templ components that take the context (`templ Page(c echo.Context)`) change
the same way. Any `.templ` call sites need no edits beyond the signature.

### 4. Error handlers: argument order

```go
// before
func(err error, c echo.Context) { ... }
// after
func(c *echo.Context, err error) { ... }
```

Applies to `server.WithErrorHandler` and any `echo.HTTPErrorHandler`.

### 5. `NewHTTPError` takes a string message

```go
// before
echo.NewHTTPError(http.StatusNotFound)               // message defaulted to the status text
echo.NewHTTPError(http.StatusBadRequest, err)        // any message type
// after
echo.NewHTTPError(http.StatusNotFound, "")           // "" renders the status text
echo.NewHTTPError(http.StatusBadRequest, err.Error())
```

`HTTPError.Message` is a `string`, `HTTPError.Internal` is gone: use
`he.Wrap(err)` / `he.Unwrap()`. The sentinels (`echo.ErrNotFound`,
`echo.ErrForbidden`, ...) are no longer `*echo.HTTPError`, so do not
type-assert them. Read a status with `echo.StatusCode(err)` (it uses
`errors.As`) and a message with `errors.As(err, &he)` when you need it.

Runtime trap (compiles, fails at request time): an error mapper that
type-asserts `*echo.HTTPError` no longer matches router 404/405, because
`echo.ErrNotFound` and `echo.ErrMethodNotAllowed` are not `*echo.HTTPError`,
so they fall through to your 500 branch.

```go
// before
if he, ok := err.(*echo.HTTPError); ok { code = he.Code } else { code = 500 }
// after
code := echo.StatusCode(err) // 404/405 from the router, 0 if err has no status
if code == 0 { code = http.StatusInternalServerError }
```

`NewHTTPError(code, "")` leaves `he.Message` empty (v4 filled in the status
text). Code that reads `he.Message` must fall back to
`http.StatusText(he.Code)` when it is `""`.

### 6. `c.Response()` is an `http.ResponseWriter`

```go
// before
c.Response().Status, c.Response().Committed, c.Response().Writer
// after
resp, err := echo.UnwrapResponse(c.Response()) // *echo.Response: .Status, .Committed, .Size
status := hamrmw.ResponseStatus(c, err) // status that was or will be sent (gzip-safe)
http.MaxBytesReader(c.Response(), r.Body, n)    // pass the writer itself, no .Writer
```

`c.Response().Header()`, `Write` and `WriteHeader` work as before. The rest
changes because `c.Response()` is a plain `http.ResponseWriter`:

| v4 | v5 |
| --- | --- |
| `c.Response().Flush()` | `http.NewResponseController(c.Response()).Flush()` (finds the flusher through gzip and other wrappers) |
| `c.Response().Committed` | `hamrmw.ResponseCommitted(c)`; `echo.UnwrapResponse(...).Committed` under-reports under gzip and HEAD |
| `c.Response().Before(fn)` | `resp, _ := echo.UnwrapResponse(c.Response()); resp.Before(fn)` (`After` likewise) |
| `c.Response().Writer = rec` | `c.SetResponse(rec)`; the recorder must implement `Unwrap() http.ResponseWriter` so `Flush`/`Hijack` still reach the real writer. Read the status with `hamrmw.ResponseStatus(c, err)`, not from `rec` |

Middleware that reads the status after `next(c)` (logging, metrics) must
use hamr's `ResponseStatus` (`hamrmw "github.com/FyrmForge/hamr/pkg/middleware"`),
because `c.Response()` no longer has a `Status` field and, under gzip, the
writer defers `WriteHeader`, so `echo.ResolveResponseStatus` reports 200:

```go
// before
err := next(c)
log.Info("req", "status", c.Response().Status)
return err
// after
err := next(c)
status := hamrmw.ResponseStatus(c, err)
log.Info("req", "status", status)
return err
```

### 7. Route registration returns `echo.RouteInfo`

`e.GET(...)`, `srv.GET(...)` and friends return `echo.RouteInfo` (a value),
not `*echo.Route`. Code that stored or named the return value changes its
type; code that ignores it is untouched. `srv.Group(...)` still returns
`*echo.Group`.

### 8. Path params in tests and middleware

```go
// before
c.SetParamNames("id"); c.SetParamValues("42"); names := c.ParamNames()
// after
c.SetPathValues(echo.PathValues{{Name: "id", Value: "42"}}); vals := c.PathValues()
```

`e.NewContext(req, rec)` still exists in v5 and needs no change. The new
`echotest` package is optional.

### 9. Renderers, binders, validators, skippers

Their signatures take `*echo.Context`: `Render(c *echo.Context, w io.Writer,
name string, data any) error`, `Bind(c *echo.Context, target any) error`,
`middleware.Skipper func(c *echo.Context) bool`. `e.Logger` is a
`*slog.Logger`.

### 10. Echo middleware API changes (only if you use `echo/v5/middleware` directly)

- `middleware.BodyLimit(limitBytes int64)` replaces the string form.
- `RecoverConfig.LogErrorFunc` is gone. A panic now comes back as
  `*middleware.PanicStackError`; hamr's server unwraps and logs it for you.
- `CORSConfig.AllowOriginFunc` is now
  `UnsafeAllowOriginFunc(c *echo.Context, origin string) (string, bool, error)`.
  Invalid CORS/CSRF config panics at construction (for example `"*"` with
  credentials).
- `c.File(path)` resolves relative to the working directory. For a directory
  elsewhere use `c.FileFS(name, os.DirFS(dir))`.

### 11. Starting the server yourself (only if you bypass `server.Start`)

`Echo.Start(addr)` still exists (with a built-in 30s `ReadTimeout`), but
`Echo.Shutdown`, `Close`, `Listener`, `Server`, `HideBanner` and `HidePort`
are gone, as is `Router().Find`. Use `srv.Start()` / `srv.Shutdown(ctx)` from
`hamr/pkg/server`, or `echo.StartConfig{...}.Start(ctx, e)` / your own
`http.Server{Handler: e}`. To tune the `*http.Server` hamr runs, use
`server.WithHTTPServer(func(*http.Server))` (replaces `srv.Echo().Server`).

### 11b. Other removed or changed Echo APIs

Verified against Echo v5.4.7; the compiler points at each one.

| v4 | v5 |
| --- | --- |
| `c.ParamNames()` | `c.PathValues()` (a `[]PathValue{Name, Value}`) |
| `he.SetInternal(err)` / `he.Internal` | `he = he.Wrap(err)` (returns a new error); read it back with `errors.As` / `errors.Unwrap` |
| `he.Message` as `any` (type assertion) | plain `string`, no assertion |
| `e.Server` (`*http.Server`) | `server.WithHTTPServer(func(*http.Server))` |
| `c.Error(err)` | `c.Echo().HTTPErrorHandler(c, err)`, or just `return err` |
| `c.FormParams()` | `c.FormValues()` (same `url.Values`, now returns `(url.Values, error)`) |
| `c.Handler()` / `c.SetHandler(h)` | gone; use `c.Path()` / `c.RouteInfo()` to inspect the route |
| `c.Logger()` returned `echo.Logger` | returns `*slog.Logger`: `Infof`/`Errorf` become `Info`/`Error` with attributes |
| `e.Routes()` | `e.Router().Routes()` |
| `e.Reverse(name, ...)` | `e.Router().Routes().Reverse(name, ...)` (returns `(string, error)`) or `RouteInfo.Reverse(...)` |
| `e.URI(handler, ...)` / `e.URL(handler, ...)` | gone; reverse by route name |
| `e.DefaultHTTPErrorHandler(err, c)` method | `echo.DefaultHTTPErrorHandler(false)` returns the handler func (`true` exposes error text) |
| `middleware.Logger()` | `middleware.RequestLogger()` / `RequestLoggerWithConfig`, or your own middleware |
| `middleware.Timeout()` | `middleware.ContextTimeout(d)` / `ContextTimeoutWithConfig` |

### 12. Verify

```sh
go build ./... && go vet ./... && go test ./...   # or: make ai
```

Refresh the AI files the app carries; they still describe echo v4 and go
stale otherwise. That includes the app's own `AGENTS.md` / `CLAUDE.md` and
any docs with code examples: run the same `perl` rewrites (steps 2 and 3) over
them. `hamr add skill <claude|codex|opencode> --force` rewrites the
installed skills. `docs/llms.txt` and `docs/llms-full.txt` are copied once at
scaffold time and have no regenerate command: copy `llmsdocs/llms.txt` and
`llmsdocs/llms-full.txt` from the hamr repo (at the version you upgraded to)
over them, or use `hamr ai upgrade` to see what changed.

Testing against an unreleased hamr: `go mod edit -replace
github.com/FyrmForge/hamr=/path/to/hamr`, and remove it again
(`go mod edit -dropreplace github.com/FyrmForge/hamr`) before committing.

`hamr vendor idiomorph@0.8.0` writes under `[static].dir` from `hamr.toml`
(deps already in `hamr.vendor.json` keep their recorded `out` path).

Check by hand: login and a CSRF-protected form post, a rate-limited route,
an unknown URL (error page), and `curl -I` on a page.

## hamr API changes

Every exported hamr function, method or type that mentions `echo.Context`
now takes `*echo.Context`:

| Package | Changed |
| --- | --- |
| `ctx` | `Set`, `Get`, `MustGet`, `GetAs`, `MustGetAs` |
| `flags` | `WhoFunc` |
| `i18n` | `FromContext`, `LocaleFromContext`, `DirectionFromContext` |
| `middleware` | `GetSubject`, `GetSubjectID`, `SetFlash`, `GetFlash`, `GetLocale`, `GetDirection`, `AuditConfig.ActorIDFunc`, `LocaleConfig.UserLocaleFunc`, `RateLimitConfig.KeyFunc` |
| `respond` | `HTML`, `JSON`, `Redirect`, `ParsePagination` |
| `validate` | `Form.Validate`, `FieldRenderer`, `CtxRule` |
| `server` | `GET`/`POST`/`PUT`/`DELETE`/`PATCH` return `echo.RouteInfo` (was `*echo.Route`); `WithErrorHandler` takes `func(c *echo.Context, err error)`; `GzipConfig.Skipper` is `func(*echo.Context) bool` |

Everything that returns or accepts `echo.HandlerFunc` / `echo.MiddlewareFunc`
(middleware constructors, `media` handlers, `websocket` handlers, ...) keeps
its name, but the function type underneath now takes `*echo.Context`.

## Behaviour changes

- **Panics**: still logged as `panic recovered` with the stack; the error that
  reaches your error handler is the plain panic value, never the stack.
- **HEAD**: answered by Echo's router from the matching GET route (handler
  runs once with `Method == HEAD`, body discarded, `Content-Length` computed).
  An explicit HEAD route still wins.
- **Wrapped errors**: Echo's default error handler now unwraps with
  `errors.As`, so `fmt.Errorf("x: %w", echo.NewHTTPError(404, ""))` yields 404
  (v4: 500). `middleware.ErrorPages` and `Audit` follow the same rule.
- **Router errors**: 404/405 from the router are `echo.ErrNotFound` /
  `echo.ErrMethodNotAllowed`; `ErrorPages` renders them with their own status.
- **Static pages**: `StaticPage` serves generated files through
  `FileFS` rooted at `WithGeneratedDir`, so the directory may live outside the
  working directory.
- **CORS**: with no `AllowOrigins`, cross-origin requests are still denied.
  `"*"` combined with `AllowCredentials` now panics at startup. Echo v4
  compiled wildcard origins (`https://*.example.com`); v5 only exact-matches.
  hamr's `CORSWithConfig` panics at construction with a clear message for
  wildcard patterns and for origins with a path or trailing slash, so list
  each origin as `scheme://host[:port]`.
- **CSRF**: `Sec-Fetch-Site: same-site` requests are validated by token as in
  v4 (Echo v5 alone would reject them); cross-site stays rejected. A missing
  token is now a 400 "Bad Request" wrapping the cause.
- **HEAD on streaming handlers**: the router answers HEAD by running the GET
  handler, and `Flush` is a no-op for HEAD, so a HEAD request to an SSE or
  long-poll endpoint waits for the handler to finish. Register an explicit
  `HEAD` route for those endpoints. Because HEAD writes are discarded, a
  stream loop that only stops on a failed write never ends after the client
  leaves: also stop when the request context is done (`ctx.Err() != nil`,
  not only `context.Canceled`, which a `WithTimeout` deadline masks).
- **HEAD with gzip**: a HEAD response carries identity headers (no
  `Content-Encoding: gzip`), unlike the gzipped GET. Exception: the 404 error
  page on HEAD carries the same gzip headers as GET (harmless).
- **Response status under gzip**: read it in middleware with
  `hamrmw.ResponseStatus(c, err)` rather than `c.Response()` (the gzip
  writer defers `WriteHeader`); the scaffold `logging.go` does.
- **Server timeouts**: `ReadHeaderTimeout` 10s and `IdleTimeout` 120s by
  default; Read/WriteTimeout stay unset so SSE, websockets and long uploads
  work (Echo v5's own `Start` would add a 30s `ReadTimeout`; hamr does not use
  it). Change them with `server.WithHTTPServer(func(*http.Server))`. The
  request-context timeout (`server.WithTimeout`, 30s) skips SSE
  (`Accept: text/event-stream`) and websocket upgrades, so streams are not cut.
