package http

import (
	"io"
	"net/http/httptest"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/requestid"
	"github.com/stretchr/testify/assert"
)

// reqIDBody registers a route that writes the captured request id to the body.
func reqIDApp(withMiddleware bool) *fiber.App {
	app := fiber.New()
	if withMiddleware {
		app.Use(requestid.New())
	}
	app.Get("/", func(c fiber.Ctx) error {
		return c.SendString("[" + requestIDFrom(c, fiber.HeaderXRequestID) + "]")
	})
	return app
}

func doGet(t *testing.T, app *fiber.App, header string) string {
	t.Helper()
	req := httptest.NewRequest("GET", "/", nil)
	if header != "" {
		req.Header.Set(fiber.HeaderXRequestID, header)
	}
	resp, err := app.Test(req)
	assert.NoError(t, err)
	body, _ := io.ReadAll(resp.Body)
	return string(body)
}

func TestRequestIDFrom_Middleware_ReusesUpstream(t *testing.T) {
	// With the middleware, an incoming X-Request-ID is reused, not regenerated.
	got := doGet(t, reqIDApp(true), "upstream-abc")
	assert.Equal(t, "[upstream-abc]", got)
}

func TestRequestIDFrom_Middleware_GeneratesWhenAbsent(t *testing.T) {
	got := doGet(t, reqIDApp(true), "")
	assert.NotEqual(t, "[]", got, "middleware should generate an id when none is supplied")
}

func TestRequestIDFrom_NoMiddleware_FallsBackToHeader(t *testing.T) {
	// Without the middleware, the raw header is still captured (proxy -> backend).
	got := doGet(t, reqIDApp(false), "proxy-123")
	assert.Equal(t, "[proxy-123]", got)
}

func TestRequestIDFrom_NoMiddleware_NoHeader_Empty(t *testing.T) {
	got := doGet(t, reqIDApp(false), "")
	assert.Equal(t, "[]", got)
}

func TestRequestIDFrom_EmptyHeaderArgDefaultsToXRequestID(t *testing.T) {
	app := fiber.New()
	app.Get("/", func(c fiber.Ctx) error {
		return c.SendString("[" + requestIDFrom(c, "") + "]") // empty header -> defaults
	})
	got := doGet(t, app, "viaheader")
	assert.Equal(t, "[viaheader]", got)
}

// HTTP_REQUEST_ID switches the default requestid middleware: on unless the key
// is explicitly false.
func TestRequestIDEnabled(t *testing.T) {
	enabled := func(env map[string]any) bool {
		s := defaultSettings(defaultErrorHandler())
		s.applyEnv(newFakeConfig(env))
		return s.requestIDEnabled
	}

	assert.True(t, enabled(nil), "default on when unset")
	assert.True(t, enabled(map[string]any{"HTTP_REQUEST_ID": true}), "explicit true")
	assert.False(t, enabled(map[string]any{"HTTP_REQUEST_ID": false}), "explicit false disables")
}

// With the requestid middleware off, the request id is read from the header
// directly. That has to be the header the kernel was configured with, whether
// it came from HTTP_REQUEST_ID_HEADER or from WithRequestIDHeader.
func TestRequestLogFields_HeaderSetInCode(t *testing.T) {
	k, _ := newTestKernel(t, nil,
		WithRequestID(false),
		WithRequestIDHeader("X-Correlation-ID"),
	)
	k.App().Get("/", func(c fiber.Ctx) error {
		fields := requestLogFields(c)
		if len(fields) != 2 {
			return c.SendString("[]")
		}
		return c.SendString("[" + fields[1].(string) + "]")
	})

	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("X-Correlation-ID", "corr-42")
	resp, err := k.App().Test(req)
	assert.NoError(t, err)
	body, _ := io.ReadAll(resp.Body)
	assert.Equal(t, "[corr-42]", string(body))
}
