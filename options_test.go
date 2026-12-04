package goe

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	goecache "go.oease.dev/goe/v2/core/cache"
	goehttp "go.oease.dev/goe/v2/core/http"
)

// resetInstance clears the package-level singleton so each subtest starts from
// a clean container, matching the convention in config_override_test.go.
func resetInstance() {
	instance.app = nil
	instance.config = nil
	instance.logger = nil
	instance.http = nil
}

func TestOptions_HTTPCodeFirstConfig(t *testing.T) {
	_ = os.Unsetenv("HTTP_PORT")
	_ = os.Unsetenv("FIBER_SERVER_HEADER")

	t.Run("supplying HTTP options enables the module", func(t *testing.T) {
		defer resetInstance()

		_ = New(Options{
			// Deliberately no WithHTTP: true. Passing options is an
			// unambiguous request for the module.
			HTTP: []goehttp.Option{
				goehttp.WithServerHeader("implied"),
			},
		})

		kernel := HTTP()
		if kernel == nil {
			t.Fatal("expected the HTTP module to be enabled by the presence of HTTP options")
		}
		if got := kernel.App().Config().ServerHeader; got != "implied" {
			t.Errorf("expected options to reach the kernel, got ServerHeader %q", got)
		}
	})

	t.Run("options are threaded through to the fiber app", func(t *testing.T) {
		defer resetInstance()

		_ = New(Options{
			HTTP: []goehttp.Option{
				goehttp.WithServerHeader("from-code"),
				goehttp.WithBodyLimit(9 << 20),
				goehttp.WithStrictRouting(true),
			},
		})

		cfg := HTTP().App().Config()
		if cfg.ServerHeader != "from-code" {
			t.Errorf("expected ServerHeader from-code, got %q", cfg.ServerHeader)
		}
		if cfg.BodyLimit != 9<<20 {
			t.Errorf("expected BodyLimit %d, got %d", 9<<20, cfg.BodyLimit)
		}
		if !cfg.StrictRouting {
			t.Error("expected StrictRouting to be enabled")
		}
	})

	t.Run("code options win over ConfigOverrides", func(t *testing.T) {
		defer resetInstance()

		// ConfigOverrides feed the environment layer, which options sit above.
		_ = New(Options{
			ConfigOverrides: map[string]any{"FIBER_SERVER_HEADER": "from-env"},
			HTTP: []goehttp.Option{
				goehttp.WithServerHeader("from-code"),
			},
		})

		if got := HTTP().App().Config().ServerHeader; got != "from-code" {
			t.Errorf("expected code to win over the environment layer, got %q", got)
		}
	})

	t.Run("environment still fills gaps", func(t *testing.T) {
		defer resetInstance()

		_ = New(Options{
			ConfigOverrides: map[string]any{"FIBER_SERVER_HEADER": "from-env"},
			HTTP: []goehttp.Option{
				goehttp.WithBodyLimit(7 << 20), // unrelated field
			},
		})

		cfg := HTTP().App().Config()
		if cfg.ServerHeader != "from-env" {
			t.Errorf("expected the environment to supply ServerHeader, got %q", cfg.ServerHeader)
		}
		if cfg.BodyLimit != 7<<20 {
			t.Errorf("expected BodyLimit %d, got %d", 7<<20, cfg.BodyLimit)
		}
	})

	t.Run("WithHTTP alone still works", func(t *testing.T) {
		defer resetInstance()

		_ = New(Options{WithHTTP: true})

		if HTTP() == nil {
			t.Fatal("expected the HTTP module to be enabled")
		}
		if got := HTTP().App().Config().ServerHeader; got != "Goe" {
			t.Errorf("expected the GOE default ServerHeader, got %q", got)
		}
	})
}

// An Option that fails discards every option of its module, so the app must
// not start on what is left: the environment-only configuration.
func TestOptions_InvalidOptionAbortsStart(t *testing.T) {
	t.Run("http", func(t *testing.T) {
		defer resetInstance()

		app := New(Options{
			HTTP: []goehttp.Option{
				goehttp.WithHost("127.0.0.1"),
				goehttp.WithPort(0),
				goehttp.WithDisableStartupMessage(true),
				goehttp.WithBodyLimit(0),
			},
		})
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		err := app.Start(ctx)
		if err == nil {
			_ = app.Stop(ctx)
			t.Fatal("expected Start to fail on the invalid HTTP option")
		}
		if !strings.Contains(err.Error(), "WithBodyLimit") {
			t.Errorf("expected the error to name the option, got: %v", err)
		}
	})

	t.Run("cache", func(t *testing.T) {
		defer resetInstance()

		app := New(Options{
			Cache: []goecache.Option{goecache.WithRedisPort(-1)},
		})
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		err := app.Start(ctx)
		if err == nil {
			_ = app.Stop(ctx)
			t.Fatal("expected Start to fail on the invalid cache option")
		}
		if !strings.Contains(err.Error(), "WithRedisPort") {
			t.Errorf("expected the error to name the option, got: %v", err)
		}
	})
}
