package spa

import (
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Test helper to create temporary SPA directory structure
func createTestSPAStructure(t interface {
	Helper()
	Errorf(format string, args ...any)
	FailNow()
}) string {
	t.Helper()

	// Create temp directory
	tmpDir, err := os.MkdirTemp("", "spa-test-*")
	require.NoError(t, err)

	// Create directory structure
	dirs := []string{
		"assets/css",
		"assets/js",
		"assets/images",
		"api",
	}

	for _, dir := range dirs {
		err := os.MkdirAll(filepath.Join(tmpDir, dir), 0755)
		require.NoError(t, err)
	}

	// Create test files
	files := map[string]string{
		"index.html":          `<!DOCTYPE html><html><body>SPA Index</body></html>`,
		"404.html":            `<!DOCTYPE html><html><body>Not Found</body></html>`,
		"assets/css/main.css": `body { margin: 0; }`,
		"assets/js/app.js":    `console.log("app");`,
		"robots.txt":          `User-agent: *`,
	}

	for file, content := range files {
		filePath := filepath.Join(tmpDir, file)
		err := os.WriteFile(filePath, []byte(content), 0644)
		require.NoError(t, err)
	}

	return tmpDir
}

func Test_New_PanicOnEmptyRoot(t *testing.T) {
	t.Parallel()

	require.Panics(t, func() {
		New(Config{})
	})

	require.Panics(t, func() {
		New()
	})
}

func Test_SPA_Default(t *testing.T) {
	tmpDir := createTestSPAStructure(t)
	defer func() { _ = os.RemoveAll(tmpDir) }()

	app := fiber.New()
	app.Use(New(Config{
		Root: tmpDir,
	}))

	// Test serving index.html for root
	resp, err := app.Test(httptest.NewRequest(fiber.MethodGet, "/", nil))
	require.NoError(t, err)
	require.Equal(t, fiber.StatusOK, resp.StatusCode)

	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Contains(t, string(body), "SPA Index")
}

func Test_SPA_StaticFiles(t *testing.T) {
	tmpDir := createTestSPAStructure(t)
	defer func() { _ = os.RemoveAll(tmpDir) }()

	app := fiber.New()
	app.Use(New(Config{
		Root: tmpDir,
	}))

	tests := []struct {
		path         string
		expectedBody string
		statusCode   int
	}{
		{"/assets/css/main.css", "body { margin: 0; }", fiber.StatusOK},
		{"/assets/js/app.js", `console.log("app");`, fiber.StatusOK},
		{"/robots.txt", "User-agent: *", fiber.StatusOK},
	}

	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			resp, err := app.Test(httptest.NewRequest(fiber.MethodGet, tt.path, nil))
			require.NoError(t, err)
			require.Equal(t, tt.statusCode, resp.StatusCode)

			body, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			require.Equal(t, tt.expectedBody, string(body))
		})
	}
}

func Test_SPA_ClientRouting(t *testing.T) {
	tmpDir := createTestSPAStructure(t)
	defer func() { _ = os.RemoveAll(tmpDir) }()

	app := fiber.New()
	app.Use(New(Config{
		Root: tmpDir,
	}))

	// Test client-side routes (should all return index.html)
	routes := []string{
		"/about",
		"/users/123",
		"/dashboard",
		"/settings/profile",
		"/products/category/items",
	}

	for _, route := range routes {
		t.Run(route, func(t *testing.T) {
			resp, err := app.Test(httptest.NewRequest(fiber.MethodGet, route, nil))
			require.NoError(t, err)
			require.Equal(t, fiber.StatusOK, resp.StatusCode)

			body, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			require.Contains(t, string(body), "SPA Index")
		})
	}
}

func Test_SPA_NotFoundFile(t *testing.T) {
	tmpDir := createTestSPAStructure(t)
	defer func() { _ = os.RemoveAll(tmpDir) }()

	app := fiber.New()
	app.Use(New(Config{
		Root:         tmpDir,
		NotFoundFile: "404.html",
	}))

	// Non-existent route should return 404.html content
	resp, err := app.Test(httptest.NewRequest(fiber.MethodGet, "/non-existent", nil))
	require.NoError(t, err)
	require.Equal(t, fiber.StatusOK, resp.StatusCode)

	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Contains(t, string(body), "Not Found")
}

func Test_SPA_CustomIndex(t *testing.T) {
	tmpDir := createTestSPAStructure(t)
	defer func() { _ = os.RemoveAll(tmpDir) }()

	// Create custom index file
	customIndex := `<!DOCTYPE html><html><body>Custom App</body></html>`
	err := os.WriteFile(filepath.Join(tmpDir, "app.html"), []byte(customIndex), 0644)
	require.NoError(t, err)

	app := fiber.New()
	app.Use(New(Config{
		Root:  tmpDir,
		Index: "app.html",
	}))

	resp, err := app.Test(httptest.NewRequest(fiber.MethodGet, "/", nil))
	require.NoError(t, err)
	require.Equal(t, fiber.StatusOK, resp.StatusCode)

	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Contains(t, string(body), "Custom App")
}

func Test_SPA_MaxAge(t *testing.T) {
	tmpDir := createTestSPAStructure(t)
	defer func() { _ = os.RemoveAll(tmpDir) }()

	app := fiber.New()
	app.Use(New(Config{
		Root:   tmpDir,
		MaxAge: 3600,
	}))

	// Test static file with cache headers
	resp, err := app.Test(httptest.NewRequest(fiber.MethodGet, "/assets/css/main.css", nil))
	require.NoError(t, err)
	require.Equal(t, fiber.StatusOK, resp.StatusCode)
	require.Equal(t, "public, max-age=3600", resp.Header.Get(fiber.HeaderCacheControl))
}

func Test_SPA_Next(t *testing.T) {
	tmpDir := createTestSPAStructure(t)
	defer func() { _ = os.RemoveAll(tmpDir) }()

	app := fiber.New()

	// Skip SPA middleware for /api routes
	app.Use(New(Config{
		Root: tmpDir,
		Next: func(c fiber.Ctx) bool {
			return len(c.Path()) >= 4 && c.Path()[:4] == "/api"
		},
	}))

	// API handler
	app.Get("/api/users", func(c fiber.Ctx) error {
		return c.JSON(fiber.Map{"users": []string{"alice", "bob"}})
	})

	// Test that /api routes skip SPA middleware
	resp, err := app.Test(httptest.NewRequest(fiber.MethodGet, "/api/users", nil))
	require.NoError(t, err)
	require.Equal(t, fiber.StatusOK, resp.StatusCode)

	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Contains(t, string(body), "alice")
	require.NotContains(t, string(body), "SPA Index")

	// Test that non-API routes still get SPA treatment
	resp, err = app.Test(httptest.NewRequest(fiber.MethodGet, "/about", nil))
	require.NoError(t, err)
	require.Equal(t, fiber.StatusOK, resp.StatusCode)

	body, err = io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Contains(t, string(body), "SPA Index")
}

func Test_SPA_MissingIndexFile(t *testing.T) {
	tmpDir := createTestSPAStructure(t)
	defer func() { _ = os.RemoveAll(tmpDir) }()

	// Remove index.html
	_ = os.Remove(filepath.Join(tmpDir, "index.html"))

	app := fiber.New()
	app.Use(New(Config{
		Root: tmpDir,
	}))

	// Add a 404 handler
	app.Use(func(c fiber.Ctx) error {
		return c.Status(fiber.StatusNotFound).SendString("404 Not Found")
	})

	// Should pass through to 404 handler
	resp, err := app.Test(httptest.NewRequest(fiber.MethodGet, "/", nil))
	require.NoError(t, err)
	require.Equal(t, fiber.StatusNotFound, resp.StatusCode)
}

func Test_SPA_Browse(t *testing.T) {
	tmpDir := createTestSPAStructure(t)
	defer func() { _ = os.RemoveAll(tmpDir) }()

	app := fiber.New()
	app.Use(New(Config{
		Root:   tmpDir,
		Browse: true,
	}))

	// Directory browsing is simplified in this implementation
	// It falls back to index.html
	resp, err := app.Test(httptest.NewRequest(fiber.MethodGet, "/assets/", nil))
	require.NoError(t, err)
	require.Equal(t, fiber.StatusOK, resp.StatusCode)
}

func Test_MightBeFile(t *testing.T) {
	tests := []struct {
		path     string
		expected bool
	}{
		{"/index.html", true},
		{"/assets/css/main.css", true},
		{"/robots.txt", true},
		{"/favicon.ico", true},
		{"/about", false},
		{"/users/123", false},
		{"/api/users", false},
		{"/assets/images/", true},
		{"/static/file.js", true},
		{"/dist/bundle.js", true},
	}

	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			result := mightBeFile(tt.path)
			require.Equal(t, tt.expected, result)
		})
	}
}

func Test_WithinRoot(t *testing.T) {
	root := filepath.FromSlash("/srv/dist")

	tests := []struct {
		name   string
		target string
		want   bool
	}{
		{"root itself", "/srv/dist", true},
		{"file in root", "/srv/dist/index.html", true},
		{"nested file", "/srv/dist/assets/js/app.js", true},
		{"name starting with dots", "/srv/dist/..hidden.js", true},
		{"sibling sharing the root's name as a prefix", "/srv/dist-private/secret.txt", false},
		{"parent directory", "/srv", false},
		{"file in parent directory", "/srv/secret.txt", false},
		{"unrelated path", "/etc/passwd", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, withinRoot(root, filepath.FromSlash(tt.target)))
		})
	}
}

// Benchmark tests
func Benchmark_SPA_Index(b *testing.B) {
	tmpDir := createTestSPAStructure(b)
	defer func() { _ = os.RemoveAll(tmpDir) }()

	app := fiber.New()
	app.Use(New(Config{
		Root: tmpDir,
	}))

	req := httptest.NewRequest(fiber.MethodGet, "/about", nil)

	b.ReportAllocs()
	b.ResetTimer()

	for b.Loop() {
		_, err := app.Test(req)
		if err != nil {
			b.Fatal(err)
		}
	}
}

func Benchmark_SPA_Static(b *testing.B) {
	tmpDir := createTestSPAStructure(b)
	defer func() { _ = os.RemoveAll(tmpDir) }()

	app := fiber.New()
	app.Use(New(Config{
		Root: tmpDir,
	}))

	req := httptest.NewRequest(fiber.MethodGet, "/assets/css/main.css", nil)

	b.ReportAllocs()
	b.ResetTimer()

	for b.Loop() {
		_, err := app.Test(req)
		if err != nil {
			b.Fatal(err)
		}
	}
}

func Benchmark_SPA_WithNext(b *testing.B) {
	tmpDir := createTestSPAStructure(b)
	defer func() { _ = os.RemoveAll(tmpDir) }()

	app := fiber.New()
	app.Use(New(Config{
		Root: tmpDir,
		Next: func(c fiber.Ctx) bool {
			return c.Path()[:4] == "/api"
		},
	}))

	req := httptest.NewRequest(fiber.MethodGet, "/api/users", nil)

	b.ReportAllocs()
	b.ResetTimer()

	for b.Loop() {
		_, err := app.Test(req)
		if err != nil {
			b.Fatal(err)
		}
	}
}

func spaApp(t *testing.T, cfg Config) *fiber.App {
	t.Helper()
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "assets"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "index.html"), []byte("<html>index</html>"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(root, "assets", "app.js"), []byte("console.log(1)"), 0o644))
	cfg.Root = root
	app := fiber.New()
	app.Use(New(cfg))
	return app
}

func status(t *testing.T, app *fiber.App, path string) (int, string) {
	t.Helper()
	resp, err := app.Test(httptest.NewRequest(fiber.MethodGet, path, nil))
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func TestSPA_DefaultBehaviourUnchanged(t *testing.T) {
	app := spaApp(t, Config{})
	code, body := status(t, app, "/assets/missing.js")
	assert.Equal(t, fiber.StatusOK, code)
	assert.Contains(t, body, "index", "by default a missing file still gets the index")
	_, body = status(t, app, "/some/route")
	assert.Contains(t, body, "index")
}

func TestSPA_MissingFileIs404WhenEnabled(t *testing.T) {
	app := spaApp(t, Config{NotFoundForMissingFiles: true})

	code, _ := status(t, app, "/assets/missing.js")
	assert.Equal(t, fiber.StatusNotFound, code, "a stale hashed asset must not get HTML")

	code, body := status(t, app, "/assets/app.js")
	assert.Equal(t, fiber.StatusOK, code)
	assert.Contains(t, body, "console.log")

	_, body = status(t, app, "/some/route")
	assert.Contains(t, body, "index", "client routes still get the index")
}

func TestSPA_ExcludedPrefixPassesThrough(t *testing.T) {
	app := spaApp(t, Config{Exclude: []string{"/api"}})

	code, body := status(t, app, "/api/unknown")
	assert.Equal(t, fiber.StatusNotFound, code)
	assert.NotContains(t, body, "index")
	code, _ = status(t, app, "/api")
	assert.Equal(t, fiber.StatusNotFound, code)

	_, body = status(t, app, "/apiary")
	assert.Contains(t, body, "index", "prefixes match whole segments")
}

// The app's HTML answers navigation, which is GET or HEAD. A POST or DELETE to
// a path that matches no route must reach the next handler, not come back as
// 200 with the index.
func TestSPA_OnlyGetAndHeadAreServed(t *testing.T) {
	tmpDir := createTestSPAStructure(t)
	defer func() { _ = os.RemoveAll(tmpDir) }()

	app := fiber.New()
	app.Use(New(Config{Root: tmpDir}))

	for _, method := range []string{fiber.MethodPost, fiber.MethodPut, fiber.MethodPatch, fiber.MethodDelete} {
		for _, path := range []string{"/dashboard", "/assets/js/app.js"} {
			resp, err := app.Test(httptest.NewRequest(method, path, nil))
			require.NoError(t, err)
			assert.NotEqual(t, fiber.StatusOK, resp.StatusCode, "%s %s", method, path)
		}
	}

	for _, method := range []string{fiber.MethodGet, fiber.MethodHead} {
		resp, err := app.Test(httptest.NewRequest(method, "/dashboard", nil))
		require.NoError(t, err)
		assert.Equal(t, fiber.StatusOK, resp.StatusCode, method)
	}
}

func TestSPA_ByteRange(t *testing.T) {
	tmpDir := createTestSPAStructure(t)
	defer func() { _ = os.RemoveAll(tmpDir) }()

	rangeRequest := func(app *fiber.App) (int, string) {
		req := httptest.NewRequest(fiber.MethodGet, "/assets/js/app.js", nil)
		req.Header.Set(fiber.HeaderRange, "bytes=0-6")
		resp, err := app.Test(req)
		require.NoError(t, err)
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp.StatusCode, string(body)
	}

	on := fiber.New()
	on.Use(New(Config{Root: tmpDir, ByteRange: true}))
	status, body := rangeRequest(on)
	assert.Equal(t, fiber.StatusPartialContent, status)
	assert.Equal(t, "console", body)

	off := fiber.New()
	off.Use(New(Config{Root: tmpDir}))
	status, body = rangeRequest(off)
	assert.Equal(t, fiber.StatusOK, status, "ranges stay off unless asked for")
	assert.Equal(t, `console.log("app");`, body)
}

func TestSPA_Compress(t *testing.T) {
	tmpDir := createTestSPAStructure(t)
	defer func() { _ = os.RemoveAll(tmpDir) }()

	// Large and repetitive, so a compressed copy is smaller and worth sending.
	script := strings.Repeat(`console.log("a line of the bundle");`+"\n", 400)
	require.NoError(t, os.WriteFile(filepath.Join(tmpDir, "assets", "js", "bundle.js"), []byte(script), 0o644))

	encoding := func(app *fiber.App) string {
		req := httptest.NewRequest(fiber.MethodGet, "/assets/js/bundle.js", nil)
		req.Header.Set(fiber.HeaderAcceptEncoding, "gzip")
		resp, err := app.Test(req)
		require.NoError(t, err)
		require.Equal(t, fiber.StatusOK, resp.StatusCode)
		return resp.Header.Get(fiber.HeaderContentEncoding)
	}

	on := fiber.New()
	on.Use(New(Config{Root: tmpDir, Compress: true}))
	assert.Equal(t, "gzip", encoding(on))

	off := fiber.New()
	off.Use(New(Config{Root: tmpDir}))
	assert.Empty(t, encoding(off), "files are sent as they are unless Compress is set")
}
