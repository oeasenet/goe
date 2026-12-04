package http

import (
	"io/fs"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/static"
)

// StaticConfig holds configuration for serving static files
// This is a wrapper around Fiber v3's static middleware config
type StaticConfig struct {
	// Root directory to serve static files from
	Root string

	// Index file names to look for when serving directories
	// Default: ["index.html"]
	IndexNames []string

	// Enable directory browsing
	// Default: false
	Browse bool

	// MaxAge in seconds for the Cache-Control header
	// Default: 0 (no caching)
	MaxAge int

	// Compress enables gzip/brotli compression
	// Default: false
	Compress bool

	// Download enables Content-Disposition: attachment header
	// Default: false
	Download bool

	// AllowSymlinksOutsideRoot follows symbolic links that leave Root, and
	// absolute ones. Without it such a link is answered 404, so a link inside
	// the directory cannot expose files elsewhere on disk; relative links that
	// stay inside Root are always followed. Turn it on only for links you
	// placed yourself, such as public/uploads -> /var/data/uploads. StaticFS
	// ignores it.
	// Default: false
	AllowSymlinksOutsideRoot bool

	// Next defines a function to skip this middleware when returned true
	Next func(c fiber.Ctx) bool
}

// fiberConfig maps the first of config, if any, onto the configuration of
// Fiber's static middleware, serving from filesystem when it is not nil.
func fiberConfig(filesystem fs.FS, config []StaticConfig) static.Config {
	cfg := static.Config{FS: filesystem}
	if len(config) == 0 {
		return cfg
	}

	c := config[0]
	if len(c.IndexNames) > 0 {
		cfg.IndexNames = c.IndexNames
	}
	cfg.Browse = c.Browse
	cfg.MaxAge = c.MaxAge
	cfg.Compress = c.Compress
	cfg.Download = c.Download
	cfg.AllowSymlinksOutsideRoot = c.AllowSymlinksOutsideRoot
	cfg.Next = c.Next
	return cfg
}

// Static creates a static file serving handler using Fiber v3's static middleware
//
// Usage:
//
//	// Serve files from ./public at root
//	app.Get("/*", http.Static("./public"))
//
//	// Serve files from ./assets at /static prefix
//	app.Get("/static/*", http.Static("./assets"))
//
//	// With custom configuration
//	app.Get("/*", http.Static("./public", http.StaticConfig{
//		IndexNames: []string{"index.html", "index.htm"},
//		MaxAge:     3600,
//		Compress:   true,
//	}))
func Static(root string, config ...StaticConfig) fiber.Handler {
	return static.New(root, fiberConfig(nil, config))
}

// StaticFS creates a static file serving handler from an embedded filesystem
//
// Usage with embed.FS:
//
//	//go:embed static/*
//	var staticFS embed.FS
//
//	app.Get("/*", http.StaticFS(staticFS, http.StaticConfig{
//		IndexNames: []string{"index.html"},
//	}))
func StaticFS(filesystem fs.FS, config ...StaticConfig) fiber.Handler {
	return static.New("", fiberConfig(filesystem, config))
}
