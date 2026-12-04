package spa

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/gofiber/fiber/v3"
)

// New creates a new SPA serving middleware handler.
//
// This middleware serves static files and falls back to serving an index file
// for client-side routing in Single Page Applications (SPAs). It answers GET
// and HEAD; other methods pass to the next handler.
//
// Usage example:
//
//	app.Use(spa.New(spa.Config{
//		Root: "./web/ui/dist",
//	}))
//
// Advanced configuration:
//
//	app.Use(spa.New(spa.Config{
//		Root:     "./build",
//		Index:    "app.html",
//		MaxAge:   3600,
//		Compress: true,
//	}))
func New(config ...Config) fiber.Handler {
	// Set default config
	cfg := configDefault(config...)

	// Validate configuration
	if cfg.Root == "" {
		panic("spa: Root path is required")
	}

	// Ensure root path is absolute
	absRoot, err := filepath.Abs(cfg.Root)
	if err != nil {
		panic("spa: failed to get absolute path: " + err.Error())
	}
	cfg.Root = absRoot

	// How files are sent. MaxAge stays out of it: only static files carry the
	// Cache-Control header, never the index.
	sendFile := fiber.SendFile{
		Compress:      cfg.Compress,
		ByteRange:     cfg.ByteRange,
		CacheDuration: cfg.CacheDuration,
	}

	serveStatic := func(c fiber.Ctx, filePath string) error {
		// Set cache control headers if MaxAge is specified
		if cfg.MaxAge > 0 {
			c.Set(fiber.HeaderCacheControl, "public, max-age="+strconv.Itoa(cfg.MaxAge))
		}

		// Serve the file
		return c.SendFile(filePath, sendFile)
	}

	// Determine the fallback file
	fallbackFile := cfg.Index
	if cfg.NotFoundFile != "" {
		fallbackFile = cfg.NotFoundFile
	}

	return func(c fiber.Ctx) error {
		// Don't execute middleware if Next returns true
		if cfg.Next != nil && cfg.Next(c) {
			return c.Next()
		}

		// Files and the index answer navigation and asset requests, which are
		// GET or HEAD. Any other method is left to the next handler, so a
		// POST to a path no route matches is not answered 200 with the index.
		if method := c.Method(); method != fiber.MethodGet && method != fiber.MethodHead {
			return c.Next()
		}

		// Get the requested path
		path := c.Path()
		if excluded(cfg.Exclude, path) {
			return c.Next()
		}

		// Check if this could be a file request (has extension or ends with /)
		// This is a heuristic to avoid file system checks for obvious routes
		if mightBeFile(path) {
			// Try to serve as static file first
			// We'll check if the file exists before serving
			fullPath := filepath.Join(cfg.Root, path)
			// Prevent path traversal outside the root directory
			if !withinRoot(cfg.Root, fullPath) {
				return c.Next()
			}
			if fileExists(fullPath) {
				return serveStatic(c, fullPath)
			}
			if cfg.NotFoundForMissingFiles && strings.Contains(filepath.Base(path), ".") {
				return fiber.ErrNotFound
			}
		}

		// For SPA routing, serve the index file for all non-file routes
		// This allows client-side routing to work
		indexPath := filepath.Join(cfg.Root, fallbackFile)

		// Check if index file exists
		if !fileExists(indexPath) {
			// If index doesn't exist, continue to next handler
			// This prevents infinite loops and allows proper 404 handling
			return c.Next()
		}

		// Serve the index file
		return c.SendFile(indexPath, sendFile)
	}
}

// Helper function to set default values
func configDefault(config ...Config) Config {
	// Return default config if nothing provided
	if len(config) < 1 {
		cfg := ConfigDefault
		return cfg
	}

	// Override default config
	cfg := config[0]

	// Set default values
	if cfg.Index == "" {
		cfg.Index = ConfigDefault.Index
	}

	if cfg.CacheDuration == 0 {
		cfg.CacheDuration = ConfigDefault.CacheDuration
	}

	return cfg
}

// mightBeFile checks if a path might be a file request
func mightBeFile(path string) bool {
	// Check if path has a file extension
	if strings.Contains(filepath.Base(path), ".") {
		return true
	}

	// Check if path ends with / (directory request)
	if strings.HasSuffix(path, "/") {
		return true
	}

	// Special cases for common static directories
	segments := strings.Split(strings.Trim(path, "/"), "/")
	if len(segments) > 0 {
		firstSegment := segments[0]
		staticDirs := []string{"assets", "static", "public", "dist", "img", "images", "js", "css", "fonts"}
		if slices.Contains(staticDirs, firstSegment) {
			return true
		}
	}

	return false
}

// withinRoot reports whether target is root itself or lies inside it. A plain
// prefix test would also admit a sibling that merely starts with root's name,
// such as /srv/dist-private for /srv/dist. Fiber already removes dot segments
// from request paths, but on Windows a backslash is a separator only the
// filesystem honors, so this check is what keeps such a path inside root.
func withinRoot(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// fileExists checks if a file exists and is not a directory
func fileExists(path string) bool {
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	return !info.IsDir()
}

// excluded reports whether path is one of prefixes or below one of them,
// segment by segment.
func excluded(prefixes []string, path string) bool {
	for _, prefix := range prefixes {
		prefix = strings.TrimSuffix(prefix, "/")
		if prefix == "" || path == prefix || strings.HasPrefix(path, prefix+"/") {
			return true
		}
	}
	return false
}
