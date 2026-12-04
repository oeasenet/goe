package http

import (
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"

	"github.com/gofiber/fiber/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// staticGet returns the status and body app answers path with.
func staticGet(t *testing.T, app *fiber.App, path string) (int, string) {
	t.Helper()
	resp, err := app.Test(httptest.NewRequest(fiber.MethodGet, path, nil))
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, string(body)
}

// symlinkedRoot builds a static root holding one plain file, a relative link
// that stays inside it, and a file link and a directory link that leave it.
// The test is skipped where the platform refuses to create links.
func symlinkedRoot(t *testing.T) string {
	t.Helper()
	base := t.TempDir()
	root := filepath.Join(base, "public")
	outside := filepath.Join(base, "outside")
	require.NoError(t, os.MkdirAll(root, 0o755))
	require.NoError(t, os.MkdirAll(outside, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "plain.txt"), []byte("plain"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("outside"), 0o644))

	if err := os.Symlink("plain.txt", filepath.Join(root, "inside.txt")); err != nil {
		t.Skipf("symbolic links are not available: %v", err)
	}
	require.NoError(t, os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(root, "leak.txt")))
	require.NoError(t, os.Symlink(outside, filepath.Join(root, "uploads")))
	return root
}

func TestStatic_ServesFilesAndIndex(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "index.html"), []byte("home"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(root, "start.htm"), []byte("start"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(root, "app.js"), []byte("js"), 0o644))

	app := fiber.New()
	app.Get("/default/*", Static(root))
	app.Get("/custom/*", Static(root, StaticConfig{IndexNames: []string{"start.htm"}, MaxAge: 60}))

	status, body := staticGet(t, app, "/default/app.js")
	assert.Equal(t, fiber.StatusOK, status)
	assert.Equal(t, "js", body)

	status, body = staticGet(t, app, "/default/")
	assert.Equal(t, fiber.StatusOK, status)
	assert.Equal(t, "home", body, "index.html is the default index")

	status, body = staticGet(t, app, "/custom/")
	assert.Equal(t, fiber.StatusOK, status)
	assert.Equal(t, "start", body, "IndexNames replaces the default index")

	status, _ = staticGet(t, app, "/default/missing.js")
	assert.Equal(t, fiber.StatusNotFound, status)

	resp, err := app.Test(httptest.NewRequest(fiber.MethodGet, "/custom/app.js", nil))
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	assert.Equal(t, "public, max-age=60", resp.Header.Get(fiber.HeaderCacheControl))
}

func TestStatic_SymlinksLeavingRootAreNotFollowed(t *testing.T) {
	app := fiber.New()
	app.Get("/*", Static(symlinkedRoot(t)))

	status, body := staticGet(t, app, "/inside.txt")
	assert.Equal(t, fiber.StatusOK, status, "a relative link inside the root is followed")
	assert.Equal(t, "plain", body)

	for _, path := range []string{"/leak.txt", "/uploads/secret.txt"} {
		status, body := staticGet(t, app, path)
		assert.Equal(t, fiber.StatusNotFound, status, path)
		assert.NotContains(t, body, "outside", path)
	}
}

func TestStatic_AllowSymlinksOutsideRoot(t *testing.T) {
	app := fiber.New()
	app.Get("/*", Static(symlinkedRoot(t), StaticConfig{AllowSymlinksOutsideRoot: true}))

	for _, path := range []string{"/inside.txt", "/leak.txt", "/uploads/secret.txt"} {
		status, _ := staticGet(t, app, path)
		assert.Equal(t, fiber.StatusOK, status, path)
	}
	_, body := staticGet(t, app, "/uploads/secret.txt")
	assert.Equal(t, "outside", body)
}

func TestStaticFS_ServesFromFilesystem(t *testing.T) {
	files := fstest.MapFS{
		"index.html":     {Data: []byte("home")},
		"assets/app.css": {Data: []byte("css")},
	}

	app := fiber.New()
	app.Get("/*", StaticFS(files, StaticConfig{IndexNames: []string{"index.html"}}))

	status, body := staticGet(t, app, "/assets/app.css")
	assert.Equal(t, fiber.StatusOK, status)
	assert.Equal(t, "css", body)

	status, body = staticGet(t, app, "/")
	assert.Equal(t, fiber.StatusOK, status)
	assert.Equal(t, "home", body)

	status, _ = staticGet(t, app, "/missing.css")
	assert.Equal(t, fiber.StatusNotFound, status)
}
