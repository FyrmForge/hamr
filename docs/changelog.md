# Changelog

A brief, human-readable summary of each release — highlights and **breaking
changes** — with a pointer to the full diff for detail. Append-only: add entries
under `## [Unreleased]`; the commit that gets pushed to master and cuts a
release renames it to `## [X.Y.Z] - YYYY-MM-DD` (see `docs/release.md`).
`hamr ai upgrade` already carries the full code diff between versions; this is
the TL;DR on top of it.

## [Unreleased]

## [0.49.1] - 2026-12-21

- Live reload uses WebSocket so each tab no longer occupies an HTTP/1.1
  connection. It reconnects after a dev server restart and falls back to
  SSE when the browser cannot open a WebSocket.
- Stripe listen mode accepts `[dev.stripe] listen_latest = true` to request
  Stripe CLI's latest API version. The sandbox default remains unchanged.
  `hamr dev` suggests a fix when the app logs a stripe-go version mismatch.
  New webhook handlers avoid labelling every rejected event a signature failure.

## [0.49.0] - 2026-11-29

### Breaking changes

- **echo v4 → v5 (v5.4.7).** hamr exposes Echo's types, so every app handler,
  middleware, templ component and test changes: `echo.Context` is now
  `*echo.Context`, error handlers are `func(c *echo.Context, err error)`,
  `echo.NewHTTPError(code, message string)` takes a string,
  `c.Response()` is an `http.ResponseWriter` (use `echo.UnwrapResponse` /
  `echo.ResolveResponseStatus`), and route registration returns
  `echo.RouteInfo`. In hamr, `server.Server.GET/POST/PUT/DELETE/PATCH` return
  `echo.RouteInfo` (was `*echo.Route`), `server.WithErrorHandler` takes
  `func(*echo.Context, error)`, and every exported function, method and func
  field that took `echo.Context` takes `*echo.Context`. Behaviour kept:
  rate limiting, trusted-proxy IP/scheme extraction, origin lock and
  HEAD-like-GET behave as before, and CSRF validates `Sec-Fetch-Site:
  same-site` requests by token as before (a missing token is now a 400
  "Bad Request" wrapping the cause, not v4's per-source message); wrapped `HTTPError`s now keep their
  status in Echo's default handler (v4 sent 500) and `ErrorPages`/`Audit`
  follow. Full checklist with before/after snippets, a sed one-liner and the
  exported-signature list: [Upgrading to Echo v5](guide/upgrading-echo-v5.md).

- **Breaking for `hamr dev` Stripe mock:** stripe-go v86.4.2 -> v87.2.0. The
  dev Stripe mock now speaks API version `2026-11-18.endive` (release train
  dahlia -> endive). Webhook signatures still verify, but
  `webhook.ConstructEvent` rejects events whose API version is from a
  different train, so apps still on stripe-go v86 fail that version check
  under `hamr dev` until they upgrade (stopgap:
  `webhook.ConstructEventWithOptions(payload, header, secret,
  webhook.ConstructEventOptions{IgnoreAPIVersionMismatch: true})`). Scaffolds
  pin v87. Upgrade: `go get github.com/stripe/stripe-go/v87@latest`, rewrite
  imports `stripe-go/v86` -> `stripe-go/v87`, remove `Configurations` from
  `V2CoreAccountLinkCreateUseCaseAccountOnboardingParams`, and replace
  `PaymentMethodTypes` on `CheckoutSessionParams` with
  `AllowedPaymentMethodTypes` if you use it (decimal fields are now
  `shopspring/decimal`), then `go mod tidy`. Needs Go 1.24+.

### Migration guide (echo v5)

1. (templ moves to v0.3.1118: regenerate; indirect bumps such as pflag can
   change CLI help goldens.) `go get github.com/FyrmForge/hamr@v0.49.0 github.com/labstack/echo/v5@v5.4.7`
   (pin it: `@latest` can pick a retracted `v1.6.x` tag),
   `go mod edit -droprequire github.com/labstack/echo/v4` (no `go mod tidy`
   yet: it would re-add echo/v4 until the imports are rewritten).
2. Imports: `perl -pi -e 's#labstack/echo/v4#labstack/echo/v5#g'` over `*.go`,
   `*.templ`, then `go mod tidy`. (perl, not `sed`: BSD/macOS sed lacks `\b`
   and needs `-i ''`.)
3. `c echo.Context` → `c *echo.Context`:
   `perl -pi -e 's/(^|[^*A-Za-z_.])echo\.Context\b/$1*echo.Context/g'` over
   `*.go`/`*.templ`, then `templ generate`.
4. Error handlers: `func(err error, c echo.Context)` →
   `func(c *echo.Context, err error)`.
5. `echo.NewHTTPError(404)` → `echo.NewHTTPError(404, "")`; messages must be
   strings (`err.Error()`); `HTTPError.Internal` is gone (`Wrap`/`Unwrap`);
   read statuses with `echo.StatusCode(err)`, not a `*echo.HTTPError`
   assertion. Runtime trap: error mappers that assert `*echo.HTTPError` turn
   router 404/405 into 500 (`echo.ErrNotFound` is not an `*HTTPError`). An
   empty `he.Message` means the status text: fall back to
   `http.StatusText(he.Code)`.
6. `c.Response().Status/.Committed/.Writer` → `echo.UnwrapResponse(c.Response())`
   for the writer (also `Before`/`After`); `.Committed` →
   `hamrmw.ResponseCommitted(c)`; `Flush()` →
   `http.NewResponseController(c.Response()).Flush()`; `.Writer = rec` →
   `c.SetResponse(rec)` (the recorder needs `Unwrap() http.ResponseWriter`);
   `http.MaxBytesReader` takes `c.Response()` directly. A
   logging middleware that read `c.Response().Status` after `next(c)` becomes
   `status := hamrmw.ResponseStatus(c, err)`
   (`hamrmw "github.com/FyrmForge/hamr/pkg/middleware"`); do not use
   `echo.ResolveResponseStatus`, it reports 200 under gzip.
7. `*echo.Route` return values → `echo.RouteInfo`.
8. Tests: `c.SetParamNames/SetParamValues` → `c.SetPathValues(echo.PathValues{{Name: "id", Value: "42"}})`
   (`e.NewContext(req, rec)` is unchanged).
9. Custom renderers/binders/skippers take `*echo.Context`; `BodyLimit` takes
   `int64`; `RecoverConfig.LogErrorFunc` and `CORSConfig.AllowOriginFunc` are
   gone (`UnsafeAllowOriginFunc`).
10. Other removed APIs: `Echo.Shutdown/Close/Listener/Server/HideBanner/
    HidePort` (`Echo.Start` still exists), `c.Error(err)`, `c.FormParams()`
    (→ `FormValues()`), `c.Handler()/SetHandler`, `e.Routes()` (→
    `e.Router().Routes()`), `e.Reverse/URI/URL`, the `e.DefaultHTTPErrorHandler`
    method (→ `echo.DefaultHTTPErrorHandler(false)`), `middleware.Logger`
    (→ `RequestLogger`), `middleware.Timeout` (→ `ContextTimeout`);
    `c.Logger()` is a `*slog.Logger`. Full table in the guide.
    Behaviour: HEAD on SSE/long-poll handlers waits for the handler (add an
    explicit HEAD route), CORS wildcard/trailing-slash origins now panic with
    a clear message, new server timeouts (`server.WithHTTPServer` to tune).
11. Verify: `make ai`, or `go build ./... && go vet ./... && go test ./...`,
    then try a login, a CSRF form post, an unknown URL and `curl -I /`.
12. Refresh the AI files your app carries (they still describe echo v4),
    including its own `AGENTS.md`/`CLAUDE.md` and docs code examples (same
    perl rewrites):
    `hamr add skill <claude|codex|opencode> --force`; copy `llmsdocs/llms.txt`
    and `llms-full.txt` from the hamr repo over `docs/llms*.txt` (no
    regenerate command exists; `hamr ai upgrade` shows the diff).
13. Testing an unreleased hamr: `go mod edit -replace
    github.com/FyrmForge/hamr=<path>`; remove it before committing
    (`go mod edit -dropreplace github.com/FyrmForge/hamr`).

### Security

- **echo v4.16.2 -> v4.16.6.** Fixes GO-2026-6875 (Echo's reverse proxy
  forwarded an attacker-supplied `X-Real-IP`) and GO-2026-6872 (rate-limit
  bypass via spoofed `X-Forwarded-For`), plus open-redirect, proxy dot-segment
  and `Static` prefix fixes. hamr already always sets an explicit `IPExtractor`
  (`pkg/server`), so no config change is needed; apps that use Echo's own
  proxy/redirect middleware or `Static` directly get the fixes on upgrade.
- **golang.org/x/net v0.61.0 -> v0.63.0** (indirect) fixes two `html` parser
  vulnerabilities. Moved with it: x/crypto v0.58.0 -> v0.59.0, x/sync v0.24.0
  -> v0.25.0, x/term v0.47.0 -> v0.48.0, x/text v0.43.0 -> v0.44.0, x/sys
  v0.49.0 -> v0.50.0.

### Added

- **`middleware.ResponseCommitted(c)`.** Reports whether response headers
  have been sent or queued, correct under gzip and HEAD (reading
  `echo.UnwrapResponse(c.Response()).Committed` under-reports there).
- **Morph swaps enabled by default in new scaffolds (idiomorph 0.3.0 ->
  0.8.0).** The layout loads `idiomorph.min.js` after htmx and puts
  `hx-ext="morph"` on `<body>`; `frontend/static/js/main.js` defines the
  `morph` htmx extension. `hx-swap="morph"` / `morph:outerHTML` /
  `morph:innerHTML` now update only the nodes that differ, so focus, scroll
  and typed input survive. Existing swaps are unchanged. See the "Morph
  swaps" section of the templates guide.

  **Enable in an existing app:**

  1. `hamr vendor idiomorph@0.8.0` (a plain `hamr vendor idiomorph` keeps the
     locked 0.3.0 in existing apps; `hamr vendor --update` also works but
     moves every vendored dep to hamr's built-in defaults).
  2. Add `<script src={ StaticURL("js/idiomorph.min.js") }></script>` after
     the htmx script in the layout.
  3. Paste the extension into `frontend/static/js/main.js`:

     ```js
     htmx.defineExtension('morph', {
         isInlineSwap: function(swapStyle) {
             return swapStyle === 'morph' || swapStyle === 'morph:outerHTML';
         },
         handleSwap: function(swapStyle, target, fragment) {
             if (swapStyle === 'morph' || swapStyle === 'morph:outerHTML') {
                 return Idiomorph.morph(target, fragment.children, { morphStyle: 'outerHTML' });
             }
             if (swapStyle === 'morph:innerHTML') {
                 return Idiomorph.morph(target, fragment.children, { morphStyle: 'innerHTML' });
             }
         }
     });
     ```

  4. Add `hx-ext="morph"` to `<body>`.
  5. Use `hx-swap="morph"` / `morph:innerHTML` where state should survive the
     swap; keep `outerHTML` where state must reset (an Undo button, a form
     that should come back empty).

  Apps that hand-rolled their own `morph` extension should keep theirs and
  skip step 3. The `Idiomorph.morph(target, content, config)` call and the
  `morphStyle` / `callbacks` / `ignoreActiveValue` config are unchanged
  between 0.3 and 0.8 (0.8 adds `restoreFocus`), and the vendored core build
  is still a classic script defining the `Idiomorph` global. Note that
  htmx's `isInlineSwap` should be true only for outerHTML-style morphs, as
  above.

### Changed

- **Charm TUI libraries v1 -> v2.** bubbletea v1.3.10 -> v2.2.0, lipgloss
  v1.1.0 -> v2.1.1, bubbles v1.0.0 -> v2.2.2, huh v1.0.0 -> v2.0.3 (new import
  paths `charm.land/<lib>/v2`). Internal only: they drive the `hamr dev` TUI and
  the `hamr new`/`setup`/`add` prompts; generated apps are unaffected. Manual
  check: `hamr dev` keys, mouse drag-select and wheel scroll, `/` search, resize,
  light and dark terminal colours, and the `hamr new`/`setup` wizard.
- **Scaffold template refresh.** `rustfs/rustfs` 1.0.4 -> 1.0.7 in the compose
  file; the commented CI Postgres service is `postgres:18-alpine` (matches
  compose); the CI `golangci-lint-action` step pins `version: v2.14`; the
  Tailwind v4 `input.css` restores `cursor: pointer` on enabled buttons (v4
  defaults to `default`). `hamr vendor --update` help and docs now say it
  re-downloads at the default versions built into the installed hamr, not
  "latest". Test: the scaffold integration suite also builds gorm + sqlite.

- **Scaffold: Tailwind CSS v3.4.19 -> v4.3.5** for `--css tailwind`. New
  projects use CSS-first config: `frontend/tailwind.config.js` is gone and the
  `hamr` palette (`@theme`), content paths (`@source`) and class dark mode
  (`@custom-variant dark`) live in `frontend/css/input.css`. The CLI is now
  `@tailwindcss/cli` (`npm run css:build` unchanged), and the templates use
  `outline-hidden` instead of `outline-none`. Tailwind v4 needs Safari 16.4+,
  Chrome 111+, Firefox 128+. Existing apps are unaffected (exact version pin);
  to move one, run `npx @tailwindcss/upgrade` in `frontend/`.

- **templ v0.3.1100 -> v0.3.1118.** Scaffolds pin it via
  `generator.TemplVersion` (`internal/cli/generator/project.go`), so new
  projects get v0.3.1118 in `go.mod`; existing projects must bump the `templ`
  CLI and module together (`make install` for the CLI). hamr itself has no
  `.templ` files, so nothing needed regenerating.

- **aws-sdk-go-v2 v1.47.4 -> v1.48.2** (with `credentials` v1.20.11 ->
  v1.21.5, `service/s3` v1.114.5 -> v1.116.2, `smithy-go` v1.28.6 ->
  v1.28.11 and the internal aws modules). Affects `pkg/storage` S3 storage
  only; no API changes.

- **charmbracelet/x/ansi v0.11.9 -> v0.12.0.** Used by the `hamr dev` TUI
  (`internal/devserver/tui`) for ANSI-aware truncate/cut in the modal overlay; no code
  changes needed.

- **pgx v5.11.0 -> v5.13.0** (with puddle v2.2.2 -> v2.2.3). Fixes a panic in
  `Rows.Values` on malformed server responses (GHSA-w9rp-vfrh-q8vv). Client
  TLS certs from `sslcert`/`sslkey` are now reloaded per handshake, and a
  connection closed mid-response is no longer marked safe to retry.

- **testcontainers-go and `modules/postgres` v0.44.0 -> v0.45.0** (plus
  docker/moby client modules). Test-only (`pkg/db` and `pkg/flags` integration tests);
  nothing ships to apps.

- **modernc.org/sqlite v1.61.0 -> v1.63.0** (libc v1.79.0 -> v1.80.1, which
  must match sqlite's own pin). Affects `pkg/sqlite` and SQLite-backed apps.
  Behaviour changes upstream: connections open with `SQLITE_OPEN_NOMUTEX`
  (faster row scans), a zero-length BLOB now scans as an empty `[]byte`
  instead of nil (no longer reads like NULL), and prepared statements are no
  longer re-planned on every execution.

- **Remaining indirect modules bumped** (`go get -u`, no major path or `go`
  directive change): colorprofile, go-runewidth, pflag, lib/pq, puddle,
  oauth2, x/time, yaml.v3 fork and a few others. `modernc.org/libc` and
  `memory` are deliberately held at the versions modernc.org/sqlite pins
  (v1.80.1, v1.12.1): sqlite requires an exact libc match. `ysmood/fetchup`
  stays at v0.2.3: v0.5.x breaks go-rod v0.116.2.

- **Server timeouts and `server.WithHTTPServer`.** The underlying
  `http.Server` now sets `ReadHeaderTimeout` 10s and `IdleTimeout` 120s
  (Read/WriteTimeout stay unset for SSE, websockets and long uploads). Echo v5
  removed `Echo.Server`; customise the `*http.Server` with
  `server.WithHTTPServer(func(*http.Server))`.

### Fixed

- **Scaffolded compose healthchecks tolerate a slow first start.** The
  postgres (and rustfs) healthcheck had about a 10s budget, so initdb on a
  fresh volume under load was reported `unhealthy` and `compose up --wait`
  failed. Both now set `start_period: 60s` (failures inside it don't count)
  with `start_interval: 1s` to keep the poll fast. Existing apps: copy the
  two lines into `docker/docker-compose.yaml`.
- **`hamr vendor` honours `[static].dir`.** New deps were always written to
  `frontend/static/js/`; they now go under the `hamr.toml` `[static].dir`
  (deps already in `hamr.vendor.json` keep their recorded path).
- **HEAD status in group and route middleware.** Echo v5's HEAD handling
  buffers `WriteHeader` inside the group/route chain, so group- and
  route-level middleware (scaffold `Logging`, `Audit`) saw 200 for HEAD of a
  302 or an erroring route while the client got 302/500. `server.New` now
  installs a status recorder just inside that wrapper; `ResponseStatus` is
  correct at global, group and route level.
- **SSE and websockets outlive `WithTimeout`.** The 30s request-context
  timeout cut SSE streams at exactly 30s. Requests with
  `Accept: text/event-stream` and websocket upgrades now skip it.
- **`hamr dev` TUI search ignores colour codes.** `/path=/mk` found nothing
  when a colour reset sat between `path=` and `/mk`; search now matches the
  visible text and highlights the right span.
- **`hamr dev` TUI status bar on light terminals.** The bar stayed dark and
  its dim and accent text were below 4.5:1 contrast; it now has a light
  background and light-theme colours (dim 5.1:1, accent 4.6:1).
- **Response status under gzip (echo v5 regression).** With
  `Accept-Encoding: gzip`, middleware inside the compressor saw 200 /
  uncommitted for 303s, 204s, small bodies and HEAD, so `Audit`, `ErrorPages`
  and the scaffold logging middleware reported wrong statuses. `server.New`
  now records the real status right after gzip; read it with the new
  `middleware.ResponseStatus(c, err)` (the scaffold `logging.go` uses it;
  apps with their own status-reading middleware should switch from
  `echo.ResolveResponseStatus`). `middleware.RecordResponseStatus()` is the
  recorder if you build your own stack.
- **CSRF `same-site` restored.** Echo v5 rejects `Sec-Fetch-Site: same-site`
  state-changing requests with 403; hamr's CSRF middleware again validates
  them by token like v4 (cross-site is still rejected).
- **CORS origin validation.** Echo v4 compiled wildcard origins such as
  `https://*.example.com`; v5 only exact-matches and panics obscurely on
  trailing-slash origins. `CORSWithConfig` now panics at construction with a
  clear message for `*` patterns inside an origin (a bare `"*"` still works)
  and for origins with a path or trailing slash. List each origin instead.
- **`hamr dev` TUI, charm v2 port regressions.** Every hamr command (even
  `hamr version`) took ~4s and printed terminal escape garbage on a TTY,
  because `lipgloss/v2/compat` queried the terminal background at import. The
  TUI now asks for the background itself (light/dark palette, dark until the
  terminal answers). Pasting into the `/` search prompt and the `:` palette
  works again. Known v2 change: `alt+letter` no longer types into the search
  prompt.

### Removed

- **Alpine.js support removed**: the `hamr new --alpine` flag and wizard
  prompt, the `alpine` entry in `hamr vendor`, the `[options].alpine`
  hamr.toml key and the Alpine sections of the `hamr` skill. Existing apps
  keep working: their vendored alpine.min.js and layout tag are untouched,
  `hamr vendor --verify` still checks the file, and a leftover `alpine` key in
  hamr.toml is ignored. Scripts passing `--alpine` must drop it. To update
  Alpine yourself, first delete the `alpine` entry from `hamr.vendor.json`
  (`hamr vendor --url` names the lock entry after the file, so the old entry
  would keep a stale checksum and fail `hamr vendor --verify`), then run
  `hamr vendor --url <alpine url> --out <path of your existing alpine.min.js>`
  (older apps have `static/js/alpine.min.js`).

## [0.48.0] - 2026-11-25

### Breaking changes

- **`FileStorage` gained `ListInfo`.** Custom implementations and test fakes of
  `FileStorage` must add `ListInfo(ctx, prefix) ([]FileInfo, error)`.

### Added

- **`ListInfo` and `FileInfo` in `pkg/storage`.** `ListInfo(ctx, prefix)` is
  `List` plus each file's size and last-written time (`ModTime`: S3
  `LastModified`, local file mtime; not a creation time, re-saving a path moves
  it to now). See Breaking changes for the new `FileStorage` method.

### Fixed

- **`LocalStorage.List` no longer returns `.hamr-upload-*` temp files** of
  uploads in progress. Ones older than 24h (left by a crash) are still listed
  so they can be cleaned up.

## [0.47.0] - 2026-11-25

### Added

- **`railway` keyword for `TRUSTED_PROXIES` / `WithTrustedProxies`.** On Railway
  the client IP was wrong whatever CIDR you trusted: Railway rewrites
  `X-Forwarded-For` to `<address that connected to its edge>, <edge address>`
  and does not publish the edge addresses, so the `X-Forwarded-For` walk never
  returned the visitor and every visitor shared one rate-limit bucket. With
  `TRUSTED_PROXIES=railway`, a request whose direct peer is in `100.64.0.0/10`
  takes the client IP from `X-Real-IP` (which Railway sets), and `c.Scheme()`
  trusts `X-Forwarded-Proto` from that range. Behind Cloudflare use
  `railway,cloudflare`: when `X-Real-IP` is itself a Cloudflare address, hamr
  uses `CF-Connecting-IP`. Apps on Railway without the keyword also do not get
  `https` from `c.Scheme()` by default, because Railway's proxy range is not a
  private range; `railway` fixes both the client IP and the scheme. Apps on Railway with a CIDR-only `TRUSTED_PROXIES`
  should switch to `railway` (or `railway,cloudflare`). Measured on Railway only
  (2026-11-24); other platforms are unverified. See
  [Deployment](guide/deployment.md#running-on-railway).
- **Origin lock: `server.WithOriginSecret`.** Refuses, with an empty 403, any
  request that lacks a shared-secret header your CDN/proxy adds, so traffic that
  skips the CDN (and its firewall) is turned away. Generic: any proxy that can
  add a request header works; Cloudflare is the worked example. Opt-in: the
  scaffold does not wire it. Add it by hand in `cmd/*/main.go`, reading your own
  env var (e.g. `ORIGIN_SECRET`) and passing
  `server.WithOriginSecret(server.OriginSecretConfig{Secret: ..., ExemptPaths: []string{"/api/health"}})`,
  exempting whatever health route your platform probes. An empty secret means no lock.
  Rollout order matters: create the proxy rule first, then set `ORIGIN_SECRET`,
  otherwise the whole site returns 403. See
  [Deployment](guide/deployment.md#origin-lock).

### Fixed

- **`ErrorPages` recognises a wrapped `*echo.HTTPError`.** A handler returning
  `fmt.Errorf("load product: %w", echo.NewHTTPError(http.StatusNotFound, ""))`
  previously rendered the 500 page; it now renders the 404 page (and its
  override, if any).
- **Request logger and audit middleware record the real status for returned
  errors.** When a handler returned an error that echo's `HTTPErrorHandler`
  writes (API routes, unknown `/api` paths), the scaffold's request logger and
  `Audit` saw echo's default 200, so 5xx errors were logged at info level with
  status 200. They now record the status echo's default error handler will
  write: an `*echo.HTTPError`'s code (or its `Internal` `*echo.HTTPError`'s),
  500 for anything else, including a wrapped `*echo.HTTPError`. An app with its
  own error handler (`server.WithErrorHandler`) that maps other error types to
  other statuses is not reflected. `Audit` needs no change on your side.
  Existing apps have their own copy of `internal/middleware/logging.go`
  (created by `hamr new`): replace `status := c.Response().Status` with the
  following (no new imports; `net/http` and `echo` are already imported there):

  ```go
  // Mirrors echo's DefaultHTTPErrorHandler, which writes the status after middleware returns.
  status := c.Response().Status
  if err != nil && !c.Response().Committed {
      status = http.StatusInternalServerError
      if he, ok := err.(*echo.HTTPError); ok {
          if inner, ok := he.Internal.(*echo.HTTPError); ok {
              he = inner
          }
          status = he.Code
      }
  }
  ```

## [0.46.1] - 2026-11-06

### Fixed

- **CSRF cookie is set with `Path=/`.** It had no Path, so browsers scoped it
  to the directory of the first URL that set it (e.g. `/admin`) and forms
  under other paths such as `/login` failed CSRF. `__Host-` cookie names,
  which browsers reject without `Path=/`, work with `Secure: true` (the
  `CSRF()` default).

## [0.46.0] - 2026-11-06

### Added

- **`sqlite.WithTxLock` and `sqlite.WithPragma`.** `WithTxLock("")` restores the
  driver's deferred default; `WithPragma(name, value)` sets any pragma
  (`cache_size`, `synchronous`, ...) and replaces hamr's value for the ones it
  already sets. Apps can also skip `ConnectContext` and pass their own
  `*sqlx.DB` to `sqlite.Migrate`.

- **`NOINDEX` for staging deploys (#6).** `server.WithNoIndex(true)` adds
  `X-Robots-Tag: noindex, nofollow` to every response, including static
  files, errors, 404s and Pre-middleware redirects. The site and html
  service scaffolds read `NOINDEX` (default off), pass it through and log a
  startup warning when it is on.

- **"Tuck widget" option in the `hamr dev` browser panel.** The checkbox
  shrinks the dev widget to a slim tab on the left edge, clear of the page's
  own bottom-left controls. The choice is remembered per browser
  (localStorage `__hamr_tucked`).

- **`github.com/FyrmForge/hamr/docs` Go package.** Exports `Guide embed.FS`
  (embeds `docs/guide`) so sites such as hamrstack.io can render the docs
  matching a pinned hamr version.

### Changed

- **SQLite defaults: `_txlock=immediate`, `temp_store=MEMORY`,
  `journal_size_limit` 64 MB.** Transactions take the write lock at `BEGIN`, so
  concurrent writers queue on `busy_timeout` instead of failing instantly with
  `SQLITE_BUSY` once `MaxOpenConns > 1`. `ConnectContext` also runs
  `PRAGMA optimize=0x10002` once after connecting.

- **Guide reorganised into topic pages.** The numbered chapters
  `docs/guide/01-project-setup.md` ... `13-deployment.md` are replaced by
  installation, create-project, structure, routing, templates, validation,
  static-assets, database, authentication, background-jobs, websockets,
  storage, hamr-dev, testing and deployment pages, indexed by
  `docs/guide/README.md`. Old chapter links break; point bookmarks at the new
  names. `cli.md` and `hamr-toml.md` were refreshed too (`hamr new --storage`
  is documented as defaulting to `local`; `--email-mock`, `--locale` and
  `--migrate-startup` are now documented).

- **Dev widget skips sandboxed frames.** It is no longer built inside
  sandboxed (opaque-origin) frames, where `/__hamr/*` is cross-origin and it
  could only fail. Same-origin frames such as IDE preview panes keep it.

### Fixed

- **HEAD requests answer like GET.** `curl -I`, uptime monitors and link
  checkers got 404 on pages and 405 on `/static` because Echo v4 does not
  route HEAD to GET handlers. `server.New` now answers HEAD with the GET
  handler and no body; handlers see Method HEAD and an app's own HEAD route
  takes precedence. No app changes are needed (#5).

## [0.45.1] - 2026-10-26

### Changed

- **Scaffold pins Tailwind 3.4.19.** `package.json` now uses the exact latest v3
  instead of `^3.4.0`. v4 is deliberately not adopted: it drops browsers older
  than Safari 16.4 / Chrome 111 / Firefox 128 (~4-5% of traffic), and
  Tailwind advises staying on v3 for those. Existing projects are unaffected.

- **templ bumped to v0.3.1100, and scaffolds now pin it.** Picks up security
  fixes: JS `${}` escaping inside backtick strings and stricter handling of
  mixed-case and dynamic attribute names. `hamr new` writes
  `github.com/a-h/templ` into the project's `go.mod`, and the scaffold gains
  `make templ-check` (`templ generate -check`), used by its CI. templ needs
  Go 1.26+. Install the CLI with `make install`, not `@latest`: it must match
  go.mod's templ exactly.

- **The `hamr dev` widget script is served as a file.** The proxy and the
  front door now inject `<script src="/__hamr/client.js">` instead of
  inlining the whole script, so apps with a strict `script-src 'self'` CSP
  live reload and the dev widget without `'unsafe-inline'` on `script-src`
  (the widget's own styles still need it on `style-src`). The tunnel allows
  `/__hamr/client.js` too.

- **Dependencies refreshed.** Echo v4.16.2, pgx v5.11.0, golang-migrate
  v4.20.1, testcontainers-go v0.44.0, huh v1.0.0, MCP go-sdk v1.8.0, modernc
  sqlite v1.61.0, AWS SDK v2 / smithy-go, `golang.org/x/*`, coder/websocket,
  fsnotify, testify, tint, gommon, fuzzy. Run `go get -u` in existing
  projects to pick up the same fixes. sqlite, echo and templ need Go 1.26+,
  so scaffolded projects now need it too.

- **Behaviour change: `c.Scheme()` follows `WithTrustedProxies`.** Echo 4.16
  trusts `X-Forwarded-Proto` only from loopback/private peers. With
  `WithTrustedProxies` set, hamr trusts exactly that list (including the 24h
  Cloudflare refresh) via `e.SchemeExtractor`. With none set, Echo's default
  applies, so Railway/Fly-style edges on private IPs still report `https`.
  A public proxy must be listed, or `Scheme()` is `"http"` and the
  `pkg/flags` anonymous cookie loses its `Secure` flag. Overwriting
  `e.SchemeExtractor` discards this. Echo static routes (`e.Static`,
  `StaticFS`) now answer 404 for paths containing `..` or `//`.

- **Logging uses `tint.NewTextHandler`** (`NewHandler` is deprecated). Dev
  output is unchanged.

- **Scaffold pins refreshed.** New projects get gorm v1.31.2, gorm postgres
  driver v1.6.3, htmx 2.0.11 (was 2.0.4), and `rustfs/rustfs:1.0.4` instead
  of `:latest`.

- **Alpine 3.21 (EOL 2026-11-01) replaced by `alpine:3.24`** in the root
  Dockerfile, the service and site Dockerfile templates and the deployment
  guide.

- **GitHub Actions bumped to current majors** in hamr's workflows, the
  scaffolded CI/deploy workflows and the guides: checkout v7, setup-go v7,
  setup-node v7 (Node 24 instead of 20), upload-artifact v7, docker
  setup-buildx v4, login v4, build-push v7.

### Fixed

- **CI failed on projects made by `hamr new`.** The scaffold did not pin
  templ, so `go get` pulled the newest runtime while CI installed an older
  CLI, whose generated code called helpers the runtime had removed.

- **`hamr dev` notices a cloudflared tunnel that Cloudflare expired.** After
  laptop sleep a quick tunnel can vanish on Cloudflare's side; cloudflared
  then logs `Tunnel not found` forever without exiting, and hamr kept showing
  the dead URL and serving it as `BASE_URL`. hamr now stops it, turns the
  tunnel off and warns to press `T` for a new URL.

- **The TUI command palette and help modal no longer blank the log text to
  their right.** The overlay kept only the text left of the modal; it now
  keeps both sides, styles included.

- **Websockets now open in production.** `pkg/server`'s default gzip
  middleware held back the `101 Switching Protocols` status and never sent
  it once the connection was hijacked, so every browser websocket (the
  scaffolded `/ws` included) hung. Dev hid it because the `hamr dev` proxy
  strips `Accept-Encoding`. Gzip now skips any request with an `Upgrade`
  header; a custom `GzipConfig.Skipper` still applies on top.

### Security

- **Dependency upgrades fix vulnerabilities reachable from hamr apps:**
  Echo static-route `%2F` / `..` bypass (GO-2026-6293) and `Scheme()` spoof
  via `X-Forwarded-Proto` (GHSA-2ffq-g2xg-c22p); pgx SQL injection
  (GO-2026-5004, reachable via `pkg/flags` Postgres LISTEN); `x/net` HTTP/2
  server DoS (GO-2026-6603, -6610, -6611, -6612, -6617); `x/text`
  (GO-2026-5970, GO-2026-6629); AWS S3 eventstream panic (GO-2026-5764).
  `govulncheck ./...` reports nothing else reachable (GO-2026-5932,
  `x/crypto` openpgp, has no fix and is not called).

## [0.45.0] - 2026-10-17

### Added

- **Feature flags (`pkg/flags`).** Ship code dark and roll it out
  gradually. Typed flags (bool, int, string, JSON) are declared in code; rules
  (enabled, subject allow-list, roles, sticky percent rollout) live in your
  own database and are read from memory. Changes reach every instance through
  Postgres LISTEN/NOTIFY or a SQLite `data_version` poll, with a 5-minute
  safety reload. The middleware adds a `flags` group to the request logger.
  `hamr new --feature-flags` (or the wizard question) scaffolds the
  `feature_flags` table, the store, the client wiring, a `set-flag` action in
  the `hamr dev` widget, and an `/admin/flags` page when auth has user
  tables. Keys must be lowercase letters, digits, `_`, `.` or `-`.
  Existing projects wire it by hand, see the guide. The optional anonymous
  cookie for logged-out rollout likely needs consent. Guide:
  `docs/guide/pkg/flags.md`.

- **`hamr dev` command palette.** `:` opens one fuzzy-searchable list of
  hamr commands (`rebuild`, `restart`, `open browser`, `clear logs`,
  `toggle mcp`, `toggle tunnel`, `stripe mode`, `help`, `quit`; each with its
  hotkey on the right) plus every
  Makefile target as `make:<target>`, so `db-see` finds `make:db-seed`.
  `m` now opens the same palette pre-filtered with `make:` (backspace widens
  it). All single-key bindings still work. The bottom hint bar is trimmed to
  `r` rebuild, `o` open, `m` make, `:` commands, `/` search, `? help`,
  `q` quit; the rest are in `?` help (which now lists `:` and `M`) and the
  palette.

### Fixed

- **Scaffolded gorm + Postgres apps no longer crash when replicas boot
  together on an empty database.** `AutoMigrate` now runs inside a
  transaction holding a Postgres advisory lock, so concurrent first boots
  take turns instead of failing with a `pg_type` unique violation.

## [0.44.0] - 2026-10-14

### Added

- **Staging front door and dev actions.** `hamr mock-serve` with
  `HAMR_MOCK_UPSTREAM=http://app:8080` sits on the public domain: it serves
  the mail/SMS/Stripe dashboards and the hamr widget, and proxies everything
  else to the app, behind one password. It requires `HAMR_MOCK_UI_PORT` (the
  public port) and `HAMR_MOCK_UI_PASSWORD` and refuses to start without them;
  `HAMR_MOCK_PORT` stays the private, ungated API/ingest port. New env:
  `HAMR_BASE_URL` (public origin; default for `HAMR_STRIPE_BASE_URL`; `https://`
  makes the gate cookie Secure), `HAMR_GATE_BYPASS` (paths that skip the gate,
  matched on whole path segments) and `HAMR_ACTIONS_TOKEN`. The new
  `pkg/devactions` lets an app expose buttons (reseed, create account, ...)
  and seeded test logins at `/_devactions`, enabled only when
  `HAMR_ACTIONS_TOKEN` is set and `HAMR_ACTIONS_ENV` is `development` or
  `staging`. Dangerous actions need a confirm and the `hamr_disposable` marker
  table that only the dev seed creates; on a fresh database run
  `make seed` (`./bin/site --seed`) once first. `hamr new` scaffolds
  `internal/devactions` with reseed, create-account and logout-everyone and the
  accounts `admin@test.com` / `user@test.com` (`Test1234!`); `hamr dev`
  injects the token and env automatically. The widget shows the actions, the
  test accounts, and a count badge on login forms (a password field that is
  not `autocomplete="new-password"`); click an account to fill and submit. The
  scaffolded login and register forms now set `autocomplete`. With
  `Registry.WhoAmI` (scaffolded via `devactions.SessionWhoAmI`) the widget
  also shows who is logged in, with "Open their mail" / "Open their texts"
  links; the mail and SMS inboxes gained a `?to=` filter for one recipient.
  See [Dev Actions](guide/dev-actions.md).

### Changed

- **Breaking: `HAMR_MOCK_UI_PASSWORD` is no longer HTTP basic auth.** It is
  now a gate: browsers get a password page at `/__hamr/gate` that sets an
  HttpOnly cookie valid 7 days (changing the password invalidates every
  cookie); scripts send `X-Hamr-Gate: <password>`. Both are stripped before the
  app sees the request. Scripts that sent basic auth must send `X-Hamr-Gate`
  instead. In plain mode the gate still covers `/__hamr/*` only.

- **`hamr dev` serves `/__hamr/*` only for `localhost`, `*.localhost` or IP
  Hosts.** Other hostnames get 403, which stops DNS-rebinding pages from
  reading the inboxes or running dev actions. Use `localhost` or an IP rather
  than a custom `/etc/hosts` name; the tunnel is unaffected.

## [0.43.1] - 2026-10-10

### Fixed

- **`hamr dev` keeps walked compose ports when it adopts a running stack.**
  Docker lists every published port twice (IPv4 and IPv6), and adopt
  failed to match the duplicates to the compose file. It dropped the shift
  (e.g. postgres on 5433 instead of 5432), left `DATABASE_URL` on the base
  port and deleted `.hamr/compose.<name>.override.yaml`. The app then
  reached whatever else held the base port. Adopt now reads the live ports
  correctly, records them in `walks.json` and rewrites `.env`. If a running
  service's ports still can't be matched, hamr keeps the override and logs a
  `WARN` instead of deleting it.

## [0.43.0] - 2026-10-10

### Added

- **Stripe mock supports Checkout trials.** A `mode=subscription` session
  accepts `subscription_data[trial_end]` (at least 48 hours after the mock
  clock). Paying it creates a `trialing` subscription with a £0 paid first
  invoice and no charge; at `trial_end` the clock moves it to `active` with
  the first real invoice. "Fail next renewal" works during a trial and the
  dashboard shows a `trial` tag. The hosted checkout page shows
  nothing due today and the price from `trial_end`. `trial_period_days` is still not mocked.

### Changed

- **Go 1.27 is now required.** `go.mod`, the Docker build image and the docs
  move from Go 1.25 to 1.27. CI was failing because projects made by
  `hamr new` pulled templ v0.3.1070, which needs Go 1.26 or newer.

- **The `hamr dev` proxy now sends `X-Forwarded-Host` and
  `X-Forwarded-Proto`** to the app, alongside `X-Forwarded-For`. It moved
  off the `ReverseProxy.Director` hook, which Go 1.26 deprecated.

### Documentation

- **Root `README.md` caught up with the guide.** The package table gains
  `pkg/db/sqlite`, `pkg/i18n`, `pkg/email`, `pkg/sms`, `pkg/emailmock` and
  `pkg/smsmock`; the CLI table gains `env`, `mcp install`, `mock-serve`,
  `add service`, `add skill` and `gen locale`; the quick start, stack table
  and requirements no longer say PostgreSQL is the only database. The
  guide index (`docs/guide/README.md`) CLI table gains the same commands plus
  `ai upgrade` and `completion`.

## [0.42.0] - 2026-09-28

### Features

- **`hamr mock-serve` can gate its two surfaces.** `HAMR_MOCK_UI_PASSWORD`
  puts HTTP basic auth (any username, that password) on every `/__hamr/*`
  dashboard route — mail and SMS inboxes, the Stripe dashboard and the
  checkout/onboarding pages — while the mail/SMS ingest sinks stay open so the
  app keeps working on a shared port. `HAMR_MOCK_API_ALLOW` restricts the
  app-facing listener to a comma-separated list of IPs/CIDRs, checked against
  the TCP peer only (forwarded headers are ignored), and logs each rejected
  peer's address. Both are off when unset, so existing deployments are
  unchanged.

## [0.41.0] - 2026-09-28

### Features

- **Stripe mock: Customers, Products, Prices and the billing portal.** The
  mock now stores the objects an app sets up before Checkout, through the
  usual stripe-go calls. `customer.New/Get/Update/List` (email filter);
  `product.New/Get/List`; `price.New/Get/Update/List` with recurring or
  one-time prices, `product_data` inline, `nickname`, `lookup_key` (and
  `transfer_lookup_key`) and the `active`, `product`, `type` and
  `lookup_keys[]` filters. A checkout session can reference a stored price
  with `line_items[].price` instead of inlining `price_data` (recurring
  needs `mode=subscription`, one-off works in `mode=payment`; unknown or
  inactive is a 400) and attach a stored customer with `customer=` (unknown
  is a 400 `resource_missing`, not with `customer_email`); the session
  reports `customer_details`, and a subscription created from `price=`
  carries the real price and product ids. Paying a subscription checkout
  without `customer=` now stores the minted Customer, so `customer.Get` on
  the id from `checkout.session.completed` works, and invoices carry
  `customer_email` / `customer_name`. `client.V1BillingPortalSessions.Create`
  returns a URL to a dev portal page listing the customer's subscriptions
  and invoices with "Cancel at period end" / "Keep subscription" (fires
  `customer.subscription.updated`), a no-op "Update card" and a Back link
  to `return_url`; `client.V1BillingPortalConfigurations.Create` honours
  `features[subscription_cancel][enabled]` only. The dashboard gains
  Customers and Prices tables and `stripe.list` returns `customers` and
  `prices`. No new webhook events; the scaffold's handler stubs are
  unchanged. Subscriptions paid before this change hold a customer id
  with no Customer record — `rm .hamr/stripe/state.json` if they need
  one. Not mocked: Customer delete, product update, metered and tiered
  prices, portal plan switching and payment-method collection. See
  "Customers, products and prices" and "Billing portal" in the Stripe mock
  guide.

## [0.40.0] - 2026-09-28

### Fixes

- **SQLite projects that migrate at startup now pass CI.** A project scaffolded
  with `--database sqlite --migrate-startup` has no `make migrate`
  target, but its `.github/workflows/ci.yml` still ran `make migrate` and failed
  at the "Run migrations" step. New scaffolds skip that step, because the server
  migrates itself. For an existing project, delete the "Run migrations" step
  from `.github/workflows/ci.yml`.

### Features

- **Stripe mock: subscriptions, coupons and a test clock.** A checkout
  session in `mode=subscription` (line items with `price_data.recurring`)
  now creates a Subscription and its first paid Invoice when paid, with
  `customer.subscription.created`, `invoice.paid` and
  `invoice.payment_succeeded` fired alongside the payment events. The app
  reads and manages them through `subscription.Get/Update/Cancel/List` and
  `invoice.Get/List`. Renewals are driven by a mock clock, the stand-in for
  Stripe's test clocks: advance it from the bar on `/__hamr/stripe`
  (+1 day / week / month / to a date), from a subscription row ("Next
  period", "Fail next renewal", "Retry payment", "Cancel") or with the new
  `stripe.advance` and `stripe.subscription` MCP tools, and every renewal
  that falls due runs in time order. The clock never runs backwards, moves
  at most five years per call, its offset persists in `state.json`, events
  are stamped with it and webhook signatures stay on real time. Coupons
  and promotion codes are mocked too: `coupon.New` / `promotioncode.New`,
  `discounts[]` or `allow_promotion_codes` on the session (the hosted page
  gets a code input), Stripe's inline rejection messages, redemption
  limits (checked again when the session is paid), and coupon durations
  honoured on renewal. `subscription.*`, `invoice.*`, `coupon.New` and
  `promotioncode.New` are the stripe-go v86 client calls, not a hamr API.
  A 100% coupon completes with `no_payment_required` and no
  PaymentIntent; the same now holds for an undiscounted zero-total payment
  session, which used to get a 0-amount PaymentIntent and Charge. A
  session's `payment_intent` is now null until the buyer pays, and always
  for a subscription, as on Stripe since API 2022-08-01: read it from
  `checkout.session.completed` or the invoice, not from the create
  response. Cancelling a subscription voids its open invoice
  (`invoice.voided`). Scaffolded webhook handlers stub the seven new
  events. Not mocked: `POST /v1/subscriptions`, trials, proration and
  plan changes. See the "Coupons and promotion codes" and "Subscriptions
  and the mock clock" sections of the Stripe mock guide.

## [0.39.0] - 2026-09-24

### Documentation

- **`AGENTS.md` now states the layering rule.** The scaffold's generated code
  always routed handlers through `internal/service/`, but `AGENTS.md` showed
  handler examples holding a `repo.Store` and left `internal/service/` out of
  the project structure — so agents copied the wrong pattern. New projects get
  a `## Layers` section with the rule (a handler translates HTTP and renders;
  everything in between is the service), a violation/fix pair, and the
  health-probe and route-wiring exceptions. The guide pages that still showed
  the old `UserRepo`/`h.repo.X` handler shape (handlers, templates, auth,
  background jobs, testing) were brought in line. No generated code changed.

### Breaking changes

- **GORM scaffolds now carry their schema on the repo structs.** Picking
  `--db-connector gorm` used to generate three structs for two tables: a
  `gorm`-tagged `db.User` and `db.Session` used only for auto-migration, a
  `db:`-tagged `repo.User` (sqlx-shaped, and what every query actually read and
  wrote), and a third `sessionRow` inside the store. GORM ignores `db:` tags, so
  the query struct worked only by matching GORM's snake_case naming by accident,
  and the two session copies had already drifted — one declared
  `autoCreateTime`, the other didn't.

  Now there is one struct per table. `repo.User` and `repo.Session` carry the
  `gorm` tags and are the schema; `internal/db/models.go` only registers them:

  ```go
  func models() []any {
      return []any{&repo.Session{}, &repo.User{}}
  }
  ```

  `User.Active` deliberately has `not null` but **no** `default:true`. GORM omits
  a field from the INSERT when its value is the Go zero value and it declares a
  default, so with the tag in place `Create(&repo.User{Active: false})` would
  store `true` — `false` unreachable, no error. The scaffolded register service
  sets `Active: true` explicitly instead. The same trap applies to any `bool` or
  counter you add; `default:'user'` on `Role` is safe because an empty role is
  never wanted.

  Existing gorm projects: delete the `User`/`Session` structs from
  `internal/db/models.go` and the `sessionRow` from your store, move the `gorm`
  tags onto `internal/repo/user.go` and a new `internal/repo/session.go`, and
  point `models()` at them. Check every `default:` tag you moved onto a struct
  that inserts. sqlx scaffolds are unaffected — they keep `db:` tags and their
  SQL migrations.

  Internally the repo layer is now one template per connector
  (`gorm-user.go.tmpl`, `gorm/store.go.tmpl`, ...) selected by the
  generator, rather than one file interleaving both with
  `{{if eq .DBConnector}}`. GORM abstracts the dialect, so one
  `gorm/` template renders into both `postgres/` and `sqlite/`.

- **`repo.Store` is now a sub-store tree.** Data access is grouped one
  sub-store per entity, reached through an accessor:

  ```go
  store.Users().GetByID(ctx, id)     // was store.GetUserByID(ctx, id)
  store.Users().GetByEmail(ctx, e)   // was store.GetUserByEmail(ctx, e)
  store.Users().Create(ctx, u)       // was store.CreateUser(ctx, u)
  ```

  The flat interface stopped scaling around twenty methods, and every
  real project had already hand-rolled its own sub-stores. Method names
  drop the entity prefix. A new entity is a `FooStore` interface beside
  its model, a `Foo()` accessor on `Store`, and a `fooStore` in each
  database package.

  Existing projects: `hamr new` output changes, but so does `hamr add
  service --auth` — it generates a `SubjectLoader` calling
  `deps.Store.Users().GetByID(...)` into a project whose `internal/repo` you
  own and which does not upgrade with the CLI binary. Against an older
  scaffold that code will not compile, so `add service --auth` now refuses
  when the CLI is newer than the project's `[hamr] version` (an explicit
  `--auth` fails before the wizard prompts). Migrate `repo.Store` by hand —
  `hamr ai upgrade` shows the diff — then record it with `hamr ai upgrade
  --applied`, or pass `--skip-version-check` if you already have. Pin your
  hamr version if you are not ready to follow the same shape.

## [0.38.1] - 2026-09-17

### Fixes

- **Builds no longer show as running after they finish.** A rebuild that
  produced a burst of log lines could discard the event that clears the build,
  leaving the `hamr dev` status bar and the browser panel's dot spinning on
  work that had already finished. The browser case persisted until the next
  page reload, so a rule with `reload = "none"` stayed stuck for the session.
  Rules that only run a process, and builds cancelled while waiting on a
  dependency, could leave the same stuck entry.

## [0.38.0] - 2026-09-17

### Features

- **hamr mock image.** Each release now publishes
  `ghcr.io/fyrmforge/hamr:<version>` and `:latest` for linux/amd64 and arm64.
  It runs `hamr mock-serve` by default, so a compose stack can use
  `image: ghcr.io/fyrmforge/hamr:v0.38.0` instead of building hamr from source.
  The Stripe mock's dispute fee is now 2000 (was 1500) and, as in real
  Stripe, a won dispute no longer returns it. The mock-serve guide
  used a `mock serve` command that doesn't exist; it now shows the image.

## [0.37.0] - 2026-09-17

### Breaking changes

- **Stripe mock moved to stripe-go v86 and API version `2026-08-26.dahlia`.**
  It was on v82 and `2025-08-27.basil`. New projects import
  `github.com/stripe/stripe-go/v86`. Existing projects with the mock enabled
  must move too. stripe-go's `webhook.ConstructEvent` rejects events from a
  different release train, so a v82 (`basil`) app rejects every mock event.
  Migrate: swap `stripe-go/v82` for `stripe-go/v86` in imports, then
  `go get github.com/stripe/stripe-go/v86@v86.4.2 && go mod tidy`. The
  scaffold's calls compile unchanged. Apps on v85 (also `dahlia`) keep working.

- **`[dev.stripe] enabled` is replaced by `mode`.** A config that still sets
  `enabled` fails to load. Migrate: `enabled = true` → `mode = "mock"`;
  `enabled = false` → remove it (or `mode = "off"`). `hamr dev` now also
  injects `STRIPE_MOCK` and the `STRIPE_WEBHOOK_SECRET*` vars into your app,
  overriding `.env`, so `webhook_secret` in `hamr.toml` is the source of truth
  in mock mode.

### Fixes

- **hamr reads common `.env` lines the way your app does.** `hamr dev` and
  `hamr sync` had three separate `.env` parsers that disagreed with godotenv and
  each other. A
  trailing comment (`STRIPE_KEY=sk_test_abc # sandbox`) stayed in the value,
  so `stripe listen` got a broken key. An `export DATABASE_URL=...` line kept
  `export` in the key, so the port-walk rewrite went out under the wrong name.
  One shared parser now strips `export`, surrounding quotes, and a ` #`
  comment after an unquoted value. Escape sequences inside quotes are still
  not unescaped, but an escaped quote no longer ends the value.

- **The Stripe mock's money paths agree with each other.** Refunds are
  capped at the captured amount, not the authorised one, so a partial capture
  cannot be over-refunded. A disputed charge refuses refunds
  (`charge_disputed`), a fully refunded charge refuses disputes, and a partial
  refund shrinks the disputable amount. Transfers need funding: with
  `source_transaction` the charge must have enough left after refunds and
  earlier transfers from it, without one the platform balance must cover the
  amount (`balance_insufficient` either way). Disputes on direct charges land
  on the connected account's ledger instead of the platform's, and
  `refund_application_fee` moves the pro-rata fee back to the connected
  account.

- **The `make <target>` spinner clears even when the event bus drops the done
  event.** A chatty target could flood the per-subscriber channel, lose
  `EvMakeDone`, and leave the status bar spinning until the next restart. The
  TUI now also clears it when the run's own result arrives.

- **`touch` on a watched file reruns its `[[dev.watch]]` rule.** `touch`
  changes only the timestamp, which the watcher dropped as a non-modification
  event, so `touch .env` never restarted the app even though `.env` sits in the
  site rule's `watch`. A timestamp bump now counts; debounce still folds a
  burst into one run. Tools that rewrite timestamps without editing (some
  editors, `git checkout`) now also trigger a rebuild. A `chmod` or `chown`
  that leaves the timestamp alone is still ignored, so a rule that
  `chmod +x`es files in its own watch set does not loop.

### Features

- **Stripe listen mode for `hamr dev`.** Press `S` to swap the Stripe mock for
  `stripe listen` against your real sandbox, and back. hamr runs the Stripe CLI
  with `STRIPE_KEY` from `.env`, forwards to your webhook URLs (thin events and
  connected-account events included), injects the signing secret it prints and
  restarts your app — no more copying `whsec_` into `.env`. Start there with
  `[dev.stripe] mode = "listen"`. Live keys are refused; a listener that fails
  or exits falls back to the mock; editing `STRIPE_KEY` restarts it. New
  `connect_webhook_url` / `thin_connect_webhook_url` (the mock uses them too)
  and `thin_events` options, a `stripe.mode` MCP tool, and `dev.info` reports
  the mode. See `[dev.stripe]` in the hamr.toml guide.

- **Stripe mock covers Connect on Accounts v2.** Stripe no longer lets new
  platforms create v1 Express accounts, so the mock now serves
  `/v2/core/accounts` and `/v2/core/account_links`. Onboarding sets the
  requested capabilities active and sends v2 thin events to the new optional
  `[dev.stripe] thin_webhook_url`, signed with the same secret. It also adds
  transfers and reversals, `GET /v1/refunds`, checkout session expire, balance
  transactions with a fee on every charge, balance settings, disputes and
  connected-account payouts driven from the dashboard, and replay of repeated
  idempotency keys. The `/__hamr/stripe` page gains v2 accounts, disputes and an
  event log where any event can be resent with the same id. Two read-only pages
  show the records laid out like Stripe's dashboards: a platform dashboard at
  `/__hamr/stripe/dashboard` (payments, balances, connected accounts,
  transfers, payouts, disputes, events) and an Express view per connected
  account at `/__hamr/stripe/express/<account>`. New projects
  scaffold a second webhook route at `/api/webhooks/stripe/v2` with
  `STRIPE_WEBHOOK_SECRET_V2`, and a `stripe.Client`. Existing apps see a few
  extra fields and events: charges carry `balance_transaction`, refunds with
  `reverse_transfer` also fire `transfer.reversed`, and connected-account
  payout events set `account`. See [Stripe mock](guide/pkg/stripemock.md).

- **Cloudflare as a trusted proxy.** `TRUSTED_PROXIES=cloudflare` (or
  `server.WithTrustedProxies("cloudflare")`) trusts Cloudflare's edge ranges so
  `RealIP()` returns the visitor, not a Cloudflare IP. The list ships pinned as
  `server.CloudflareCIDRs` and `Start()` refreshes it from Cloudflare every 24h;
  a bad fetch keeps the current list. Mix with your own proxy's CIDR when
  stacking. See [server guide](guide/pkg/server.md#cloudflare).

- **Public tunnel for `hamr dev`.** Press `T` to put the dev proxy on the
  internet through your locally installed `cloudflared` (default, no account)
  or `ngrok`, or any command via `[dev.tunnel] cmd`. hamr sets `BASE_URL` (or
  the vars in `env`) to the public URL and restarts your app; `T` again turns it
  off. The tunnel gets its own proxy listener that allows only live reload, the
  logo and the mail/SMS/Stripe mocks under `/__hamr/`; every other hamr route,
  including any added later, returns 403. Process output stays out of live
  reload and error pages. See `[dev.tunnel]` in the hamr.toml guide.

- **One event bus for the dev server, and a system indicator in the TUI status
  bar.** The status bar now says what `hamr dev` is doing right now —
  `⠙ building <rule>`, `⠙ make <target>`, `⠙ restarting` (all spinning while
  the work is in flight), `ERR: <rules>`, or `● OK` — for work triggered from anywhere: a file save, a hotkey, the browser
  dev panel, or an MCP agent.

  Underneath, the TUI stopped being wired a callback at a time and became a
  subscriber to the same event stream the browser dev panel reads, and the `m`
  hotkey stopped spawning its own `make`. It now goes through
  `DevActions.RunMake` like every other command, which **fixes make output being
  invisible to agents**: `logs.read` with `rule: "make:<target>"` returned
  nothing for TUI-launched runs, despite the `make.run` tool description
  promising otherwise. Output from any make run now reaches the hamr tab, the
  browser log overlay and `logs.read` together, ending with a
  `[make:<target>] exited <n>` marker.

  The indicator is a stock ticker, not a single slot: everything in flight
  scrolls past, joined by `•`, each item spinning. That includes two phases
  that used to report nothing at all — the **initial build** on startup and
  **docker compose coming up** (`⠙ starting postgres`), which between them are
  most of what a cold start spends its time on. A single item that fits sits
  still rather than scrolling for no reason.

  `ERR: <rules>` now joins the ticker and reddens it instead of outranking
  everything, so a rebuild you triggered to fix a failing rule is visible while
  it runs rather than hidden behind the error it's fixing.

  With the status bar reporting the run, the modal that used to sit over the TUI
  while a target ran is gone: `↩` closes the palette and hands the keyboard
  straight back, so you can scroll logs, switch tabs and search while `make`
  works. The `Done ✓` / `Failed ✗` box went with it — the
  `[make:<target>] exited <n>` line is the result.

  The rule going forward is in `docs/adr/004-dev-event-bus.md`: dev-server state
  goes out as a typed broker event, consumer actions come in through
  `DevActions`, and neither gets a bespoke hook. Two visible trades: `[make:...]`
  prefixes no longer keep a stable per-target colour, they use the same rotation
  as every other rule; and there is no longer a key that cancels a running make
  — `Ctrl+C` quits the TUI, which kills the run with it.

## [0.36.0] - 2026-09-11

### Fixes

- **The scaffold integration tests pick free ports instead of hardcoded ones.**
  They shell `docker compose up` directly rather than going through `hamr dev`,
  so hamr's own compose port walk never applied to them, and the scaffold
  hardcodes 5432 for postgres and 9000/9001 for the S3 mock. Any developer
  already running another project's containers on those ports could not run
  `make ai` at all — and the failure was not always a clean bind error: in one
  case compose came up, the scaffolded app connected to the OTHER project's
  postgres, and it failed much later with "database does not exist". The
  harness now rewrites each published host port in the generated compose file
  to a free one and repoints `.env` to match. The app's own port is picked the
  same way instead of the hardcoded 18080-18082.

- **`hamr setup`'s form test no longer fails at random.** It drove the whole
  picker from a scripted keystroke string, but huh advances between form groups
  with `tea.Sequence`, which bubbletea resolves asynchronously while the input
  reader keeps feeding keys — so a keystroke aimed at a later group could land
  on the finished one and be swallowed. It failed roughly half the time under
  repetition and occasionally took the whole package with it. The headless run
  now drives only the first group, the access selects are exercised
  field-by-field with no group transitions in play, and the form runs under a
  timeout so a dropped key fails the test instead of hanging it.

- **Scaffolded inline field re-validation now works, without widening the CSP.**
  The auth forms' `input[this.closest(...).querySelector(...)]` trigger filter
  never fired as intended: htmx compiles `hx-trigger` `[...]` filters with
  `Function()`, the scaffolded CSP has no `'unsafe-eval'`, so htmx dropped the
  filter and every keystroke triggered a validation request. The condition now
  lives in `static/js/main.js`, which debounces 300ms and fires a
  `hamr:revalidate` event only while the field is already showing an error; the
  inputs use `hx-trigger="blur, hamr:revalidate"`. Inputs pair with their error
  span by id convention (`name="x"` <-> `id="error-x"`); `data-hamr-watch="y"`
  gates on another field's error instead, for cross-field validation. The CSP is
  unchanged — no `'unsafe-eval'`. Same change in `AGENTS.md` and the forms guide.

### Features

- **Restart the dev server without leaving the TUI.** `R` in `hamr dev` tears
  the runner down and re-runs its whole startup lifecycle in place: config
  re-read, docker compose brought up, ports re-resolved, `.env` re-injected,
  builds and daemons restarted, watcher rebuilt. The TUI and its log buffers
  survive. This is the escape hatch for state the runner only reads at startup
  — a port that is now clashing, an edited `.env`, a container that came up
  wrong — which previously meant quitting and starting over. Same path the
  runner already took on a `hamr.toml` change, now triggerable on demand.

  `R` also works while `hamr dev` is parked on a `hamr.toml` parse error, where
  it retries immediately. Previously only a write to `hamr.toml` got you out of
  that state, which is useless when the config is valid and startup failed on a
  clashing port or a bad `.env` — neither of which touches that file.

  The matching MCP tool is **`dev.restart`**, added to the `dev` area at
  `write` (the area was read-only before, so grant `dev = "write"` to expose
  it). It lets an agent recover a wedged dev server itself instead of asking.
  It returns as soon as the restart is queued, because the proxy carrying the
  call is one of the things torn down; the bridge re-reads `.hamr/dev.json` per
  call and finds the new port and token by itself, so an agent just waits a few
  seconds and polls `dev.info`. The reply is written and flushed before the
  restart is requested, so a successful restart never surfaces to the agent as a
  connection error. Both `R` and `dev.restart` are refused while the dev server
  has been up for less than 5 seconds: an agent that has decided the server is
  wedged would otherwise spend a full teardown-and-rebuild per call, and a
  double-press of `R` would cost two restarts.

- **`make e2e-local` spawns its own server.** The scaffolded local e2e mode
  builds `bin/site`, starts it on the first free port from 8080 (walking +1
  past busy ports, like `hamr dev`), waits for `/api/health`, seeds, runs,
  and kills it. Previously it assumed something was already listening on
  8080 and silently tested whatever was there. `E2E_SERVER_URL` still
  attaches to an existing server. Also fixed: the e2e Makefile targets were
  not `.PHONY`, so `make e2e` reported "up to date" because the `e2e/`
  directory exists, and `TestMain` deferred teardown past `os.Exit` so
  nothing was ever cleaned up.

- **`pkg/e2e` browser launch knobs.** `SetupBrowser` gains `WithGPU`
  (`E2E_GPU`, default off — `--disable-gpu` was previously hardcoded),
  `WithBrowserPath` (`E2E_BROWSER_PATH`, use a system Chrome instead of rod's
  download) and `WithWindowSize` (`E2E_WINDOW_SIZE=1280x800`). Headed local
  debugging: `E2E_HEADLESS=false E2E_GPU=true E2E_WINDOW_SIZE=1280x800`.

## [0.35.2] - 2026-09-02

### Features

- **Licensed under Apache 2.0.** `LICENSE` and `NOTICE` added at the repo root;
  copyright FyrmForge Limited. The README already pointed at `LICENSE`.

## [0.35.0] - 2026-08-30

### Features

- **`hamr add skill` — interactive picker and two new skills.** Run with no
  arguments for a huh picker (agents, then skills); `hamr add skill claude`
  stays scriptable with `--skills hamr,qa-loop,pr-publish` (default all). New
  alongside the framework skill: `qa-loop`, an iterative QA test-and-fix loop
  over Playwright + hamr MCP with device profiles, watch-lists and a per-round
  scorecard, installed as `.claude/skills/hamr-qa-loop/`; and `pr-publish`, a
  GitHub PR workflow with a structured body, gist-hosted screenshots and a
  stepped flow GIF, installed as `.claude/skills/hamr-pr-publish/`. The stale
  `qa.md`/`qa-loop.md` files that previously sat undiscoverable inside the
  hamr skill directory are gone (superseded by the `qa-loop` skill).
  `hamr setup`'s skills screen gained the same skill multiselect. New targets
  `codex` and `opencode` install the identical skills to the cross-tool
  standard `.agents/skills/` (shared — picking both writes once; opencode
  also reads `.claude/skills/` natively).

## [0.34.0] - 2026-08-29

### Features

- **`hamr dev --headless` — no TUI, one plain stream on stdout.** For an AI
  agent or CI running the dev server in the background
  (`hamr dev --headless > dev.log &`): hamr's own lines, rule/daemon output
  and `docker compose logs` all go to stdout; no hotkeys, stop with SIGTERM.
  Switches on automatically whenever stdout is not a terminal. `hamr mcp` and
  the `/__hamr/*` endpoints work as before.

- **Dark comfort filter for the proxied site.** A "Dark filter" checkbox in
  the browser dev panel inverts the page (`invert(1) hue-rotate(180deg)`,
  media and hamr's own overlay re-inverted) so a light-mode app is bearable
  to work on. `[dev].dark_filter = true` (or in `.pref.hamr.toml`) sets the
  initial state; the toggle lives in the `hamr dev` process, is kept in sync
  across open tabs over SSE, and is never written back to `hamr.toml`.

## [0.30.0] - 2026-08-20

### Features

- **`hamr add service` — add a new Go binary to an existing project.** A
  stepped wizard (or flags) scaffolds one of four service types — `worker`
  (background loop with graceful shutdown), `api` (JSON server on its own
  port), `html` (templ server reusing the project layout), or `empty` (bare
  `Run()` stub) — as `cmd/<name>/` (main.go + Dockerfile) plus
  `internal/<name>/`, appends a `[[dev.watch]]` rule to `hamr.toml` so `hamr
  dev` builds and runs it alongside the site, and appends `<NAME>_PORT` to
  `.env`/`.env.example` for the HTTP types. `--db`, `--auth`, and `--locale`
  optionally wire the project's repo store, session validation against the
  shared store, and the locale bundle, matching the choices recorded in
  `hamr.toml [options]`.

### Fixes

- **Dev mode no longer caches static assets.** `server.New` mounted
  `middleware.CacheControl(false)` unconditionally, so `.css`/`.js` under
  `/static` were served with `public, max-age=86400` even with
  `WithDevMode(true)`. Dev URLs aren't fingerprinted, so after any rebuild the
  browser kept serving the stale stylesheet for up to a day — pages looked
  broken until a hard refresh. The middleware now receives `s.devMode`: dev
  sends `no-cache, no-store, must-revalidate` on every response; production
  behavior is unchanged. The two static-cache tests asserted the prod headers
  under `WithDevMode(true)` — which is exactly how this slipped through — and
  now run in prod mode, with a new dev-mode test pinning the no-cache header.

## [0.29.0] - 2026-07-31

### Features

- **`templint:ignore` — inline lint suppression for `.templ` files.** A
  deliberate exception no longer forces you to switch a rule `"off"` project-wide:

  ```
  // templint:ignore no-native-form-actions -- GitHub's manifest flow requires a browser form POST
  <form method="post" action={ templ.SafeURL(action) }>
  ```

  The directive lives in a `//` comment and covers the next line, or its own
  line when it trails source content. The rule list is comma-separated and
  optional (bare `// templint:ignore` covers everything); anything after ` -- `
  is a human reason. Because rules anchor their diagnostic to the line a tag
  *opens* on, the directive goes above the `<form`, not above the offending
  attribute inside a multi-line tag. Two non-configurable diagnostics keep
  directives honest: `unknown-rule` (error) for a mistyped rule ID, so a typo
  cannot silently suppress nothing, and `unused-suppression` (warning) for a
  directive that suppressed nothing, so stale ones get cleaned up. A directive
  naming a rule that is switched `"off"` reports neither. See
  [Templint](guide/pkg/templint.md#inline-suppression).

## [0.28.0] - 2026-07-27

### Features

- **`hamr compose` — docker compose with the config `hamr dev` is actually
  using.** When a compose host port is busy, `hamr dev` walks it and records the
  result in `.hamr/compose.<name>.override.yaml`. Anything else calling
  `docker compose -f docker/docker-compose.yaml` merged only the base file, so
  compose saw the running stack as drifted and recreated it on the original
  ports — a hard failure (`Bind for 0.0.0.0:9000 failed: port is already
  allocated`) precisely when the walk was needed. `hamr compose up -d` /
  `down -v` / `exec …` merge what hamr merges; `--name` picks the entry when
  there is more than one; streams and exit code pass through. The scaffold's
  `make docker-up` / `docker-down` / `docker-delete` targets now use it. This is
  the compose-side counterpart to `hamr env`.
  See [CLI reference](guide/cli.md#hamr-compose).

### Fixes

- **Scaffolded projects no longer 500 on their first 404.** `ctx.Get` (and
  `GetAs`) dereferenced the `echo.Context` without a nil check, but components
  legitimately render without a request: `middleware.ErrorPages` builds its page
  from a `func(code int, message string)`, so the scaffold's error page calls
  `@Layout(nil, ...)`. Any accessor the layout used — `GetFlash`, `GetSubject`,
  `GetSubjectID` — then panicked, and Echo's `Recover` turned the intended
  styled 404 into a 500 plus a stack trace in the log, on every miss including
  the `/favicon.ico` browsers fetch unprompted. The accessors now return zero
  values on a nil context; `MustGet`/`MustGetAs` still panic, but say
  `ctx: nil echo.Context for key <name>` instead of dereferencing nil.

- **Postgres healthcheck no longer reports ready mid-initdb.** The scaffold's
  compose healthcheck ran `pg_isready -U postgres`, which probes the unix
  socket. On a fresh volume the postgres entrypoint runs `initdb` against a
  temporary server that listens on the socket only, so the check passed while
  the real server did not yet exist: `wait_ready = true` could be satisfied
  early, and anything that then connected raced the shutdown with
  `FATAL: the database system is shutting down`. Now probes TCP
  (`pg_isready -U postgres -h 127.0.0.1`), which the bootstrap server does not
  listen on. Existing projects: apply the same one-word change to
  `docker/docker-compose.yaml`.

## [0.27.0] - 2026-07-27

### Breaking changes

- **Frontend files consolidated under `frontend/`.** New projects put every
  frontend artifact in one directory instead of scattering four of them across
  the repo root:

  ```
  frontend/
    static/          # was static/
    dist/            # was dist/          (committed, as before)
    css/input.css    # was css/input.css  (tailwind only)
    package.json     # was ./package.json (tailwind only)
    tailwind.config.js
  ```

  Scaffold-level changes that follow from it: `[static].dir`/`dist` in
  `hamr.toml` point at `frontend/`, the Makefile runs npm inside `frontend/`,
  the Dockerfile copies `/app/frontend → /frontend` (container layout now
  mirrors local), CI's compiled-CSS check watches
  `frontend/static/css/output.css`, and `hamr vendor` writes to
  `frontend/static/js/`.

  **Existing projects are unaffected** — nothing reads a hardcoded path. `hamr
  gen static` already followed `[static]`, and `hamr sync --dir` /
  `hamr add skill`'s Alpine probe now read `[static].dir` too instead of
  assuming `static/`. To adopt the layout, move the files and update
  `hamr.toml`:

  ```toml
  [static]
  dir  = "frontend/static"   # was "static"
  dist = "frontend/dist"     # was "dist"
  ```

  Then fix the paths in `tailwind.config.js` `content` (now relative to
  `frontend/`, e.g. `../internal/web/**/*.templ`), the `[[dev.watch]]` rule
  watching `static/**/*`, and your Makefile's npm invocations. `hamr.vendor.json`
  needs no edit: re-vendoring keeps each dep's recorded `out` path, so a project
  on the old layout stays on it until you move the files and update the lock
  yourself.

- **Tailwind is a watch rule, not a daemon.** The scaffold no longer runs
  `npx tailwindcss --watch` as a `[[dev.daemon]]` — that process leaks memory
  over a long session. It's now a `[[dev.watch]]` rule running a one-shot
  `npm run css:build` on `.templ`/`input.css` changes. The `css` npm script and
  the `make css` target are gone; use `make css-build`. Cost: a cold Tailwind
  build per save (~1s in isolation, though it runs concurrently with the Go
  rebuild) instead of the warm watcher's ~40ms.

### Features

- **`hamr setup` — interactive AI-agent setup.** One pass over the decisions
  that were previously a mix of CLI flags and hand-edited TOML: which agents
  (claude/codex/opencode) get the hamr MCP bridge registered, whether the
  gateway is enabled, `deny`/`read`/`write` per `[dev.mcp.access]` area, and
  which agents get the hamr skill installed. Seeded from the project's current
  state, writes only `[dev.mcp]` / `[dev.mcp.access]` in `hamr.toml` (comments
  and every other table untouched) plus the per-agent config `hamr mcp install`
  already wrote. It also upserts a `## hamr MCP` section into `AGENTS.md` and
  `CLAUDE.md` scoped to the granted areas, so agents stop defaulting to the
  manual equivalent (tailing logs, running `make build`, asking what an email
  said); disabling the gateway removes the section again. `--dry-run` previews.
  See [CLI reference](guide/cli.md#hamr-setup).

- **`dir` on watch rules and daemons.** `[[dev.watch]]` and `[[dev.daemon]]`
  accept `dir = "subdir"`, the working directory for `cmd`/`run`, relative to
  the project root (default: the project root). `watch`/`ignore` globs stay
  root-relative, so a rule can watch the whole repo while building inside a
  subdirectory. A `dir` that doesn't exist, isn't a directory, is absolute, or
  resolves outside the project root (symlinks included) fails at config load
  rather than silently running in the wrong place.

## [0.26.1] - 2026-07-27

### Fixes

- **Walked compose ports are now actually published.** When `hamr dev` walked a
  docker-compose host port off a collision (e.g. a second project's postgres
  taking 5432), the generated `.hamr/compose.<name>.override.yaml` tagged the
  `ports:` list with `!override` — but previously used `!reset`, which Compose
  treats as "delete this key", discarding the rewritten bindings. The services
  came up with no published ports at all and the app hit connection-refused on
  the walked port it had been handed via `.env`. Only triggered when a walk
  actually happened. The override is regenerated on every `hamr dev` start, so
  the fix applies with no manual cleanup.

## [0.26.0] - 2026-07-17

### Breaking changes

- **CLI commands flattened.** `hamr locale gen` is now `hamr gen locale` (folded
  under the `gen` group alongside `hamr gen static`); `hamr rename module` is now
  `hamr rename-module`. Update any scripts, `hamr.toml` `cmd =` hooks, and
  Makefiles. Scaffolded projects' Makefiles already use the new names.

### Features

- **`hamr mock-serve` — headless dev mocks.** Runs the mail and Stripe mocks
  standalone (no proxy, TUI, build, or watch) for running in a dedicated
  container in a dev environment. Configured entirely via environment
  variables (no `hamr.toml`): `HAMR_MOCKS` selects which to start,
  `HAMR_MOCK_PORT` carries the app-facing surface (Stripe `/v1/*` + mail
  ingest), and an optional `HAMR_MOCK_UI_PORT` splits the human dashboards
  onto a separately-exposable listener. See [CLI reference](guide/cli.md).

## [0.25.2] - 2026-06-22

### Fixes

- **S3 `Save` accepts non-seekable readers.** Piping an `Open` result (or any
  non-seekable stream) straight into `S3Storage.Save` previously failed with
  "request stream is not seekable" because the AWS signer needs a seekable body
  to hash. `Save` now buffers non-seekable bodies before upload; seekable
  readers (files, `bytes.Reader`, `multipart.File`) still stream directly. The
  buffer is bounded by the new `WithMaxUploadBuffer` option (default 64 MiB) so
  a large non-seekable body fails rather than allocating unbounded memory.

## [0.24.0] - 2026-06-17

Whole-repo code-review remediation across the libraries, dev server, Stripe/mail
mocks, TUI, and CLI. Full diff:
[`v0.23.2...v0.24.0`](https://github.com/FyrmForge/hamr/compare/v0.23.2...v0.24.0).

### ⚠️ Breaking

- **CORS denies by default** when `AllowOrigins` is empty (was Echo's `*`) —
  pass explicit origins if you mount it.
- **`validate.URL` accepts only `http`/`https`** — other schemes now fail.
- **Client IP behind a proxy**: set `WithTrustedProxies` / `TRUSTED_PROXIES` to
  your proxy's CIDR, or `RealIP()` (rate-limit key + audit IP) returns the proxy
  IP. Never `0.0.0.0/0`. See `docs/guide/pkg/server.md`.

### Highlights

- **Security**: trusted-proxy IP extraction (XFF no longer blindly trusted),
  audit-log redaction, CSRF cookie flags, argon2 version check, media size
  bounds + category-scoped serving (S3 backend faults now return `500`, not a
  misleading `404`).
- **Dev server**: fixed quit/shutdown hangs, process-reaping and
  scheduler/port-walk/watcher races, proxy response truncation.
- **Stripe/mail mocks**: concurrency-safe (clone-on-read) and higher fidelity
  (checkout PI+Charge, manual capture, accurate decline/resend).
- **TUI & CLI**: rendering fixes (search/selection/bars/modals/unicode);
  `rename`, `upgrade`, and `localegen` hardening.
