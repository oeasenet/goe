package otel

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.oease.dev/goe/v2/contract"
	goehttp "go.oease.dev/goe/v2/core/http"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.uber.org/zap"
)

// kernelLogger is the test logger with the zap logger the HTTP kernel's access
// log needs.
type kernelLogger struct{ *testLogger }

func (l kernelLogger) With(...any) contract.Logger { return l }
func (l kernelLogger) GetLogger() *zap.SugaredLogger {
	return zap.NewNop().Sugar()
}

// newTracedApp returns GOE's HTTP app — its recover middleware, access log and
// error handler in their real order — with the tracing middleware registered
// the way the module registers it, and the recorder its spans end in.
func newTracedApp(t *testing.T, configure ...func(*MiddlewareConfig)) (*fiber.App, *tracetest.SpanRecorder) {
	t.Helper()
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })

	cfg := DefaultMiddlewareConfig("test-service")
	cfg.Tracer = provider.Tracer("test-service")
	cfg.Propagators = propagation.TraceContext{}
	for _, fn := range configure {
		fn(&cfg)
	}

	app := goehttp.New(newTestConfig(), kernelLogger{&testLogger{t: t}}).App()
	app.Use(Middleware(cfg))
	return app, recorder
}

// request sends a request and returns the status the client got.
func request(t *testing.T, app *fiber.App, method, target string) int {
	t.Helper()
	resp, err := app.Test(httptest.NewRequest(method, target, nil))
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	return resp.StatusCode
}

// onlySpan returns the one span recorded.
func onlySpan(t *testing.T, recorder *tracetest.SpanRecorder) sdktrace.ReadOnlySpan {
	t.Helper()
	spans := recorder.Ended()
	require.Len(t, spans, 1)
	return spans[0]
}

// attributes returns a span's attributes by key.
func attributes(span sdktrace.ReadOnlySpan) map[string]attribute.Value {
	attrs := map[string]attribute.Value{}
	for _, kv := range span.Attributes() {
		attrs[string(kv.Key)] = kv.Value
	}
	return attrs
}

// exceptionMessages returns the messages of the errors recorded on a span.
func exceptionMessages(span sdktrace.ReadOnlySpan) []string {
	var messages []string
	for _, event := range span.Events() {
		if event.Name != "exception" {
			continue
		}
		for _, kv := range event.Attributes {
			if kv.Key == "exception.message" {
				messages = append(messages, kv.Value.AsString())
			}
		}
	}
	return messages
}

// Fiber runs the error handler after the chain returned, so the status of a
// request whose handler returned an error is not on the response yet when the
// span ends. The span must still carry what the client got.
func TestMiddleware_SpanCarriesTheStatusTheClientGot(t *testing.T) {
	tests := []struct {
		name    string
		handler fiber.Handler
		// what the span must say
		status      int
		code        codes.Code
		description string
		errorType   string
		exceptions  []string
	}{
		{
			name:    "success",
			handler: func(c fiber.Ctx) error { return c.SendString("ok") },
			status:  200, code: codes.Unset,
		},
		{
			name:    "not found is the client's error, not the span's",
			handler: func(c fiber.Ctx) error { return fiber.ErrNotFound },
			status:  404, code: codes.Unset, exceptions: []string{"Not Found"},
		},
		{
			name:    "plain error",
			handler: func(c fiber.Ctx) error { return errors.New("boom") },
			status:  500, code: codes.Error, description: "boom", errorType: "500", exceptions: []string{"boom"},
		},
		{
			name:    "fiber error with a 5xx code",
			handler: func(c fiber.Ctx) error { return fiber.ErrServiceUnavailable },
			status:  503, code: codes.Error, description: "Service Unavailable", errorType: "503",
			exceptions: []string{"Service Unavailable"},
		},
		{
			name:    "5xx the handler wrote itself",
			handler: func(c fiber.Ctx) error { return c.Status(fiber.StatusBadGateway).SendString("upstream") },
			status:  502, code: codes.Error, errorType: "502",
		},
		{
			name:    "panic, recovered above the middleware",
			handler: func(c fiber.Ctx) error { panic("boom") },
			status:  500, code: codes.Error, description: "handler panicked", errorType: "500",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			app, recorder := newTracedApp(t)
			app.Get("/thing", tt.handler)

			require.Equal(t, tt.status, request(t, app, http.MethodGet, "/thing"), "what the client got")

			span := onlySpan(t, recorder)
			attrs := attributes(span)
			assert.Equal(t, int64(tt.status), attrs["http.response.status_code"].AsInt64())
			assert.Equal(t, tt.code, span.Status().Code)
			assert.Equal(t, tt.description, span.Status().Description)
			if tt.errorType == "" {
				assert.NotContains(t, attrs, "error.type")
			} else {
				assert.Equal(t, tt.errorType, attrs["error.type"].AsString())
			}
			assert.Equal(t, tt.exceptions, exceptionMessages(span))
		})
	}
}

// The route is known only after the chain ran; before, c.Route() is the
// middleware's own Use("/") route, which named every span "METHOD /".
func TestMiddleware_SpanIsNamedAfterTheMatchedRoute(t *testing.T) {
	routes := func(app *fiber.App) {
		app.Get("/", func(c fiber.Ctx) error { return c.SendString("home") })
		app.Get("/users/:id", func(c fiber.Ctx) error { return c.SendString(c.Params("id")) })
		app.Group("/api/v1").Post("/orders/:order/items", func(c fiber.Ctx) error { return fiber.ErrConflict })
		app.Get("/panic/:id", func(c fiber.Ctx) error { panic("boom") })
	}

	tests := []struct {
		method, target string
		name, route    string // route "" means http.route must be absent
	}{
		{http.MethodGet, "/", "GET /", "/"},
		{http.MethodGet, "/users/42", "GET /users/:id", "/users/:id"},
		{http.MethodPost, "/api/v1/orders/7/items", "POST /api/v1/orders/:order/items", "/api/v1/orders/:order/items"},
		{http.MethodGet, "/panic/1", "GET /panic/:id", "/panic/:id"},
		// No route: the name is the method alone, so that paths probed by
		// scanners do not each become a span name.
		{http.MethodGet, "/nowhere/42", "GET", ""},
		{http.MethodDelete, "/users/42", "DELETE", ""}, // 405
	}

	for _, tt := range tests {
		t.Run(tt.method+" "+tt.target, func(t *testing.T) {
			app, recorder := newTracedApp(t)
			routes(app)

			request(t, app, tt.method, tt.target)

			span := onlySpan(t, recorder)
			attrs := attributes(span)
			assert.Equal(t, tt.name, span.Name())
			if tt.route == "" {
				assert.NotContains(t, attrs, "http.route")
			} else {
				assert.Equal(t, tt.route, attrs["http.route"].AsString())
			}
			assert.Equal(t, tt.target, attrs["url.path"].AsString(), "the path as requested stays in url.path")
		})
	}
}

// A request that a middleware below this one answers never reaches a route.
func TestMiddleware_SpanOfARequestRejectedBeforeRoutingHasNoRoute(t *testing.T) {
	app, recorder := newTracedApp(t)
	app.Use(func(c fiber.Ctx) error { return fiber.ErrUnauthorized })
	app.Get("/users/:id", func(c fiber.Ctx) error { return c.SendString("never") })

	require.Equal(t, 401, request(t, app, http.MethodGet, "/users/42"))

	span := onlySpan(t, recorder)
	assert.Equal(t, "GET", span.Name())
	assert.NotContains(t, attributes(span), "http.route")
}

// Middleware() without a config names spans the same way.
func TestMiddleware_ZeroConfigNamesSpansAfterTheRoute(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })

	app := fiber.New()
	app.Use(Middleware(MiddlewareConfig{Tracer: provider.Tracer("test")}))
	app.Get("/users/:id", func(c fiber.Ctx) error { return c.SendString("ok") })

	request(t, app, http.MethodGet, "/users/42")
	assert.Equal(t, "GET /users/:id", onlySpan(t, recorder).Name())
}

// A formatter the caller supplied decides the name, as before; the route is
// still recorded.
func TestMiddleware_CallerFormatterKeepsItsName(t *testing.T) {
	tests := []struct {
		name      string
		formatter func(fiber.Ctx) string
		want      string
	}{
		{"its own name", func(c fiber.Ctx) string { return "inbound " + c.Method() }, "inbound GET"},
		{"empty falls back to the path", func(fiber.Ctx) string { return "" }, "GET /users/42"},
		{"the same text as the default", func(c fiber.Ctx) string { return c.Method() + " " + c.Route().Path }, "GET /"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			app, recorder := newTracedApp(t, func(cfg *MiddlewareConfig) { cfg.SpanNameFormatter = tt.formatter })
			app.Get("/users/:id", func(c fiber.Ctx) error { return c.SendString("ok") })

			request(t, app, http.MethodGet, "/users/42")

			span := onlySpan(t, recorder)
			assert.Equal(t, tt.want, span.Name())
			assert.Equal(t, "/users/:id", attributes(span)["http.route"].AsString())
		})
	}
}

// The attribute names are what dashboards and queries are written against;
// they must not move with the semconv package the code imports.
func TestMiddleware_AttributeNames(t *testing.T) {
	app, recorder := newTracedApp(t)
	app.Get("/users/:id", func(c fiber.Ctx) error { return errors.New("boom") })

	req := httptest.NewRequest(http.MethodGet, "/users/42", nil)
	req.Header.Set("User-Agent", "probe/1.0")
	resp, err := app.Test(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())

	attrs := attributes(onlySpan(t, recorder))
	names := make([]string, 0, len(attrs))
	for name := range attrs {
		names = append(names, name)
	}
	assert.ElementsMatch(t, []string{
		"http.request.method",
		"url.path",
		"url.scheme",
		"server.address",
		"user_agent.original",
		"client.address",
		"http.route",
		"http.response.status_code",
		"error.type",
		"error",
	}, names)
	assert.Equal(t, "GET", attrs["http.request.method"].AsString())
	assert.Equal(t, "probe/1.0", attrs["user_agent.original"].AsString())
}

// c.Protocol() is the HTTP version ("HTTP/1.1"); the scheme is c.Scheme().
func TestMiddleware_URLSchemeIsTheScheme(t *testing.T) {
	app, recorder := newTracedApp(t)
	app.Get("/thing", func(c fiber.Ctx) error { return c.SendString("ok") })

	request(t, app, http.MethodGet, "/thing")

	assert.Equal(t, "http", attributes(onlySpan(t, recorder))["url.scheme"].AsString())
}

// The access log and the error handler above still need the handler's error.
func TestMiddleware_ReturnsTheHandlerErrorUnchanged(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
	failure := errors.New("boom")

	var seen error
	app := fiber.New()
	app.Use(func(c fiber.Ctx) error {
		seen = c.Next()
		return seen
	})
	app.Use(Middleware(MiddlewareConfig{Tracer: provider.Tracer("test")}))
	app.Get("/fail", func(c fiber.Ctx) error { return failure })

	request(t, app, http.MethodGet, "/fail")
	assert.Same(t, failure, seen)
}
