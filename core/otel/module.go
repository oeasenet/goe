package otel

import (
	"context"
	"maps"
	"slices"

	"github.com/gofiber/fiber/v3"
	"go.oease.dev/goe/v2/contract"
	"go.uber.org/fx"
)

// Module represents the OpenTelemetry module for Fx
type Module struct {
	provider *Provider
	config   *Config
	logger   contract.Logger
}

// NewModule creates a new OpenTelemetry module
func NewModule(ctx context.Context, cfg contract.Config, logger contract.Logger) (*Module, error) {
	config := NewConfig(cfg)
	warnRetiredKeys(cfg, logger.With("module", "otel"))

	// Create provider
	provider, err := NewProvider(ctx, config, logger)
	if err != nil {
		return nil, err
	}

	return &Module{
		provider: provider,
		config:   config,
		logger:   logger.With("module", "otel"),
	}, nil
}

// Name returns the module name
func (m *Module) Name() string {
	return "otel"
}

// OnStart is called when the module starts
func (m *Module) OnStart(ctx context.Context) error {
	if !m.provider.enabled() {
		return nil
	}
	m.logger.Info("OpenTelemetry module started",
		"service", m.config.ServiceName(),
		"exporter", m.config.ExporterType(),
	)
	return nil
}

// OnStop is called when the module stops
func (m *Module) OnStop(ctx context.Context) error {
	m.logger.Debug("Shutting down OpenTelemetry module")
	return m.provider.Shutdown(ctx)
}

// Provider returns the OpenTelemetry provider
func (m *Module) Provider() contract.OTelProvider {
	return m.provider
}

// RegisterMiddleware registers the OpenTelemetry tracing middleware. With
// tracing disabled it registers nothing, so requests carry no tracing cost.
func (m *Module) RegisterMiddleware(app *fiber.App) {
	if !m.provider.enabled() {
		return
	}
	cfg := DefaultMiddlewareConfig(m.config.ServiceName())
	cfg.Tracer = m.provider.Tracer(m.config.ServiceName())
	cfg.Propagators = m.provider.TextMapPropagator()

	// Skip health and metrics endpoints from tracing
	cfg.Skip = func(c fiber.Ctx) bool {
		path := c.Path()
		return path == "/health" ||
			path == "/health/live" ||
			path == "/health/ready" ||
			path == "/metrics"
	}

	app.Use(Middleware(cfg))
}

// ModuleParams contains dependencies for the OpenTelemetry module
type ModuleParams struct {
	fx.In

	Lifecycle fx.Lifecycle
	Config    contract.Config
	Logger    contract.Logger
}

// ModuleResult contains the outputs provided by the OpenTelemetry module
type ModuleResult struct {
	fx.Out

	Module   *Module `group:"modules"`
	Provider contract.OTelProvider
}

// ProvideModule creates the Fx provider for the OpenTelemetry module
func ProvideModule(params ModuleParams) (ModuleResult, error) {
	ctx := context.Background()
	module, err := NewModule(ctx, params.Config, params.Logger)
	if err != nil {
		return ModuleResult{}, err
	}

	return ModuleResult{
		Module:   module,
		Provider: module.Provider(),
	}, nil
}

// FxModule returns the Fx module options for the OpenTelemetry module
func FxModule() fx.Option {
	return fx.Module("otel",
		fx.Provide(ProvideModule),
	)
}

// retiredKeys are configuration keys that were documented but never had an
// effect, mapped to what to use instead ("" when there is nothing to use).
var retiredKeys = map[string]string{
	"OTEL_TRACES_ENABLED":  "OTEL_ENABLED",
	"OTEL_METRICS_ENABLED": "",
}

// warnRetiredKeys logs one warning for each retired key that is set, so a
// deployment that still sets one learns that it does nothing.
func warnRetiredKeys(cfg contract.Config, logger contract.Logger) {
	for _, key := range slices.Sorted(maps.Keys(retiredKeys)) {
		if !cfg.Has(key) {
			continue
		}
		fields := []any{"key", key}
		if use := retiredKeys[key]; use != "" {
			fields = append(fields, "use", use)
		}
		logger.Warn("Configuration key has no effect and is ignored", fields...)
	}
}
