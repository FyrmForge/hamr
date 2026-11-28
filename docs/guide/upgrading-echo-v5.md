# Upgrading to Echo v5

hamr now builds on `github.com/labstack/echo/v5` (v5.4.7) instead of
`github.com/labstack/echo/v4`. hamr exposes Echo's types directly, so every
handler, middleware and test in an app changes. Work through the checklist
below; humans and coding agents can follow it step by step. The mechanical
steps (1 to 3) cover most of the diff.

## Checklist

### 1. Bump dependencies

```sh
go get github.com/FyrmForge/hamr@latest
go get github.com/labstack/echo/v5@v5.4.7
go mod edit -droprequire github.com/labstack/echo/v4
go mod tidy
```

`echo/v4` must disappear from `go.mod`. Echo v5 no longer depends on
`labstack/gommon`; hamr still uses `gommon/bytes` to parse
`server.WithMaxBodySize("2M")`, so it stays an indirect dependency of hamr.

### 2. Rewrite the import path

Before: `"github.com/labstack/echo/v4"` and `".../echo/v4/middleware"`.
After: the same with `/v5`.

```sh
grep -rl 'labstack/echo/v4' --include='*.go' --include='*.templ' --include='*.tmpl' . \
  | xargs sed -i 's#labstack/echo/v4#labstack/echo/v5#g'
```

(macOS: `sed -i ''`.)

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
  | xargs sed -i -E 's/(^|[^*A-Za-z_.])echo\.Context\b/\1*echo.Context/g'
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

### 6. `c.Response()` is an `http.ResponseWriter`

```go
// before
c.Response().Status, c.Response().Committed, c.Response().Writer
// after
resp, err := echo.UnwrapResponse(c.Response()) // *echo.Response: .Status, .Committed, .Size
_, status := echo.ResolveResponseStatus(c.Response(), err) // status that was or will be sent
http.MaxBytesReader(c.Response(), r.Body, n)    // pass the writer itself, no .Writer
```

`c.Response().Header()`, `Write`, `Flush` and `WriteHeader` work as before.

Middleware that reads the status after `next(c)` (logging, metrics) must
resolve it, because `c.Response()` no longer has a `Status` field:

```go
// before
err := next(c)
log.Info("req", "status", c.Response().Status)
return err
// after
err := next(c)
_, status := echo.ResolveResponseStatus(c.Response(), err)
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

`Echo.Start`, `Listener`, `HideBanner`, `HidePort`, `Shutdown` and
`Router().Find` are gone. Use `srv.Start()` / `srv.Shutdown(ctx)` from
`hamr/pkg/server`, or `echo.StartConfig{...}.Start(ctx, e)` / your own
`http.Server{Handler: e}`.

### 12. Verify

```sh
go build ./... && go vet ./... && go test ./...   # or: make ai
```

Refresh the AI files the app carries; they still describe echo v4 and go
stale otherwise. `hamr add skill <claude|codex|opencode> --force` rewrites the
installed skills. `docs/llms.txt` and `docs/llms-full.txt` are copied once at
scaffold time and have no regenerate command: copy `llmsdocs/llms.txt` and
`llmsdocs/llms-full.txt` from the hamr repo (at the version you upgraded to)
over them, or use `hamr ai upgrade` to see what changed.

Testing against an unreleased hamr: `go mod edit -replace
github.com/FyrmForge/hamr=/path/to/hamr`, and remove it again
(`go mod edit -dropreplace github.com/FyrmForge/hamr`) before committing.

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
  `"*"` combined with `AllowCredentials` now panics at startup.
- **Server timeouts**: `server.Start` still serves with no read/write timeout
  (Echo v5's own `Start` would add a 30s `ReadTimeout`; hamr does not use it).
