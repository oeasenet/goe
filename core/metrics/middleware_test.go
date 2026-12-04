package metrics

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/recover"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.oease.dev/goe/v2/contract"
	goehttp "go.oease.dev/goe/v2/core/http"
	"go.uber.org/zap"
)

// kernelLogger is the test logger with the zap logger the HTTP kernel's access
// log needs.
type kernelLogger struct{ *testLogger }

func (l kernelLogger) With(...any) contract.Logger { return l }
func (l kernelLogger) GetLogger() *zap.SugaredLogger {
	return zap.NewNop().Sugar()
}

// newMiddlewareApp returns GOE's HTTP app — its recover middleware, access log
// and error handler in their real order — with the metrics middleware
// registered the way the framework registers it.
func newMiddlewareApp(t *testing.T) (*fiber.App, *Manager) {
	t.Helper()
	manager := NewManager(NewConfig(newTestConfig()), &testLogger{t: t})
	app := goehttp.New(newTestConfig(), kernelLogger{&testLogger{t: t}}).App()
	app.Use(Middleware(manager))
	return app, manager
}

// do sends a request and returns the status the client got.
func do(t *testing.T, app *fiber.App, method, target, body string) int {
	t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := app.Test(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	return resp.StatusCode
}

// requestCounts returns http_requests_total as "METHOD path status" -> count.
func requestCounts(t *testing.T, manager *Manager) map[string]float64 {
	t.Helper()
	families, err := manager.Registry().Gather()
	require.NoError(t, err)

	counts := map[string]float64{}
	for _, family := range families {
		if family.GetName() != "goe_http_requests_total" {
			continue
		}
		for _, metric := range family.GetMetric() {
			labels := map[string]string{}
			for _, label := range metric.GetLabel() {
				labels[label.GetName()] = label.GetValue()
			}
			key := labels["method"] + " " + labels["path"] + " " + labels["status"]
			counts[key] = metric.GetCounter().GetValue()
		}
	}
	return counts
}

// gaugeValue returns the value of an unlabelled gauge.
func gaugeValue(t *testing.T, manager *Manager, name string) float64 {
	t.Helper()
	families, err := manager.Registry().Gather()
	require.NoError(t, err)
	for _, family := range families {
		if family.GetName() == name {
			return family.GetMetric()[0].GetGauge().GetValue()
		}
	}
	t.Fatalf("gauge %s not found", name)
	return 0
}

// Fiber runs the error handler after the chain returned, so the status of a
// request whose handler returned an error is not on the response yet when the
// middleware records it. The counter must still carry what the client got.
func TestMiddleware_CountsTheStatusTheClientGot(t *testing.T) {
	app, manager := newMiddlewareApp(t)

	app.Get("/ok", func(c fiber.Ctx) error { return c.SendString("ok") })
	app.Get("/users/:id", func(c fiber.Ctx) error { return fiber.ErrNotFound })
	app.Get("/teapot", func(c fiber.Ctx) error { return fiber.NewError(fiber.StatusTeapot, "short and stout") })
	app.Get("/plain", func(c fiber.Ctx) error { return errors.New("boom") })
	app.Get("/wrapped", func(c fiber.Ctx) error {
		return errors.Join(errors.New("lookup failed"), fiber.ErrServiceUnavailable)
	})
	app.Post("/bind", func(c fiber.Ctx) error {
		var in struct {
			Name string `json:"name" validate:"required"`
		}
		if err := c.Bind().JSON(&in); err != nil {
			return err
		}
		return c.SendStatus(fiber.StatusCreated)
	})
	// A status the handler wrote itself is recorded as before.
	app.Get("/busy", func(c fiber.Ctx) error { return c.Status(fiber.StatusServiceUnavailable).SendString("busy") })
	// The error decides, whatever the handler had put on the response.
	app.Get("/half", func(c fiber.Ctx) error {
		c.Status(fiber.StatusAccepted)
		return fiber.ErrConflict
	})

	requests := []struct {
		method, target, body, route string
		want                        int
	}{
		{http.MethodGet, "/ok", "", "/ok", 200},
		{http.MethodGet, "/users/42", "", "/users/:id", 404},
		{http.MethodGet, "/teapot", "", "/teapot", 418},
		{http.MethodGet, "/plain", "", "/plain", 500},
		{http.MethodGet, "/wrapped", "", "/wrapped", 503},
		{http.MethodPost, "/bind", `{"name":"x"}`, "/bind", 201},
		{http.MethodPost, "/bind", `{}`, "/bind", 400},
		{http.MethodPost, "/bind", `{"name":`, "/bind", 400},
		{http.MethodGet, "/busy", "", "/busy", 503},
		{http.MethodGet, "/half", "", "/half", 409},
	}

	want := map[string]float64{}
	for _, r := range requests {
		status := do(t, app, r.method, r.target, r.body)
		require.Equal(t, r.want, status, "%s %s", r.method, r.target)
		want[r.method+" "+r.route+" "+strconv.Itoa(status)]++
	}
	assert.Equal(t, want, requestCounts(t, manager))
}

// GOE's recover middleware sits above this one, so a panic passes through as
// a panic, not as an error. The request is still one the client saw fail.
func TestMiddleware_CountsAPanickingRequestAs500(t *testing.T) {
	app, manager := newMiddlewareApp(t)
	app.Get("/panic", func(c fiber.Ctx) error { panic("boom") })

	require.Equal(t, 500, do(t, app, http.MethodGet, "/panic", ""))

	assert.Equal(t, map[string]float64{"GET /panic 500": 1}, requestCounts(t, manager))
	assert.Zero(t, gaugeValue(t, manager, "goe_http_requests_in_flight"))
}

// An application's own recover middleware below this one turns the panic into
// an error, which is counted like any other.
func TestMiddleware_CountsARecoveredPanicAs500(t *testing.T) {
	app, manager := newMiddlewareApp(t)
	app.Use(recover.New())
	app.Get("/panic", func(c fiber.Ctx) error { panic("boom") })

	require.Equal(t, 500, do(t, app, http.MethodGet, "/panic", ""))

	assert.Equal(t, map[string]float64{"GET /panic 500": 1}, requestCounts(t, manager))
}

// After the chain ran without a match, c.Route() is still the middleware's own
// Use("/") route. Requests for no route must not be counted as requests for
// "/", and must not each add a series for the path they asked for.
func TestMiddleware_UnmatchedRequestsHaveNoPathLabel(t *testing.T) {
	app, manager := newMiddlewareApp(t)
	app.Get("/", func(c fiber.Ctx) error { return c.SendString("home") })
	app.Get("/users/:id", func(c fiber.Ctx) error { return c.SendString("user") })

	require.Equal(t, 200, do(t, app, http.MethodGet, "/", ""))
	require.Equal(t, 200, do(t, app, http.MethodGet, "/users/42", ""))
	require.Equal(t, 404, do(t, app, http.MethodGet, "/wp-login.php", ""))
	require.Equal(t, 404, do(t, app, http.MethodGet, "/.env", ""))
	require.Equal(t, 405, do(t, app, http.MethodDelete, "/users/42", ""))

	assert.Equal(t, map[string]float64{
		"GET / 200":          1,
		"GET /users/:id 200": 1,
		"GET  404":           2,
		"DELETE  405":        1,
	}, requestCounts(t, manager))
}

// The access log and the error handler above still need the handler's error.
func TestMiddleware_ReturnsTheHandlerErrorUnchanged(t *testing.T) {
	manager := NewManager(NewConfig(newTestConfig()), &testLogger{t: t})
	failure := errors.New("boom")

	var seen error
	app := fiber.New()
	app.Use(func(c fiber.Ctx) error {
		seen = c.Next()
		return seen
	})
	app.Use(Middleware(manager))
	app.Get("/fail", func(c fiber.Ctx) error { return failure })

	do(t, app, http.MethodGet, "/fail", "")
	assert.Same(t, failure, seen)
}
