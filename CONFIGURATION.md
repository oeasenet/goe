# GOE Framework Configuration Reference

This document provides a comprehensive reference for all environment variables supported by the GOE framework.

## Configuration Loading

GOE loads configuration from multiple sources in the following order (later sources override earlier ones):

1. `.env` - Base environment file
2. `.local.env` - Local overrides (gitignored)
3. `.{GOE_ENV}.env` - Environment-specific file (e.g., `.prod.env`, `.dev.env`)
4. System environment variables - Highest priority among the loaded sources

Values set in code rank above all of them: `goe.Options.ConfigOverrides`, a
module's options, and `goe.Config().Set`. A string in `ConfigOverrides` is read
exactly as the same text in the environment would be (`"10s"`, `"8080"`,
`"true"`).

### File Format

Environment files use standard `KEY=VALUE` format:

```bash
# Comments start with #
APP_NAME=My Application
HTTP_PORT=8080
DB_PASSWORD="password with spaces"  # a comment may follow the closing quote
# Double quotes may span lines and understand \n \r \t \" \\
JWT_PRIVATE_KEY="-----BEGIN PRIVATE KEY-----
MIIBVQIBADANBgkqhkiG9w0BAQEFAASCAT8wggE7AgEAAkEA
-----END PRIVATE KEY-----"
# Single quotes may span lines and are taken literally
PATTERN='^\d+$'
```

Unquoted values are trimmed. A value whose quotes do not enclose it — the quote
is never closed, or more than a comment follows it, as in `"p@ss"word"` — is
read as files were read before quoting was understood, trimmed and without its
outer quotes, and reported once at startup without its value:
`Env file value has unbalanced quotes; read without its outer quotes` (with
`key`, `file`). Single-quote such a value, or escape its inner double quotes.

A value that does not parse as the type a setting needs — `SHUTDOWN_TIMEOUT=30`
without a unit, `FLAG=yes` for a boolean — still falls back to the default, and
is reported once at startup:
`Config value does not parse; using the default` (with `key`, `value`, `type`).

---

## Core Configuration

### Application Environment

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `GOE_ENV` | string | `dev` | Application environment. Common values: `dev`, `prod`, `production`, `staging`, `test` |
| `APP_NAME` | string | `Goe Application` | Application name used in logging and server headers |
| `APP_VERSION` | string | `1.0.0` | Application version |
| `DISABLE_CONFIG_VALIDATION` | bool | `false` | Skip configuration validation during startup (development only) |
| `STARTUP_TIMEOUT` | duration | `2m` | Bound on the whole start: every module's and hook's OnStart (`goe.Options.StartTimeout`) |

`goe.IsProduction()` reports whether `GOE_ENV` is `prod` or `production` (any case).

---

## HTTP Server (Fiber)

### Configuring in Go code

Every variable in this section has a code equivalent. Pass options through
`goe.Options.HTTP` and they take precedence over the environment:

```go
import (
    "go.oease.dev/goe/v2"
    goehttp "go.oease.dev/goe/v2/core/http"
)

goe.New(goe.Options{
    // Supplying HTTP options enables the module; WithHTTP: true is not needed.
    HTTP: []goehttp.Option{
        goehttp.WithPort(8080),
        goehttp.WithBodyLimit(16 << 20),
        goehttp.WithTrustProxy(true),
        goehttp.WithTrustProxyConfig(fiber.TrustProxyConfig{
            Proxies: []string{"10.0.0.0/8"},
        }),
    },
})
```

**Precedence — code wins, the environment fills the gaps:**

| Layer | Example | Wins over |
|-------|---------|-----------|
| 1. GOE defaults | `BodyLimit` 4MB | — |
| 2. Environment | `FIBER_BODY_LIMIT=8388608` | GOE defaults |
| 3. Options | `goehttp.WithBodyLimit(16 << 20)` | environment and defaults |
| 4. Escape hatches | `goehttp.WithFiberConfig(func(c *fiber.Config) { ... })` | everything, including GOE's own fields |

A field you do not set in code keeps its environment value, so adding options to
an existing application changes nothing else. Options apply in the order given,
so the last write wins.

**Naming rule.** Every field of `fiber.Config` and `fiber.ListenConfig` is
exposed as `With<FieldName>` taking Fiber's own type — read [Fiber's
documentation](https://docs.gofiber.io), prepend `With`, and that is the option.
GOE only invents names where Fiber has no matching field: `WithHost`,
`WithPort`, `WithRequestID`, `WithRequestIDHeader` and `WithHTMLViews`.

**Beyond the environment.** Options also reach `fiber.ListenConfig`, which has no
environment equivalent at all — most importantly TLS:

```go
HTTP: []goehttp.Option{
    goehttp.WithCertFile("/etc/certs/server.crt"),
    goehttp.WithCertKeyFile("/etc/certs/server.key"),
    goehttp.WithTLSMinVersion(tls.VersionTLS13),
},
```

Also available there: `WithAutoCertManager` (ACME), `WithListenerNetwork` for
unix sockets, `WithEnablePrefork`, `WithDisableStartupMessage` and
`WithEnablePrintRoutes`.

**Escape hatch.** Four `fiber.Config` fields and two `fiber.ListenConfig` fields
are intentionally not wrapped — Fiber's `Services` lifecycle (GOE uses fx
modules), `RegexHandler`, and `GracefulContext`/`ShutdownTimeout` (GOE's
shutdown manager owns those; use `goe.Options.ShutdownTimeout` and
`DrainTimeout`). Reach them, and anything a future Fiber release adds, directly:

```go
goehttp.WithFiberConfig(func(c *fiber.Config) {
    c.RegexHandler = myEngine
}),
```

Hooks run last and always win — including over fields GOE's own features depend
on. Disabling `PassLocalsToContext` breaks `http.WithReqCtx`, and clearing
`StructValidator` disables `Bind` validation. GOE logs a warning naming the field
and the affected feature, but does not override the choice. Use
`WithErrorHandler` and `WithStructValidator` to *replace* those rather than clear
them.

**Errors fail fast.** An invalid option (`WithPort(70000)`), or an invalid
combination (`WithTrustProxyConfig` without `WithTrustProxy(true)`,
`WithCertFile` without `WithCertKeyFile`), aborts startup with every problem
listed at once. When that happens no option is applied at all, so a
half-configured server is never served.

### Request validation

GOE installs a `fiber.StructValidator` on the app, so `validate` struct tags are
enforced by `Ctx.Bind` with no setup:

```go
type Person struct {
    Name string `json:"name" validate:"required"`
    Age  int    `json:"age"  validate:"gte=18,lte=60"`
}

app.Post("/people", func(c fiber.Ctx) error {
    p := new(Person)
    if err := c.Bind().JSON(p); err != nil {
        return err // parsed AND validated
    }
    return c.JSON(p)
})
```

This matters because Fiber ships no validator of its own — it defines the
one-method `StructValidator` interface and calls it from every binding, but with
the field unset `Bind` parses the body and skips validation *silently*. GOE fills
it in. See [Fiber's validation guide](https://docs.gofiber.io/guide/validation).
`Bind` is the only validation path — there is no separate validator service to
inject or call.

`Bind` covers `JSON`, `Query`, `URI`, `Form`, `Header`, `Cookie`, `XML`, `CBOR`
and `MsgPack`. It only validates struct destinations; binding into a map skips the
validator. Use `c.Bind().SkipValidation()` to parse without validating.

**What the bundled validator gives you:**

- **json field names.** Failures are reported under the json tag (`email`, not
  `Email`), because that is the name the client sent.
- **Bundled rules** beyond go-playground's built-ins: `phone` (10-15 chars,
  digits with `+`, `-`, spaces), `username` (3-30 chars, alphanumeric and
  underscore) and `strong_password` (8+ chars with upper, lower, digit and
  special). Re-register a tag via `WithValidatorSetup` to replace its rule.
- **Client errors render as client errors.** `return err` after a failed
  `Bind` produces a **400** whose message *is* the failed rule's message —
  one error at a time, in field declaration order, ready to show to a user.
  The same message feeds the error page for browsers and `format=text`.
  Malformed bodies and unconvertible parameters (Fiber's `*BindError`) are
  400s too. Submitted values are never echoed back, so failed password rules
  do not leak secrets.

```json
{
  "message": "age must be greater than or equal to 18"
}
```

To render failures differently — every field at once, a custom envelope —
catch the typed error; `Fields` carries field, tag, param and message for
each failed rule:

```go
if err := c.Bind().JSON(&req); err != nil {
    var ve *goehttp.ValidationError
    if errors.As(err, &ve) {
        return c.Status(fiber.StatusBadRequest).JSON(myErrorShape(ve.Fields))
    }
    return err
}
```

**Adding a rule** — when the defaults are fine but you need one more:

```go
goe.New(goe.Options{
    HTTP: []goehttp.Option{
        goehttp.WithValidatorSetup(func(v *validator.Validate) error {
            return v.RegisterValidation("slug", isSlug)
        }),
    },
})
```

Setups run in order during kernel construction, so rules exist before the first
request. Returning an error aborts startup.

**Replacing it entirely** — a different library, or custom behaviour:

```go
goehttp.WithStructValidator(myValidator) // implements Validate(any) error
```

Combining the two is rejected at startup, since a setup for the bundled validator
cannot apply to a replacement.

### Basic Settings

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `HTTP_HOST` | string | `0.0.0.0` | HTTP server bind address |
| `HTTP_PORT` | int | `8080` | HTTP server port |
| `HTTP_READ_TIMEOUT` | duration | `10s` | Maximum duration for reading the entire request |
| `HTTP_WRITE_TIMEOUT` | duration | `10s` | Maximum duration for writing the response |
| `HTTP_IDLE_TIMEOUT` | duration | `30s` | Maximum idle time for keep-alive connections |
| `HTTP_REQUEST_ID` | bool | `true` | Register the request-id middleware (reuses an upstream id, generates one when absent, echoes the response header). Set `false` to disable and use your own. |
| `HTTP_REQUEST_ID_HEADER` | string | `X-Request-ID` | Header used to read/set the request id. |
| `HTTP_REQUEST_ID_TRUST_INBOUND` | bool | `true` | Reuse a request id the client sent. Set `false` where clients are not trusted: every request then gets a generated id (`WithRequestIDTrustInbound`). |
| `HTTP_ACCESS_LOG_REDACT_QUERY` | []string | see below | Query parameters whose values the access log records as `REDACTED` (comma-separated, case-insensitive). Set empty to redact nothing (`WithAccessLogRedactQuery`). |
| `HTTP_ALLOW_DOT_SEGMENTS` | bool | `false` | Let requests through whose raw path has `.` or `..` segments; they are answered 400 by default (`WithAllowDotSegments`). See [Request guard](#request-guard). |
| `HTTP_STRICT_BODY_LIMIT` | bool | `false` | Make `FIBER_BODY_LIMIT` hold while request bodies stream (`WithStrictBodyLimit`). See [Request guard](#request-guard). |

### Fiber-Specific Settings

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `FIBER_SERVER_HEADER` | string | `Goe` | Value of the `Server` response header |
| `FIBER_STRICT_ROUTING` | bool | `false` | Enable strict routing (`/foo` != `/foo/`) |
| `FIBER_CASE_SENSITIVE` | bool | `false` | Enable case-sensitive routing |
| `FIBER_SKIP_UNMATCHED_ROUTES` | bool | `false` | Answer unmatched requests with 404/405 before the middleware chain (skipped requests bypass catch-all handlers, access log, and metrics) |
| `FIBER_DISABLE_FLASH_MESSAGES` | bool | `false` | Turn off redirect flash messages (`Redirect().With`/`WithInput`) and skip the per-request scan for the `fiber_flash` cookie; safe for APIs whose clients are not browsers |
| `FIBER_IMMUTABLE` | bool | `false` | Enable immutable context values |
| `FIBER_UNESCAPE_PATH` | bool | `false` | Decode every escape in the path, `%2F` included, before routing. Dot segments and escaped unreserved characters are always normalized |
| `FIBER_BODY_LIMIT` | int | `4194304` | Maximum allowed request body size in bytes (default: 4MB). Must be positive: Fiber has no unlimited setting. **While bodies stream (the default) Fiber reads past it** — set `HTTP_STRICT_BODY_LIMIT=true` to enforce it |
| `FIBER_STREAM_REQUEST_BODY` | bool | `true` | Stream request body to reduce memory usage |
| `FIBER_CONCURRENCY` | int | `262144` | Maximum number of concurrent connections |
| `FIBER_PROXY_HEADER` | string | `X-Forwarded-For` | Header used to obtain client IP; only consulted when trusted proxies are enabled |
| `FIBER_REDUCE_MEMORY` | bool | `false` | Reduce memory usage at the cost of performance |
| `FIBER_ENABLE_IP_VALIDATION` | bool | `true` | Validate proxy-header IPs and walk past trusted hops instead of returning the raw header |

### Trust Proxy Settings

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `FIBER_TRUST_PROXY` | bool | `false` | Enable trusted proxy mode. On its own, without trusted proxies, it trusts nobody: forwarded headers are ignored from every peer — a hardening setting |
| `FIBER_TRUST_PROXIES` | []string | - | Comma-separated list of trusted proxy IPs/CIDRs |
| `FIBER_TRUST_LINK_LOCAL` | bool | `true` | Trust link-local addresses when `FIBER_TRUST_PROXY` is enabled |
| `FIBER_TRUST_LOOPBACK` | bool | `true` | Trust loopback addresses when `FIBER_TRUST_PROXY` is enabled |
| `FIBER_TRUST_PRIVATE` | bool | `true` | Trust private network addresses when `FIBER_TRUST_PROXY` is enabled |

### Trusting a CDN's edge IPs

Behind a CDN, every request arrives from an edge node, so the client address is in
a forwarded header rather than the socket. Fiber only honours that header for hops
you have declared trustworthy — otherwise anyone could forge it. The optional
`cdntrust` package fetches those ranges from each provider's published source:

```go
import "go.oease.dev/goe/v2/cdntrust"

ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
defer cancel()

cdnOpts, err := cdntrust.Options(ctx, cdntrust.Cloudflare, cdntrust.Fastly)
if err != nil {
    log.Fatalf("cdn trust: %v", err) // do not start with an unknown trust set
}

goe.New(goe.Options{
    HTTP: append(cdnOpts,
        goehttp.WithPort(8080),
        goehttp.WithProxyHeader("CF-Connecting-IP"), // Cloudflare's client header
    ),
})
```

Supported providers: `cdntrust.Cloudflare`, `cdntrust.Fastly`, `cdntrust.BunnyCDN`
(Cloudflare and Fastly publish CIDR blocks; Bunny publishes several hundred
individual edge addresses, which Fiber accepts equally).

**It fetches once, at boot, and can stop the app from starting.** Transient
failures — network errors, 5xx, 429 — are retried with backoff (3 attempts); a
provider that still fails returns an error, and the expected response is to abort
startup: booting with an unknown trust set means either ignoring the forwarded
header entirely or trusting the wrong hops. There is no background refresh, so
redeploy periodically to pick up provider changes.

To survive a provider outage at deploy time, keep a last-known-good snapshot:

```go
cfg, err := cdntrust.Load(ctx, cdntrust.Config{
    Providers:    []cdntrust.Provider{cdntrust.BunnyCDN, cdntrust.Cloudflare},
    SnapshotFile: "/data/cdntrust.json", // persistent volume
})
if err != nil {
    log.Fatalf("cdn trust: %v", err)
}
goe.New(goe.Options{HTTP: []goehttp.Option{
    goehttp.WithTrustProxy(true), goehttp.WithTrustProxyConfig(cfg),
}})
```

The snapshot is rewritten after every fetch in which all providers succeeded.
When a provider still fails after its retries, its ranges come from the snapshot,
with a warning (logged through `slog.Default()` unless `Config.Logger` is set). A
provider the snapshot does not cover still fails the call.

The package is genuinely optional: nothing in GOE imports it, so neither the code
nor the network calls exist in your binary unless you use it. It adds no
dependency beyond what GOE already requires.

Only the CDN ranges are trusted. `LinkLocal`, `Loopback`, `Private` and
`UnixSocket` are deliberately left off — trusting a private range alongside the
CDN would let anything inside your network forge a client address. Set those
fields yourself if your topology needs them.

See [examples/07-cdn-trusted-proxy](examples/07-cdn-trusted-proxy/).

### Request guard

GOE answers some requests before your routes see them (after the access log, so
they are logged with their status):

- **Dot segments.** A raw path with a `.` or `..` segment — percent-encoded dots
  and slashes included — is answered 400. Browsers never send these. Since Fiber
  v3.6, `c.Path()` is normalized while `c.OriginalURL()` stays raw, so code that
  routes or authorizes on one and forwards the other (a proxy) could be steered
  onto another route. `HTTP_ALLOW_DOT_SEGMENTS=true` turns this off; a proxy
  should forward `c.Path()` and the query, not `c.OriginalURL()`.
- **Body limits (opt-in).** GOE streams request bodies by default, and then
  Fiber reads past `FIBER_BODY_LIMIT`; a multipart upload is even parsed to
  temporary files before any handler could refuse it. With
  `HTTP_STRICT_BODY_LIMIT=true` (`goehttp.WithStrictBodyLimit(true)`), a declared
  `Content-Length` over the limit is answered 413 before the body is read and the
  connection is closed, a chunked body is capped (a handler that fails past the
  cap gets 413), and multipart forms are parsed when a handler asks for them.

Per-path limits and read timeouts — larger or slower uploads — turn strict
limits on as well:

```go
goehttp.WithBodyLimit(4 << 20),
goehttp.WithRouteLimits("/api/files", goehttp.RouteLimits{
    BodyLimit:   250 << 20,       // bytes
    ReadTimeout: 10 * time.Minute, // from the start of the request
}),
```

Prefixes match whole segments on the normalized path (`/api/files` covers
`/api/files/x`, not `/api/filesx`); the longest matching prefix wins.

### Streaming responses (SSE)

fasthttp applies `HTTP_WRITE_TIMEOUT` (10s) once to the whole response, so a
Server-Sent Events or proxied LLM stream longer than that is cut mid-way, and a
handler's context is never cancelled, so it learns neither that the client left
nor that the server is stopping. Use the stream helpers instead of raising the
write timeout for every route:

```go
app.Get("/events", goehttp.SSE(func(c fiber.Ctx, s *goehttp.EventStream) error {
    // s.Context() is cancelled when the client leaves (cause goehttp.ErrClientGone)
    // or the application starts stopping (goehttp.ErrServerStopping).
    for token := range llm.Stream(s.Context(), prompt(c)) {
        if err := s.Send(goehttp.Event{ID: token.ID, Data: token.Text}); err != nil {
            return err
        }
    }
    return nil
}))

// A raw stream, e.g. proxying an upstream body:
app.Get("/proxy", func(c fiber.Ctx) error {
    c.Set(fiber.HeaderContentType, "text/event-stream")
    return goehttp.SendStream(c, func(w *goehttp.StreamWriter) error {
        return copyUpstream(w.Context(), w) // Write + Flush
    })
})
```

- Every write gets the write timeout (`goehttp.WithStreamWriteTimeout`,
  default `HTTP_WRITE_TIMEOUT`): a stream lasts as long as it keeps writing.
- SSE sends a heartbeat comment every 15s (`goehttp.WithHeartbeat`), which keeps
  proxies from closing quiet streams and detects clients that left.
- When the application starts stopping, the context is cancelled; once the
  handler returns, SSE sends `retry: 1000` (`goehttp.WithReconnectDelay`) and
  ends the response. Browsers reconnect with `Last-Event-ID`
  (`s.LastEventID()`), to another instance.
- `Send` may be called from several goroutines. A panic in the handler is
  recovered and logged. One line, `Stream ended`, records `route`,
  `duration_ms`, `bytes`, `events` and `outcome` (`completed`, `client_gone`,
  `server_stopping`, `error`); with metrics enabled, streams are also counted.

### Access log

One line per request under module `access` (2xx/3xx Info, 4xx Warn, 5xx Error).
Values of sensitive query parameters are recorded as `REDACTED` — by default
`access_token`, `api_key`, `apikey`, `auth`, `code`, `id_token`, `key`,
`password`, `refresh_token`, `secret`, `sig`, `signature`, `token`
(`HTTP_ACCESS_LOG_REDACT_QUERY` / `WithAccessLogRedactQuery` replace the list).
`WithAccessLogURL(func(fiber.Ctx) string)` replaces the recorded `url` entirely and
`WithAccessLogSkip(func(fiber.Ctx) bool)` leaves requests out. Lines with status
500 and above carry the handler's `error`; a panicking handler is logged as a 500
and with `Request panicked` (stack, `request_id`, `route`) at Error.

`goehttp.NewValidator()` returns the request validator GOE installs, for tests of
payload types and validation outside a request.

### View Engine Settings

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `VIEWS_ENGINE` | string | - | Template engine to use (currently only `html` is supported) |
| `VIEWS_ROOT` | string | `./views` | Directory containing view templates |
| `VIEWS_EXT` | string | `.gohtml` | File extension for view templates |
| `VIEWS_LAYOUT` | string | - | Default layout template name |

---

## Logging

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `LOG_LEVEL` | string | `info` | Global log level (baseline for every module): `debug`, `info`, `warn`, `error` |
| `LOG_FORMAT` | string | `text` | Log format: `text` (console) or `json` |
| `OEASE_ENV` | string | - | With `LOG_FORMAT=json`, the `env` field on every line (falls back to `GOE_ENV`). `service` comes from `APP_NAME` and `version` from `APP_VERSION` (or `log.WithVersion`); unset values are left out |
| `LOG_OUTPUT` | []string | `console` | Comma-separated outputs: `console` (or `stdout`), `stderr`, `file` (writes `app.log` in the working directory; when it cannot be opened, as on a read-only filesystem, logs go to the console with one warning). An unknown value logs to the console, with a warning naming it |
| `LOG_CALLER` | bool | `false` | Include caller information in logs |
| `LOG_STACKTRACE` | bool | `false` | Include stack traces for error logs |
| `LOG_MODULE_LEVELS` | string | `""` | Per-module level overrides, comma-separated `module:level` pairs (e.g. `gorm:warn,job:debug`). Overrides `LOG_LEVEL` for those modules, up or down. |

**Module defaults.** The `fx` module (Uber Fx dependency injection) defaults to
`warn` rather than following `LOG_LEVEL`. Fx logs one line per constructor
supplied, provided, decorated and run, plus every lifecycle hook — dozens of
lines of graph detail that previously buried your own output whenever
`LOG_LEVEL=debug` was set. Provide and invoke *failures* are still logged. Set
`LOG_MODULE_LEVELS=fx:debug` to see the wiring when diagnosing injection itself.

**Per-module logging.** `LOG_LEVEL` sets the global baseline; `LOG_MODULE_LEVELS`
adjusts individual modules. Valid levels: `debug`, `info`, `warn`, `error`. Module
names: `log`, `app`, `db`, `gorm`, `mongo`, `mongo-migrate`, `cache`, `lock`,
`job`, `http`, `access`, `health`, `metrics`, `otel`. The `access` module is the
per-request HTTP log (2xx/3xx at Info, 4xx at Warn, 5xx at Error), so `access:warn`
shows only failing requests. Invalid entries are ignored with a startup warning.

```bash
LOG_MODULE_LEVELS=job:debug              # debug only the job module
LOG_LEVEL=debug
LOG_MODULE_LEVELS=gorm:warn,access:warn  # debug everything except GORM and access
```

**What lands where (default `info`):** module **started / stopped / failed**, the HTTP
listen address, "database connected", migrations applied, and graceful shutdown stay at
**Info**. Per-request, per-query, and per-job detail is at **Debug** (opt in per module).
Recoverable issues (slow SQL with `DB_LOG_MODE`, job retries) are **Warn**; failures are **Error**.

**HTTP access log** (`access` module): one line per request with fields `method`, `status`,
`route`, `host`, `latency`, `duration_ms`, `ip`, `url` (sensitive query values redacted),
`request_id`, `bytesSent` (`streamed: true` instead for a streamed body), `trace_id` when a span
is active, and `error` on 5xx lines; see [Access log](#access-log). The
`/.well-known/{liveness,readiness,health}` URIs are skipped. Status maps to level: 2xx/3xx → Info,
4xx → Warn, 5xx → Error.

**Request-scoped logging.** In a handler, `log := http.WithReqCtx(c)` (alias `http.GetLogger(c)`)
returns the app logger enriched with `request_id` (reused from an upstream `X-Request-ID` or the
configured header) and `trace_id`/`span_id` when a span is active — so every line you log is
correlated to the request and its trace.

To see SQL or MongoDB commands, enable `DB_LOG_MODE` / `MONGO_DEBUG` — they surface under the
`gorm` / `mongo` module tags (e.g. `LOG_MODULE_LEVELS=gorm:debug`).

---

## Database (GORM)

GOE supports multiple database connections. The default connection uses `DB_*` prefix, while named connections use `DB_{NAME}_*` prefix (e.g., `DB_REPLICA_HOST`).

### Connection Management

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `DB_CONNECTION` | string | `default` | Name of the default database connection |
| `DB_CONNECTIONS` | string | - | Comma-separated list of additional connection names |

### Connection Settings

For each connection, use the prefix `DB_` (default) or `DB_{NAME}_` (named connection).

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `DB_DRIVER` | string | **required** | Database driver: `mysql`, `postgres`, `pgsql`, `postgresql`, `sqlite`, `sqlite3`, `sqlserver`, `mssql` |
| `DB_HOST` | string | **required*** | Database host (not required for SQLite) |
| `DB_PORT` | string | driver-specific | Database port (MySQL: 3306, PostgreSQL: 5432, SQLServer: 1433) |
| `DB_DATABASE` | string | **required*** | Database name or SQLite file path (SQLite defaults to `:memory:`, which always uses a single connection: the pool settings below do not apply to it) |
| `DB_USERNAME` | string | - | Database username |
| `DB_PASSWORD` | string | - | Database password, as it is: GOE escapes it for the driver, so do not percent-encode it |
| `DB_DSN` | string | - | Direct DSN string (overrides individual settings) |

### Driver-Specific Settings

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `DB_CHARSET` | string | `utf8mb4` | Character set (MySQL) |
| `DB_TIMEZONE` | string | `Local`/`UTC` | Timezone (MySQL uses `Local`, PostgreSQL uses `UTC`). A zone name such as `Asia/Shanghai` is given as it is |
| `DB_SSLMODE` | string | `disable` | SSL mode: `disable`, `require`, `verify-ca`, `verify-full` (PostgreSQL) |
| `DB_ENCRYPT` | string | `disable` | Encryption mode (SQL Server) |
| `DB_TRUST_SERVER_CERTIFICATE` | string | - | Trust server certificate (SQL Server) |

### Connection Pool Settings

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `DB_MAX_IDLE_CONNS` | int | `10` | Maximum idle connections in pool |
| `DB_MAX_OPEN_CONNS` | int | `100` | Maximum open connections |
| `DB_CONN_MAX_LIFETIME` | duration | - | Maximum connection lifetime |
| `DB_CONN_MAX_IDLE_TIME` | duration | - | Maximum idle time for connections |

### GORM Settings

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `DB_LOG_MODE` | bool | `false` | Enable GORM SQL logging under the `gorm` log module: queries at Debug, queries slower than 200ms at Warn, failed statements at Error. Off, nothing is logged about statements and a failure only reaches the caller. OR'd with per-connection `DB_{NAME}_LOG_MODE`. |
| `DB_IGNORE_RECORD_NOT_FOUND_ERROR` | bool | `false` | Leave statements that found no record out of the query log. Such a statement is never logged as an error |
| `DB_DISABLE_FOREIGN_KEY_CONSTRAINT_WHEN_MIGRATING` | bool | `false` | Disable FK constraints during migration |

### Auto-Migration

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `DB_AUTO_MIGRATE` | bool | `false` | Enable auto-migration for default connection |
| `DB_AUTO_MIGRATE_ANY` | bool | `false` | Enable auto-migration for all connections |
| `DB_{NAME}_AUTO_MIGRATE` | bool | `false` | Enable auto-migration for named connection |

---

## MongoDB

GOE manages a single MongoDB connection. Enable with `WithMongoDB: true` or by passing MongoDB options. Applications needing a second data source construct their own `mongo.Client` via the driver.

### Configuring in Go code

Every `MONGO_*` variable below — except the URI and credentials — has a code
equivalent. Pass options through `goe.Options.MongoDB` (which also enables the
module) and they take precedence over the environment:

```go
import goemongo "go.oease.dev/goe/v2/core/mongodb"

goe.New(goe.Options{
    MongoDB: []goemongo.Option{
        goemongo.WithDatabase("myapp"),
        goemongo.WithMaxPoolSize(50),
    },
})
```

The naming rule is mechanical: the environment key with the `MONGO_` prefix
dropped (`MONGO_MAX_POOL_SIZE` → `WithMaxPoolSize`). `WithCommandMonitor`
installs a custom `*event.CommandMonitor` — a live object with no environment
equivalent — and wins over the `MONGO_DEBUG` monitor. An invalid option
discards every option and fails startup validation with all problems listed
at once.

**Credentials stay in the environment.** `MONGO_URI` (which can embed
`user:pass`), `MONGO_USERNAME` and `MONGO_PASSWORD` have no option — secrets
never belong in source. They compose with code: options tune databases and
pools while the environment supplies the URI and its credentials.

### Connection Settings

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `MONGO_URI` | string | **required** | MongoDB connection URI (e.g., `mongodb://localhost:27017`). Environment-only |
| `MONGO_DB_NAME` | string | **required** | Database name |
| `MONGO_USERNAME` | string | - | Username. Environment-only; applies to a URI that embeds no userinfo. An `authSource` or `authMechanism` in that URI applies to it |
| `MONGO_PASSWORD` | string | - | Password. Environment-only; applies to a URI that embeds no userinfo |
| `MONGO_MIN_POOL_SIZE` | int | - | Minimum connection pool size |
| `MONGO_MAX_POOL_SIZE` | int | - | Maximum connection pool size |
| `MONGO_MAX_CONN_IDLE_TIME` | duration | - | Maximum idle time for connections |
| `MONGO_PING_TIMEOUT` | duration | `5s` | Startup reachability ping timeout |
| `MONGO_DEBUG` | bool | `false` | Log MongoDB commands via a command monitor (under the `mongo` log module) |

> Credentials embedded in `MONGO_URI` win over `MONGO_USERNAME`/`MONGO_PASSWORD`; the separate
> variables fill in whenever the URI carries none.
>
> **Behaviour change:** startup now verifies the connection with a ping (bounded by
> `MONGO_PING_TIMEOUT`) and **fails fast** when MongoDB is unreachable. Earlier releases logged
> the failure and continued with a nil database, deferring the crash to the first
> `Col()`/`DB()` call inside a handler.

---

## MongoDB Migrations

MongoDB migrations provide schema versioning, distributed locking, and automatic document-level versioning. Enable with `WithMigrate: true` (requires `WithMongoDB: true`), or by passing migrate options — which imply both modules.

### Configuring in Go code

Every `MONGODB_MIGRATE_*` variable below has a code equivalent. Pass options
through `goe.Options.Migrate` (which also enables MongoDB and migrations) and
they take precedence over the environment:

```go
import "go.oease.dev/goe/v2/core/mongodb/migrate"

goe.New(goe.Options{
    Migrate: []migrate.Option{
        migrate.WithAutoMigrate(true),
        migrate.WithCollection("_migrations"),
        migrate.WithVersionScheme("timestamp"),
    },
})
```

The naming rule is mechanical: every field of `migrate.Config` is exposed as
`With<FieldName>` (`MONGODB_MIGRATE_LOCK_TIMEOUT` → `WithLockTimeout`,
`MONGODB_MIGRATE_DRY_RUN` → `WithDryRunByDefault`). Options validate strictly
— `WithVersionScheme` accepts only `sequential` or `timestamp` — and an
invalid option aborts startup inside `goe.New` with every problem listed at
once. These are module options; the lower-level `MigratorOption` family
(`WithLogger`, `WithConfig`, `WithDryRun`, `WithHostname`) still configures a
hand-built `Migrator` as before.

### Migration Settings

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `MONGODB_MIGRATE_COLLECTION` | string | `_goe_migrations` | Collection name for tracking migration state |
| `MONGODB_MIGRATE_TIMEOUT` | duration | `5m` | Maximum duration for a single migration execution |
| `MONGODB_MIGRATE_LOCK_TIMEOUT` | duration | `30m` | How long the migration lock stays valid without a heartbeat. It does not limit how long migrations run; an instance that stops refreshing loses the lock after it |
| `MONGODB_MIGRATE_LOCK_HEARTBEAT` | duration | `30s` | Interval for lock heartbeat updates. Must be shorter than the lock timeout, or the module does not start |
| `MONGODB_MIGRATE_USE_TRANSACTIONS` | bool | `true` | Whether `Migrator.RunInTransaction` opens a transaction (it needs a replica set; set `false` on a standalone server). Migrations are not wrapped in one automatically: call `RunInTransaction` where the work needs it |
| `MONGODB_MIGRATE_VERIFY_CHECKSUMS` | bool | `true` | Verify migration checksums on startup to detect modifications |
| `MONGODB_MIGRATE_AUTO` | bool | `false` | Automatically run pending migrations on application start |
| `MONGODB_MIGRATE_SCHEMA_VERSION_FIELD` | string | `_goe_sv` | Field the schema-version helpers (`SetSchemaVersion`, `BumpSchemaVersion`, field helpers with `WithSchemaVersion`) write and read when the migrator runs them |
| `MONGODB_MIGRATE_DRY_RUN` | bool | `false` | Enable dry-run mode by default (preview without applying) |

---

## Job System (Background Processing)

The job system provides Redis-backed background job processing with scheduling, retries, and dead letter queues. Enable with `WithJob: true` or by passing job options.

### Configuring in Go code

Every `JOB_*` variable below — except the connection URL and credentials — has a
code equivalent. Pass options through `goe.Options.Job` (which also enables the
module) and they take precedence over the environment; anything left unset keeps
its environment value:

```go
import goejob "go.oease.dev/goe/v2/core/job"

goe.New(goe.Options{
    Job: []goejob.Option{
        goejob.WithRedisHosts("redis.internal:6379"),
        goejob.WithConcurrency(10),
        goejob.WithDefaultQueue("critical"),
        goejob.WithDLQTTL(48 * time.Hour),
    },
})
```

The naming rule is mechanical: every field of `job.Config` is exposed as
`With<FieldName>` (`JOB_CONCURRENCY` → `WithConcurrency`). Options apply
in the order given; an invalid option aborts startup inside `goe.New` with every
problem listed at once, before any Redis connection is attempted.

**Credentials stay in the environment.** `JOB_REDIS_URL` (which can embed
`user:pass`), `JOB_REDIS_USERNAME` and `JOB_REDIS_PASSWORD` have no option on
purpose — secrets never belong in source. They compose with code: an endpoint
chosen with `WithRedisHosts` still authenticates with the environment's
username and password.

### Redis Connection

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `JOB_REDIS_URL` | string | - | Redis connection URL (e.g., `redis://localhost:6379/0`). Environment-only; takes priority over hosts |
| `JOB_REDIS_HOSTS` | []string | `localhost:6379` | Comma-separated Redis hosts (fallback if URL not provided) |
| `JOB_REDIS_USERNAME` | string | - | Redis username. Environment-only; applies to hosts **and** to a URL that embeds no userinfo |
| `JOB_REDIS_PASSWORD` | string | - | Redis password. Environment-only; applies to hosts **and** to a URL that embeds no userinfo |
| `JOB_REDIS_DB` | int | `0` | Redis database number |
| `JOB_REDIS_POOL_SIZE` | int | `10` | Redis connection pool size |
| `JOB_REDIS_ADDR` | string | - | **Deprecated**: Use `JOB_REDIS_URL` or `JOB_REDIS_HOSTS` |

> Credentials embedded in `JOB_REDIS_URL` win over `JOB_REDIS_USERNAME`/`JOB_REDIS_PASSWORD`.
> A credential-free URL plus the separate credential variables now works — earlier releases
> silently ignored the separate variables whenever a URL was set.

### Worker Settings

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `JOB_CONCURRENCY` | int | `5` | Number of concurrent workers per queue |
| `JOB_POLL_INTERVAL` | duration | `1s` | How often to poll for new jobs |
| `JOB_SHUTDOWN_TIMEOUT` | duration | `30s` | How long running jobs get to finish at shutdown. Then their context is cancelled, and a handler that honours it is retried like any failure; one that runs on is recovered by another instance once its lease expires |
| `JOB_HEARTBEAT_INTERVAL` | duration | `15s` | How often the leases of running jobs are renewed and abandoned jobs taken back. A job whose lease went three intervals without renewal (its process died) runs again on any instance serving its queue |
| `JOB_KEY_PREFIX` | string | `goe:job:` | Prefix for all job-related Redis keys |

### Job Settings

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `JOB_DEFAULT_QUEUE` | string | `default` | Default queue name |
| `JOB_QUEUES` | []string | - | Comma-separated queues this instance serves from start, besides the default queue (`job.WithQueues`). An undeclared queue is served only once this process dispatches to it or registers a schedule on it, so declare the queues of an instance that only consumes |
| `JOB_DEFAULT_MAX_ATTEMPTS` | int | `3` | Default maximum retry attempts |
| `JOB_DEFAULT_TIMEOUT` | duration | `30m` | Default job execution timeout |
| `JOB_RETRY_BACKOFF` | duration | `1s` | Initial retry backoff duration |
| `JOB_MAX_RETRY_BACKOFF` | duration | `5m` | Maximum retry backoff duration |
| `JOB_RETRY_BACKOFF_FACTOR` | float | `2.0` | Retry backoff multiplier |
| `JOB_DEFAULT_UNIQUE_TTL` | duration | `1h` | Default TTL for job uniqueness |

### Scheduler Settings

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `JOB_SCHEDULER_ENABLED` | bool | `true` | Enable the job scheduler |
| `JOB_SCHEDULER_INTERVAL` | duration | `1s` | How often each instance checks its schedules. Every instance checks; an occurrence is claimed atomically, so it is dispatched once |

### Dead Letter Queue

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `JOB_DLQ_ENABLED` | bool | `true` | Enable dead letter queue for failed jobs |
| `JOB_DLQ_TTL` | duration | `168h` | How long to keep jobs in DLQ (default: 7 days) |
| `JOB_DLQ_MAX_LEN` | int | `1000` | Newest entries each queue's DLQ keeps; older ones are dropped |

### Retention

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `JOB_RETENTION` | duration | `168h` | How long a completed, failed or cancelled job's record is kept. A pending, scheduled or running job's record never expires |

### Metrics

| Variable | Type | Default | Description |
|----------|------|---------|-------------|

---

## Cache

### Configuring in Go code

Every `CACHE_*` variable below — except the connection URL and credentials —
has a code equivalent. Pass options through `goe.Options.Cache` (which also
enables the module) and they take precedence over the environment:

```go
import goecache "go.oease.dev/goe/v2/core/cache"

goe.New(goe.Options{
    Cache: []goecache.Option{
        goecache.WithDriver("redis"),
        goecache.WithTTL(30 * time.Minute),
        goecache.WithRedisHost("redis.internal"),
    },
})
```

The naming rule is mechanical: the environment key with the `CACHE_` prefix
dropped (`CACHE_REDIS_POOL_SIZE` → `WithRedisPoolSize`). Under the hood
options become a configuration overlay, so custom drivers registered through
`WithCustomDriver` read code-configured values exactly as they read
environment variables. An invalid option discards every option and fails
startup validation with all problems listed at once.

**Credentials stay in the environment.** `CACHE_REDIS_URL` (which can embed
`user:pass`), `CACHE_REDIS_USERNAME` and `CACHE_REDIS_PASSWORD` have no option
on purpose — secrets never belong in source. They compose with code: an
endpoint chosen with `WithRedisHost` still authenticates with the environment's
username and password.

### General Settings

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `CACHE_DRIVER` | string | `memory` | Cache backend: `memory`, `redis`, `badger`, `bbolt`, or a custom driver registered with `cache.WithCustomDriver`. Unregistered values are rejected at startup |
| `CACHE_PREFIX` | string | `{APP_NAME}` | Prefix for all cache keys (`<prefix>:<key>`). Falls back to `APP_NAME` when that is set; with neither set there is no prefix. On redis, `Flush()` deletes only the keys under the prefix, and with no prefix it empties the whole Redis database, so set one when the database is shared with jobs or locks |
| `CACHE_TTL` | duration | - | Default TTL, applied when a caller passes `ttl == 0` to `Set`/`Add`/`Remember`. Unset means `ttl == 0` stores without expiration |

> **Removed in v2.5:** multi-store support. `CACHE_STORE` and per-store
> `CACHE_{name}_DRIVER` keys now fail startup validation with a migration
> message — set `CACHE_DRIVER` instead. See [MIGRATION.md](MIGRATION.md).

### Memory Driver

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `CACHE_MEMORY_GC_INTERVAL` | duration | `10s` | Garbage collection interval |

### Redis Driver

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `CACHE_REDIS_URL` | string | - | Redis connection URL (overrides individual settings). Environment-only |
| `CACHE_REDIS_HOST` | string | `127.0.0.1` | Redis host |
| `CACHE_REDIS_PORT` | int | `6379` | Redis port |
| `CACHE_REDIS_USERNAME` | string | - | Redis username (Redis 6+). Environment-only; applies to host/port **and** to a URL that embeds no userinfo |
| `CACHE_REDIS_PASSWORD` | string | - | Redis password. Environment-only; applies to host/port **and** to a URL that embeds no userinfo |
| `CACHE_REDIS_DATABASE` | int | `0` | Redis database number |
| `CACHE_REDIS_CLIENT_NAME` | string | - | Client name for Redis connection |
| `CACHE_REDIS_POOL_SIZE` | int | - | Connection pool size |
| `CACHE_REDIS_RESET` | bool | `false` | Reset (flush) Redis database on startup |

#### Redis Cluster/Sentinel

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `CACHE_REDIS_ADDRS` | []string | - | Comma-separated cluster node addresses |
| `CACHE_REDIS_MASTER_NAME` | string | - | Sentinel master name |
| `CACHE_REDIS_IS_CLUSTER_MODE` | bool | `false` | Enable Redis Cluster mode |

> Credentials embedded in `CACHE_REDIS_URL` win over `CACHE_REDIS_USERNAME`/`CACHE_REDIS_PASSWORD`.
> A credential-free URL plus the separate credential variables now works — the credentials are
> injected into the URL (scheme, database and query parameters untouched); earlier releases
> silently ignored the separate variables whenever a URL was set.

### Badger Driver

Embedded, disk-backed key/value store — persistent caching with no external
service. Select with `CACHE_DRIVER=badger` or `cache.WithDriver("badger")`.

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `CACHE_BADGER_DATABASE` | string | `./fiber.badger` | Directory the database lives in |
| `CACHE_BADGER_RESET` | bool | `false` | Clear all keys on startup |
| `CACHE_BADGER_GC_INTERVAL` | duration | `10s` | How often expired keys are garbage-collected |

### Bbolt Driver

Embedded single-file key/value store — the lightest persistent option.
Select with `CACHE_DRIVER=bbolt` or `cache.WithDriver("bbolt")`.

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `CACHE_BBOLT_DATABASE` | string | `fiber.db` | Database file path |
| `CACHE_BBOLT_BUCKET` | string | `fiber_storage` | Bucket keys are stored in |
| `CACHE_BBOLT_TIMEOUT` | duration | `60s` | Time to wait for the database file lock |
| `CACHE_BBOLT_RESET` | bool | `false` | Clear the bucket on startup |

> Both drivers hold an exclusive lock on their database, so two application
> instances cannot share one path — they are per-instance caches. bbolt's
> read-only mode is deliberately not exposed: a read-only cache cannot honor
> the cache contract's writes.

### Custom drivers

> `memory`, `redis`, `badger` and `bbolt` ship as built-in drivers; any other
> `CACHE_DRIVER` value is **rejected at startup** by config validation unless
> a custom driver is registered under that name:
>
> ```go
> Cache: []goecache.Option{
>     goecache.WithDriver("mystore"),
>     goecache.WithCustomDriver("mystore", NewMyStore),
> }
> ```

---

## Lock System (Distributed Mutex)

The lock system provides distributed locking using Redis with support for single instance, Sentinel, Cluster, and Redlock algorithms. Enable with `WithLock: true` or by passing lock options.

### Configuring in Go code

Every `LOCK_*` variable below — except the credentials — has a code
equivalent. Pass options through `goe.Options.Lock` (which also enables the
module) and they take precedence over the environment:

```go
import goelock "go.oease.dev/goe/v2/core/lock"

goe.New(goe.Options{
    Lock: []goelock.Option{
        goelock.WithRedisURL("redis-sentinel://mymaster@s1:26379,s2:26379/0"),
        goelock.WithDefaultExpiry(10 * time.Second),
        goelock.WithKeyPrefix("myapp:lock:"),
    },
})
```

The naming rule is mechanical: every field of `lock.Config` is exposed as
`With<FieldName>` (`LOCK_DEFAULT_EXPIRY` → `WithDefaultExpiry`). An invalid
option aborts startup inside `goe.New` with every problem listed at once,
before any Redis connection is attempted.

**Credentials stay in the environment.** `WithRedisURL` and `WithRedisURLs`
**reject** URLs that embed `user:pass` — the URL in code declares the topology,
and `LOCK_REDIS_USERNAME`/`LOCK_REDIS_PASSWORD` from the environment supply the
secret, whatever the mode (single, sentinel, cluster, redlock).

### Redis Connection

The connection URL scheme determines the mode:
- `redis://` - Single Redis instance
- `rediss://` - Single Redis with TLS
- `redis-sentinel://` - Redis Sentinel
- `redis-cluster://` - Redis Cluster

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `LOCK_REDIS_URL` | string | `redis://localhost:6379/0` | Primary Redis connection URL (database is taken from the URL path) |
| `LOCK_REDIS_URLS` | []string | - | Multiple URLs for the Redlock algorithm |
| `LOCK_REDIS_USERNAME` | string | - | Redis username. Environment-only; applies to any URL that embeds no userinfo |
| `LOCK_REDIS_PASSWORD` | string | - | Redis password. Environment-only; applies to any URL that embeds no userinfo |

> The lock connection is configured **only** via `LOCK_REDIS_URL` (or `LOCK_REDIS_URLS` for
> Redlock), with the pool size from `LOCK_POOL_SIZE`. `LOCK_REDIS_ADDR`, `LOCK_REDIS_HOST`,
> `LOCK_REDIS_HOSTS`, `LOCK_REDIS_DB`, and `LOCK_REDIS_POOL_SIZE` are **not used** (and no longer
> validated) — setting only one of them is rejected, so use the URL form.
>
> Credentials embedded in the URL win over `LOCK_REDIS_USERNAME`/`LOCK_REDIS_PASSWORD`; the
> separate variables fill in whenever the URL carries none, in every connection mode.

### Lock Defaults

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `LOCK_DEFAULT_EXPIRY` | duration | `8s` | Default lock expiration time |
| `LOCK_DEFAULT_TRIES` | int | `32` | Default number of acquisition attempts |
| `LOCK_DEFAULT_RETRY_DELAY` | duration | `500ms` | Default delay between acquisition attempts (with ±25% jitter). With the default 32 tries, `Lock` on a contended lock gives up after about 16s |
| `LOCK_DEFAULT_DRIFT_FACTOR` | float | `0.01` | Clock drift factor for Redlock |
| `LOCK_KEY_PREFIX` | string | `lock:` | Prefix for all lock keys |
| `LOCK_POOL_SIZE` | int | `10` | Redis connection pool size |

### TLS Settings

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `LOCK_TLS_INSECURE_SKIP_VERIFY` | bool | `false` | Skip TLS certificate verification (not recommended) |

---

## Observability — OpenTelemetry

Distributed tracing (and optional metric export) via OpenTelemetry. Enable with `WithOTel: true`.

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `OTEL_ENABLED` | bool | `true` | Set `false` to turn tracing off for one deployment where `WithOTel` turned it on: nothing is exported or recorded, no middleware runs, and `goe.OTel()` hands out no-op tracers. `OTEL_SDK_DISABLED=true` does the same |
| `OTEL_SERVICE_NAME` | string | `APP_NAME` → `goe-app` | Service name reported on traces |
| `OTEL_SERVICE_VERSION` | string | `APP_VERSION` → `1.0.0` | Service version reported on traces |
| `OTEL_TRACES_SAMPLER` | string | `parentbased_traceidratio` | Trace sampler strategy |
| `OTEL_TRACES_SAMPLER_ARG` | float | `0.1` | Ratio for the ratio-based samplers, 0 to 1. `0` samples nothing; unset, empty, negative or unparsable falls back to `0.1` |
| `OTEL_EXPORTER_TYPE` | string | `otlp` | Exporter: `otlp`, `stdout`, or `none` (falls back to `OTEL_EXPORTER`) |
| `OTEL_EXPORTER` | string | `otlp` | Legacy fallback for `OTEL_EXPORTER_TYPE` |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | string | `localhost:4317` / `:4318` | OTLP collector endpoint: `host:port`, or a URL (`http://collector:4317`, `https://…`) whose scheme decides TLS. Over HTTP, `/v1/traces` is appended to the URL's path. Without one: `localhost:4317` for gRPC, `localhost:4318` for HTTP |
| `OTEL_EXPORTER_OTLP_PROTOCOL` | string | `grpc` | `grpc` or `http/protobuf` (`http` means the same). Any other value, `http/json` included, logs a warning and exports over gRPC |
| `OTEL_EXPORTER_OTLP_INSECURE` | bool | `true` | Disable TLS for a `host:port` endpoint (intended for local dev). Ignored for a URL endpoint: `https://` is always TLS |
| `OTEL_EXPORTER_OTLP_HEADERS` | string | - | Comma-separated `key=value` headers for OTLP requests |
| `OTEL_PROPAGATORS` | string | `tracecontext,baggage` | Comma-separated context propagators. `tracecontext` and `baggage` are supported; any other name is ignored with a warning |
| `OTEL_RESOURCE_ATTRIBUTES` | string | - | Comma-separated `key=value` resource attributes, added as strings. `service.name` and `service.version` come from the keys above |

---

## Metrics (Prometheus)

Prometheus metrics endpoint and collectors. Enable with `WithMetrics: true`.

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `METRICS_PATH` | string | `/metrics` | HTTP path for the Prometheus endpoint |
| `METRICS_NAMESPACE` | string | `goe` | Prometheus namespace (metric name prefix) |
| `METRICS_SUBSYSTEM` | string | - | Optional Prometheus subsystem |
| `METRICS_GO_ENABLED` | bool | `true` | Collect Go runtime metrics |
| `METRICS_PROCESS_ENABLED` | bool | `true` | Collect process metrics |
| `METRICS_PORT` | int | - | Serve `METRICS_PATH` on a listener of its own at this port; the app's port then does not serve it. Startup fails when the port is taken |
| `METRICS_HOST` | string | all interfaces | Interface for the separate listener |
| `METRICS_PPROF` | bool | `false` | Serve Go's profiles under `/debug/pprof/` (including `goroutineleak`) on the separate listener — never on the app's port |

From code, `goe.Options.Metrics` (a non-nil slice implies the module):

```go
goe.New(goe.Options{
    Metrics: []metrics.Option{
        metrics.WithPort(9181),
        metrics.WithRegistry(appRegistry), // your *prometheus.Registry: GOE registers into it
        metrics.WithPprof(true),
    },
})
```

Always exported: `<namespace>_build_info{goe_version,go_version,version}` (`version`
from `APP_VERSION`). With HTTP enabled, streams served by `goehttp.SSE` /
`SendStream` are recorded as `<namespace>_http_streams_active{route}` and
`<namespace>_http_stream_duration_seconds{route,outcome}`.

When your registry already holds a collector GOE registers — the Go or process
collector, `<namespace>_build_info` — set up differently, yours stays and GOE's
is left out, with the warning `Metrics collector not registered; the registry
holds a conflicting one`.

---

## Health Checks

Liveness/readiness endpoints. Enable with `WithHealth: true`.

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `HEALTH_PATH` | string | `/health` | Base path for the health endpoint |
| `HEALTH_LIVENESS_PATH` | string | `/health/live` | Liveness probe path |
| `HEALTH_READINESS_PATH` | string | `/health/ready` | Readiness probe path |
| `HEALTH_TIMEOUT` | duration | `5s` | Deadline for a whole probe. Checks still running when it passes are reported down (`check timed out`) and the probe answers 503. Zero or negative means `5s` |

**Readiness while stopping.** Once shutdown starts, readiness answers 503 (status
`down`, one check `shutdown`: `shutting down`) without running its checkers. A
load balancer sees it only while the server still serves — during `OnStop` hooks
and shutdown hooks above `PriorityHTTP`: the drain stops accepting connections,
and a probe on a new connection is refused. To have a load balancer take the
instance out before the drain, wait for it in a pre-drain hook (see
[Graceful Shutdown](#graceful-shutdown)) or delay the stop signal (a Kubernetes
`preStop` sleep).

**Liveness checkers.** Liveness is up unless a liveness checker says otherwise:

```go
goe.Health().RegisterLivenessChecker(health.NewCustomChecker("control-loop",
    func(ctx context.Context) contract.HealthCheckResult {
        if time.Since(lastTick.Load()) > time.Minute {
            return contract.HealthCheckResult{Status: contract.HealthStatusDown, Message: "stalled"}
        }
        return contract.HealthCheckResult{Status: contract.HealthStatusUp}
    }))
```

Keep liveness checks to conditions a restart fixes: a failing liveness probe gets
the process restarted.

---

## Graceful Shutdown

**Set `SHUTDOWN_TIMEOUT` below your orchestrator's stop grace period** — Docker
Compose `stop_grace_period` (default 10s), Kubernetes
`terminationGracePeriodSeconds` (default 30s). The process is killed when the
grace period ends, wherever the stop is.

```yaml
# docker-compose.yml
services:
  api:
    stop_grace_period: 20s
    environment:
      SHUTDOWN_TIMEOUT: 18s
```

On SIGINT/SIGTERM — or `goe.Shutdown(code)` — `goe.Options.OnStop` hooks run
first (newest first, while the server still serves), then the application stops
in phases:

1. **Stopping.** `goe.Stopping()` closes; readiness starts answering 503; streams
   served by `goehttp.SSE`/`SendStream` end with a reconnect hint. Shutdown hooks
   above `shutdown.PriorityHTTP` (100) run while the server still serves: put
   deregistration and work that must finish before the drain here.
2. **Drain.** The HTTP server stops accepting, closes idle connections and waits
   up to `SHUTDOWN_DRAIN_TIMEOUT` for in-flight requests; responses carry
   `Connection: close`. Connections still open at the deadline are closed and one
   warning, `HTTP drain incomplete`, reports how many.
3. **Settle.** Hooks below `PriorityHTTP` run, in priority order; at
   `shutdown.PriorityWorkers` (80) GOE waits for tasks started with `goe.Go`.
4. **Teardown.** Everything else that registered with Fx stops, in reverse
   start order: hooks appended by your Providers and Invokers, custom modules,
   then the built-in modules (cache, database, …).

Phases 1–3 share three quarters of `SHUTDOWN_TIMEOUT`; the last quarter is kept
for teardown. A hook still running when that budget is gone — or giving up with
its context's error — is reported once (`Shutdown hook ran out of time`) and the
next hooks still run; tasks still running are cancelled and listed. These are
warnings, and the process exits 0. A hook that returns an error fails the stop
(exit 1).

The server starts after every module and hook GOE knows about — custom modules,
Providers, Invokers — and drains before they stop. Hooks added later, through
`App().AddModule` at runtime, are not covered.

```go
// Work that outlives a request: shutdown waits for it, within the budget.
goe.Go("index-document", func(ctx context.Context) {
    indexer.Index(ctx, doc) // ctx is cancelled only when the budget runs out
})

// Stop the app from code, as SIGTERM does; exits with code under goe.Run.
if err := engine.Run(); err != nil {
    goe.Log().Error("engine failed", "error", err)
    _ = goe.Shutdown(1)
}

// Pre-drain work: deregister while the server still serves.
func(m *shutdown.Manager) {
    m.RegisterHook("deregister", shutdown.PriorityHTTP+10, registry.Deregister)
}

// Behind a load balancer that polls readiness: keep serving until it has seen
// the 503 (about two probe intervals). The wait counts against the budget.
func(m *shutdown.Manager) {
    m.RegisterHook("lb-grace", shutdown.PriorityHTTP+10, func(ctx context.Context) error {
        select {
        case <-time.After(10 * time.Second):
        case <-ctx.Done():
        }
        return nil
    })
}
```

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `SHUTDOWN_TIMEOUT` | duration | `30s` | Bound on the whole stop (`goe.Options.ShutdownTimeout`); also Fx's stop timeout. Three quarters go to phases 1–3 |
| `SHUTDOWN_DRAIN_TIMEOUT` | duration | `5s` | How long the drain waits for in-flight requests (`goe.Options.DrainTimeout`), within phases 1–3's budget |

---

## Duration Format

Duration values accept Go duration format:
- `s` - seconds (e.g., `30s`)
- `m` - minutes (e.g., `5m`)
- `h` - hours (e.g., `24h`)
- `ms` - milliseconds (e.g., `500ms`)

Examples: `30s`, `5m`, `24h`, `500ms`, `1h30m`

## Boolean Format

Boolean values accept: `true`, `false`, `1`, `0`, `yes`, `no`

---

## Named Connection Pattern

For the SQL DB module, which supports multiple connections, named connections use the pattern:

```bash
# Default connection
DB_DRIVER=postgres
DB_HOST=localhost

# Named connection "replica"
DB_REPLICA_DRIVER=postgres
DB_REPLICA_HOST=replica.example.com

# Register the named connection
DB_CONNECTIONS=replica
```

---

## Best Practices

1. **Use `.local.env` for local overrides** - This file should be gitignored
2. **Use environment-specific files** - Create `.prod.env`, `.staging.env` for different environments
3. **Use `GOE_ENV`** - Set this to control which environment file is loaded
4. **Secrets in system env** - Store sensitive values in system environment variables, not files
5. **Validate in development** - Leave `DISABLE_CONFIG_VALIDATION=false` during development
6. **Use connection URLs** - When available, use URL format (`*_URL`) for cleaner configuration
