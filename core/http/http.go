package http

import (
	"context"
	"errors"
	"fmt"
	"net"
	"reflect"
	"runtime/debug"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/go-playground/validator/v10"
	fiberzap "github.com/gofiber/contrib/v3/zap"
	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/recover"
	"github.com/gofiber/fiber/v3/middleware/requestid"
	"github.com/gofiber/utils/v2"
	"go.oease.dev/goe/v2/contract"
	"go.oease.dev/goe/v2/core/internal/configvalidator"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/fx"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

// kernel implements the HTTPKernel interface
type kernel struct {
	app    *fiber.App
	config contract.Config
	logger contract.Logger

	// listenCfg, host and port are resolved once at construction from
	// defaults, environment and Options, and drive both Listen and Module.OnStart.
	listenCfg fiber.ListenConfig
	host      string
	port      int

	// optErrs holds failures from Option application. Module.OnStart and
	// ValidateConfig report them so that startup aborts; the kernel itself was
	// built from the environment-only configuration and is never served.
	optErrs []error

	// conns tracks open connections for the end of a drain.
	conns *connTracker
}

// New creates a new HTTP kernel.
//
// Configuration resolves in layers: GOE defaults, then FIBER_*/HTTP_*/VIEWS_*
// environment variables, then opts. Anything set through an Option wins over
// the environment; the environment still supplies everything code leaves
// alone, so calling New without options behaves exactly as before options
// existed.
func New(config contract.Config, logger contract.Logger, opts ...Option) contract.HTTPKernel {
	// Tag loggers once: "http" for kernel/server logs, "access" for the
	// per-request access log so it can be controlled independently
	// (e.g. LOG_MODULE_LEVELS=access:warn shows only 4xx/5xx requests).
	klog := logger.With("module", "http")
	accessLogger := logger.With("module", "access")

	// Layer 1 and 2: GOE defaults, then the environment.
	base := defaultSettings(defaultErrorHandler())
	base.applyEnv(config)

	if engine := config.GetString("VIEWS_ENGINE"); engine != "" && engine != "html" {
		klog.Warn("Unsupported VIEWS_ENGINE specified; views not initialized", "engine", engine)
	}

	// Layer 3 onwards: options, cross-field validation, materialisation and
	// the raw escape hatches. Any option error discards every option and
	// leaves the environment-only configuration in place; Module.OnStart then
	// aborts startup before the server can serve a request.
	resolved, optErrs := resolve(klog, base, opts)

	// Create fiber app
	app := fiber.New(resolved.fiber)

	// During a drain, responses carry Connection: close so keep-alive clients
	// reconnect elsewhere; connections are tracked so a drain that runs out of
	// time can close the ones left (see Module.OnStop).
	app.Server().CloseOnShutdown = true
	conns := newConnTracker()
	conns.track(app.Server())

	// Request-scoped helpers find what the kernel resolved through the app.
	app.State().Set(stateRequestIDHeader, resolved.requestIDHeader)
	app.State().Set(stateStreamLogger, accessLogger)
	if resolved.stopping != nil {
		app.State().Set(stateStopping, resolved.stopping)
	}
	if resolved.streamObserver != nil {
		app.State().Set(stateStreamObserver, resolved.streamObserver)
	}

	// Register default route constraints (uuid, uint, slug, email)
	RegisterDefaultConstraints(app)

	// Add default middleware
	app.Use(recover.New())

	// Request ID middleware: on by default (set HTTP_REQUEST_ID=false or use
	// WithRequestID(false) to disable and own your own middleware stack). It
	// reuses an upstream request id from the configured header and generates
	// one when absent.
	reqIDHeader := resolved.requestIDHeader
	if resolved.requestIDEnabled {
		if !resolved.requestIDTrustInbound {
			app.Use(func(c fiber.Ctx) error {
				c.Request().Header.Del(reqIDHeader)
				return c.Next()
			})
		}
		app.Use(requestid.New(requestid.Config{Header: reqIDHeader}))
	}

	//Add request logging middleware using fiber's official middleware
	// fiberzap maps by status: index 0 = >=500, 1 = >=400, 2 = other.
	// So success requests log at Info, 4xx at Warn, 5xx at Error — and the
	// "access" module tag lets operators silence success with access:warn.
	redactor := newQueryRedactor(resolved.accessLogRedactQuery)
	logURL := resolved.accessLogURL
	fiberZap := fiberzap.New(fiberzap.Config{
		Next: resolved.accessLogSkip,
		SkipURIs: []string{
			"/.well-known/liveness",
			"/.well-known/readiness",
			"/.well-known/health",
		},
		Logger: accessLogger.GetLogger().Desugar(),
		// route is the matched template (bounded cardinality — the field to
		// group latency by), host serves per-domain slicing when one app
		// answers many domains. bytesSent is emitted from FieldsFunc: fiberzap's
		// own reads the body, which drains a streamed response before it is sent.
		// url comes from FieldsFunc, with secrets in the query redacted.
		Fields: []string{"method", "status", "route", "host", "latency", "ip"},
		FieldsFunc: func(c fiber.Ctx) []zap.Field {
			url := redactor.redact(c.OriginalURL())
			if logURL != nil {
				url = logURL(c)
			}
			fields := []zap.Field{
				zap.String("url", url),
				// The log contract's duration unit is integer milliseconds.
				// fiberzap's own latency is a human-readable string, and its
				// timing is not reachable from FieldsFunc — Elapsed reads
				// fasthttp's request-start clock, which measures the same span.
				zap.Int64("duration_ms", c.Elapsed().Milliseconds()),
				zap.String("request_id", requestIDFrom(c, reqIDHeader)),
			}
			// A streamed body (SendStreamWriter, a streaming proxy) is written after
			// this line is logged, so its size is unknown and reading it would drain it.
			if c.Response().IsBodyStream() {
				fields = append(fields, zap.Bool("streamed", true))
			} else {
				fields = append(fields, zap.Int("bytesSent", len(c.Response().Body())))
			}
			if sc := trace.SpanContextFromContext(c.Context()); sc.IsValid() {
				fields = append(fields, zap.String("trace_id", sc.TraceID().String()))
			}
			// A server error carries its cause; client errors stay terse.
			if c.Response().StatusCode() >= fiber.StatusInternalServerError {
				if err, ok := c.Locals(localHandlerError).(error); ok && !isNilError(err) {
					fields = append(fields, zap.String("error", err.Error()))
				}
			}
			return fields
		},
		Messages: []string{"http server error", "http client error", "http request"},
		Levels:   []zapcore.Level{zapcore.ErrorLevel, zapcore.WarnLevel, zapcore.InfoLevel},
	})

	app.Use(fiberZap)

	// Keep the handler's error for the access log's 5xx lines.
	app.Use(func(c fiber.Ctx) error {
		err := c.Next()
		if err != nil {
			c.Locals(localHandlerError, err)
		}
		return err
	})

	// Recover handler panics inside the access log, so a panicked request is
	// logged as a 500 with its cause, and log the stack. The recover registered
	// first stays as the safety net for GOE's own middleware.
	app.Use(recover.New(recover.Config{
		EnableStackTrace: true,
		StackTraceHandler: func(c fiber.Ctx, e any) {
			klog.Error("Request panicked",
				"request_id", requestIDFrom(c, reqIDHeader),
				"method", c.Method(),
				"route", c.Route().Path,
				"panic", e,
				"stack", string(debug.Stack()),
			)
		},
	}))

	// After the access log, so rejected requests are logged with their status.
	app.Use(newGuard(&resolved).handle)

	return &kernel{
		app:       app,
		config:    config,
		logger:    klog,
		listenCfg: resolved.listen,
		host:      resolved.host,
		port:      resolved.port,
		optErrs:   optErrs,
		conns:     conns,
	}
}

// addr returns the address the server binds to. For a unix listener network
// the host carries the socket path and no port is appended.
func (k *kernel) addr() string {
	if k.listenCfg.ListenerNetwork == fiber.NetworkUnix {
		return k.host
	}
	return net.JoinHostPort(k.host, strconv.Itoa(k.port))
}

// App returns the underlying Fiber app
func (k *kernel) App() *fiber.App {
	return k.app
}

// Listen starts the HTTP server, blocking until it stops.
//
// An empty addr uses the resolved host and port. The resolved fiber.ListenConfig
// is applied either way, so TLS, prefork and unix-socket options configured in
// code take effect here too.
func (k *kernel) Listen(addr string) error {
	if addr == "" {
		addr = k.addr()
	}

	k.logger.Info("HTTP server starting",
		"address", addr,
	)

	return k.app.Listen(addr, k.listenCfg)
}

// Shutdown gracefully shuts down the server
func (k *kernel) Shutdown() error {
	k.logger.Info("HTTP server shutting down")
	return k.app.Shutdown()
}

// isNilError reports whether err is nil or holds a typed-nil value. A handler
// that returns a nil pointer of a concrete error type produces a non-nil error
// interface whose Error() panics when it dereferences its receiver.
func isNilError(err error) bool {
	if err == nil {
		return true
	}
	switch v := reflect.ValueOf(err); v.Kind() {
	case reflect.Chan, reflect.Func, reflect.Map, reflect.Pointer, reflect.Slice:
		return v.IsNil()
	default:
		return false
	}
}

// ErrorStatus returns the status GOE's default error handler answers err with:
// 400 for validation and bind failures, the code of a *fiber.Error, and 500
// for anything else. A nil error is 200.
//
// Fiber runs the error handler after the handler chain returned, so middleware
// inside the chain still sees the response's initial 200 when a handler
// returned an error. Metrics and tracing use this to record the status the
// client will get. An error handler installed with WithErrorHandler may answer
// differently.
func ErrorStatus(err error) int {
	if err == nil {
		return fiber.StatusOK
	}
	code, _ := errorResponse(err)
	return code
}

// errorResponse maps err to the status and message the default error handler
// answers with.
func errorResponse(err error) (respCode int, message string) {
	// Fiber v3.4 hardened its DefaultErrorHandler against typed-nil errors
	// (gofiber/fiber#4407, #4372). GOE replaces that handler, so it has to
	// carry the same guard: without it a typed-nil error panics here, and
	// the handler runs outside the recover middleware on Fiber's own path.
	if isNilError(err) {
		err = nil
	}

	// Status code defaults to 500
	respCode = fiber.StatusInternalServerError
	// Set error message
	message = utils.StatusMessage(respCode)

	// Bind returned the bundled validator's typed error: the client sent
	// a well-formed request that failed `validate` rules — 400, with the
	// first failed rule's message as THE message. One error at a time, in
	// declaration order: the client fixes it, resubmits, sees the next.
	// Handlers that want every field at once can catch *ValidationError
	// and render ve.Fields themselves.
	if ve, ok := errors.AsType[*ValidationError](err); ok {
		respCode = fiber.StatusBadRequest
		message = ve.FirstMessage()
	} else if rawVE, ok := errors.AsType[validator.ValidationErrors](err); ok {
		// Raw go-playground errors, from a replacement validator
		// installed with WithStructValidator or from user code. Same
		// client fault, same rendering.
		respCode = fiber.StatusBadRequest
		message = newValidationError(rawVE).FirstMessage()
	} else if bindErr, ok := errors.AsType[*fiber.BindError](err); ok {
		// Bind could not parse the request at all — malformed JSON body,
		// unconvertible query parameter, and so on. Fiber wraps these in
		// *BindError with the failing source and field.
		respCode = fiber.StatusBadRequest
		message = "Invalid request: " + bindErr.Error()
	} else if e, ok := errors.AsType[*fiber.Error](err); ok {
		// errors.AsType can match a wrapped typed-nil *fiber.Error, so e
		// itself must be checked as well; a typed-nil match keeps the
		// default 500 response.
		if e != nil {
			respCode = e.Code
			message = e.Message
		}
	} else if err != nil {
		message = err.Error()
	}
	return respCode, message
}

// defaultErrorHandler creates a default error handler.
//
// Errors are not logged here: the access-log middleware already records status
// and path for every request, so logging again would duplicate every 5xx.
func defaultErrorHandler() fiber.ErrorHandler {
	return func(ctx fiber.Ctx, err error) error {
		respCode, message := errorResponse(err)
		ctx.Status(respCode)

		// If the format is forced to json or text through query parameter, then return the response in that format
		if ctx.Query("format") == "json" {
			return ctx.JSON(fiber.Map{
				"message": message,
			})
		}

		// If the format is forced to text through query parameter, then return the response in that format
		if ctx.Query("format") == "text" {
			ctx.Response().Header.SetContentType(fiber.MIMETextPlain)
			return ctx.SendString(message)
		}

		if ctx.Accepts(fiber.MIMETextHTML) == fiber.MIMETextHTML {
			// default response, html error page
			ctx.Response().Header.SetContentType(fiber.MIMETextHTMLCharsetUTF8)
			return ErrorPage(ctx, fmt.Sprintf("ERROR %d", respCode), fmt.Sprintf("%d", respCode), message, "/")
		}

		// If the format is not forced, then check the accept header
		if ctx.Accepts(fiber.MIMEApplicationJSON) == fiber.MIMEApplicationJSON {
			return ctx.JSON(fiber.Map{
				"message": message,
			})
		}

		if ctx.Accepts(fiber.MIMETextPlain) == fiber.MIMETextPlain {
			ctx.Response().Header.SetContentType(fiber.MIMETextPlain)
			return ctx.SendString(message)
		}

		// default response, html error page
		ctx.Response().Header.SetContentType(fiber.MIMETextHTMLCharsetUTF8)
		return ErrorPage(ctx, fmt.Sprintf("ERROR %d", respCode), fmt.Sprintf("%d", respCode), message, "/")
	}
}

// Module represents the HTTP module for Fx
type Module struct {
	kernel contract.HTTPKernel

	// served is closed when the server's Listen call returns. It is nil before
	// OnStart and in a prefork master, which serves nothing itself.
	served chan struct{}
}

// NewModule creates a new HTTP module. See New for how opts resolve against
// GOE defaults and the environment.
func NewModule(config contract.Config, logger contract.Logger, opts ...Option) *Module {
	return &Module{kernel: New(config, logger, opts...)}
}

// Name returns the module name
func (m *Module) Name() string {
	return "http"
}

// OnStart starts the HTTP server and returns once it is accepting connections.
//
// The server runs through app.Listen rather than a pre-bound net.Listener so
// that fiber.ListenConfig applies — that is what makes TLS, prefork and unix
// sockets work. Binding therefore happens on the serving goroutine, so
// readiness is awaited explicitly to keep the guarantee callers already rely
// on: when OnStart returns nil the port is bound, and a bind failure such as
// EADDRINUSE is returned rather than logged and swallowed.
//
// Two signals are needed because Fiber reports readiness differently per mode:
// OnListen hooks fire in the normal path and in the prefork master, while
// prefork children only get ListenerAddrFunc. Whichever arrives first wins.
func (m *Module) OnStart(ctx context.Context) error {
	k := m.kernel.(*kernel)

	// Built-in modules are not registered with the startup validator, so a
	// failed Option aborts startup here, as it does in the log module. The
	// kernel was built from the environment-only configuration, which would
	// otherwise be served in place of everything the code asked for.
	if len(k.optErrs) > 0 {
		return fmt.Errorf("http: %w", errors.Join(k.optErrs...))
	}

	addr := k.addr()

	ready := make(chan struct{})
	var once sync.Once
	signalReady := func() { once.Do(func() { close(ready) }) }

	// Copy so the kernel's own config keeps the developer's callback intact.
	listenCfg := k.listenCfg
	userAddrFunc := listenCfg.ListenerAddrFunc
	listenCfg.ListenerAddrFunc = func(a net.Addr) {
		if userAddrFunc != nil {
			userAddrFunc(a)
		}
		signalReady()
	}
	k.app.Hooks().OnListen(func(fiber.ListenData) error {
		signalReady()
		return nil
	})

	// Buffered so the goroutine never blocks once OnStart has returned.
	errc := make(chan error, 1)
	served := make(chan struct{})
	go func() {
		defer close(served)
		errc <- k.app.Listen(addr, listenCfg)
	}()
	// A prefork master's Listen runs until its children exit.
	if !listenCfg.EnablePrefork || fiber.IsChild() {
		m.served = served
	}

	select {
	case <-ready:
		k.logger.Info("HTTP server started", "address", addr)
		return nil
	case err := <-errc:
		if err == nil {
			return fmt.Errorf("HTTP server on %s stopped before it started serving", addr)
		}
		return fmt.Errorf("failed to start HTTP server on %s: %w", addr, err)
	case <-ctx.Done():
		// fx calls OnStop only for hooks whose OnStart succeeded, so the Listen
		// call above is stopped here: left alone, it could bind a moment from
		// now and serve an application that reported it failed to start.
		go m.abandonStart()
		return fmt.Errorf("timed out starting HTTP server on %s: %w", addr, ctx.Err())
	}
}

// abandonStartTimeout bounds the wait for a Listen call that outlived OnStart.
const abandonStartTimeout = 30 * time.Second

// abandonStart shuts down the server of an OnStart that gave up, waiting for
// its Listen call to return.
func (m *Module) abandonStart() {
	ctx, cancel := context.WithTimeout(context.Background(), abandonStartTimeout)
	defer cancel()
	if err := m.shutdown(ctx); err != nil {
		m.kernel.(*kernel).logger.Warn("HTTP server did not stop after a failed start", "error", err)
	}
}

// OnStop drains the server: it stops accepting connections, closes idle ones
// and waits for in-flight requests until ctx is done — goe.New bounds ctx with
// goe.Options.DrainTimeout. Responses written meanwhile carry Connection:
// close. When ctx ends first, the connections still open are closed and one
// warning reports how many there were; that is the expected end of a drain
// with long requests or streams, so it is not returned as an error. Closing a
// connection ends its stream and fails its next write; a handler that is busy
// elsewhere, in a query for one, runs on until that returns.
func (m *Module) OnStop(ctx context.Context) error {
	k := m.kernel.(*kernel)
	k.logger.Info("HTTP server shutting down")
	start := time.Now()
	err := m.shutdown(ctx)
	if err != nil && ctx.Err() != nil && errors.Is(err, ctx.Err()) {
		open := k.conns.closeAll()
		k.logger.Warn("HTTP drain incomplete",
			"open_connections", open,
			"waited", time.Since(start).Round(time.Millisecond).String(),
		)
		return nil
	}
	if err != nil {
		return fmt.Errorf("HTTP server drain: %w", err)
	}
	return nil
}

// shutdown shuts the server down and waits until its Listen call returned.
//
// OnStart reports the server ready from Fiber's listen hooks, which run just
// before fasthttp's Serve registers the listener. A shutdown that lands in
// between finds no listener and returns at once, and Serve would then serve
// on after the app stopped. So while Listen has not returned, the fasthttp
// server is shut down again, without Fiber's shutdown hooks, which ran once.
func (m *Module) shutdown(ctx context.Context) error {
	k := m.kernel.(*kernel)
	err := k.app.ShutdownWithContext(ctx)
	if err != nil || m.served == nil {
		return err
	}
	for {
		select {
		case <-m.served:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Millisecond):
		}
		if err := k.app.Server().ShutdownWithContext(ctx); err != nil {
			return err
		}
	}
}

// Provide returns the HTTP kernel instance for Fx
func (m *Module) Provide() contract.HTTPKernel {
	return m.kernel
}

// SetupServiceMiddleware installs the service injection middleware with the
// application, config and logger given. It leaves Services.Cache unset, so
// GetCache returns nil behind it; goe.New does not use it and installs
// CreateServiceMiddleware instead, which carries the cache as well.
func (m *Module) SetupServiceMiddleware(app contract.Application, config contract.Config, logger contract.Logger) {
	services := Services{
		App:    app,
		Config: config,
		Logger: logger,
	}
	m.kernel.App().Use(InjectServices(services))
}

// ValidateConfig validates the HTTP module configuration
func (m *Module) ValidateConfig() error {
	// Get the kernel's config
	k := m.kernel.(*kernel)

	// Option failures are reported first and abort startup. The kernel fell
	// back to the environment-only configuration when this happened, so
	// returning here guarantees a half-configured server is never served.
	if len(k.optErrs) > 0 {
		return errors.Join(k.optErrs...)
	}

	v := configvalidator.NewConfigValidator(k.config, "http")

	// HTTP port is optional but should be valid if set
	if k.config.Has("HTTP_PORT") {
		v.Optional("HTTP_PORT", "HTTP server port", configvalidator.ValidatePort)
	}

	// Validate Fiber-specific configurations if set
	if k.config.Has("FIBER_BODY_LIMIT") {
		v.Optional("FIBER_BODY_LIMIT", "Request body size limit", configvalidator.ValidatePositiveInt)
	}

	if k.config.Has("FIBER_CONCURRENCY") {
		v.Optional("FIBER_CONCURRENCY", "Maximum concurrent connections", configvalidator.ValidatePositiveInt)
	}

	// Validate trust proxy configuration
	if k.config.GetBool("FIBER_TRUST_PROXY") && k.config.Has("FIBER_TRUST_PROXIES") {
		// Validate each proxy in the list
		proxies := k.config.GetStringSlice("FIBER_TRUST_PROXIES")
		if slices.Contains(proxies, "") {
			return &contract.ConfigValidationError{
				Module:      "http",
				InvalidKeys: map[string]string{"FIBER_TRUST_PROXIES": "proxy address cannot be empty"},
			}
		}
	}

	// Validate view engine configuration if present
	if k.config.Has("VIEWS_ENGINE") {
		engine := k.config.GetString("VIEWS_ENGINE")
		if engine != "html" {
			return &contract.ConfigValidationError{
				Module:      "http",
				InvalidKeys: map[string]string{"VIEWS_ENGINE": "unsupported engine; only 'html' is supported"},
			}
		}
		// Optional: ensure non-empty strings if provided
		if k.config.Has("VIEWS_ROOT") && k.config.GetString("VIEWS_ROOT") == "" {
			return &contract.ConfigValidationError{
				Module:      "http",
				InvalidKeys: map[string]string{"VIEWS_ROOT": "cannot be empty when VIEWS_ENGINE is set"},
			}
		}
		if k.config.Has("VIEWS_EXT") && k.config.GetString("VIEWS_EXT") == "" {
			return &contract.ConfigValidationError{
				Module:      "http",
				InvalidKeys: map[string]string{"VIEWS_EXT": "cannot be empty when VIEWS_ENGINE is set"},
			}
		}
	}

	return v.Validate()
}

// HandlerParams is used for dependency injection in HTTP handlers
type HandlerParams struct {
	fx.In

	Config contract.Config
	Logger contract.Logger
	// Add other dependencies that handlers might need
}

// NewHandler creates a fiber handler with dependency injection
// This helper function makes it easy to create handlers that have access to DI services
func NewHandler(fn func(c fiber.Ctx, params HandlerParams) error) func(params HandlerParams) fiber.Handler {
	return func(params HandlerParams) fiber.Handler {
		return func(c fiber.Ctx) error {
			return fn(c, params)
		}
	}
}

// RouteRegistrar bundles the dependencies route registration usually needs, so
// an invoker can take a single parameter instead of listing them out.
//
//	goe.New(goe.Options{
//	    Invokers: []any{
//	        func(r http.RouteRegistrar) {
//	            r.HTTP.App().Get("/", myHandler)
//	        },
//	    },
//	})
type RouteRegistrar struct {
	fx.In

	HTTP   contract.HTTPKernel
	Config contract.Config
	Logger contract.Logger
}
