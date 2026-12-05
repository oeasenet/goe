package otel

import (
	"context"
	"fmt"
	"net/url"
	"path"
	"slices"
	"strings"

	"go.oease.dev/goe/v2/contract"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/exporters/stdout/stdouttrace"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
)

// Provider implements the OTelProvider interface
type Provider struct {
	// tracerProvider is nil when tracing is disabled (Config.Enabled).
	tracerProvider *sdktrace.TracerProvider
	propagator     propagation.TextMapPropagator
	config         *Config
	logger         contract.Logger
}

// NewProvider creates a new OpenTelemetry provider.
//
// With tracing disabled (Config.Enabled) it builds no exporter, records no
// span and leaves the global providers alone; its tracers are no-ops, so code
// that traces through goe.OTel() keeps working unchanged.
func NewProvider(ctx context.Context, config *Config, logger contract.Logger) (*Provider, error) {
	if !config.Enabled() {
		logger.Info("OpenTelemetry disabled; spans are neither recorded nor exported",
			"service", config.ServiceName(),
		)
		return &Provider{
			propagator: createPropagator(config, logger),
			config:     config,
			logger:     logger,
		}, nil
	}

	// Create resource
	res, err := createResource(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("failed to create resource: %w", err)
	}

	// Create trace exporter
	exporter, err := createTraceExporter(ctx, config, logger)
	if err != nil {
		return nil, fmt.Errorf("failed to create trace exporter: %w", err)
	}

	// Create sampler
	sampler := createSampler(config)

	// Create tracer provider
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithSampler(sampler),
		sdktrace.WithResource(res),
		sdktrace.WithBatcher(exporter),
	)

	// Create propagator
	propagator := createPropagator(config, logger)

	// Set global providers
	otel.SetTracerProvider(tp)
	otel.SetTextMapPropagator(propagator)

	logger.Info("OpenTelemetry provider initialized",
		"service", config.ServiceName(),
		"version", config.ServiceVersion(),
		"exporter", config.ExporterType(),
		"endpoint", config.OTLPEndpoint(),
	)

	return &Provider{
		tracerProvider: tp,
		propagator:     propagator,
		config:         config,
		logger:         logger,
	}, nil
}

// TracerProvider returns the OpenTelemetry tracer provider; a no-op one when
// tracing is disabled.
func (p *Provider) TracerProvider() trace.TracerProvider {
	if p.tracerProvider == nil {
		return noop.NewTracerProvider()
	}
	return p.tracerProvider
}

// Tracer returns a named tracer for creating spans
func (p *Provider) Tracer(name string, opts ...trace.TracerOption) trace.Tracer {
	return p.TracerProvider().Tracer(name, opts...)
}

// enabled reports whether the provider records and exports spans.
func (p *Provider) enabled() bool {
	return p.tracerProvider != nil
}

// TextMapPropagator returns the text map propagator for context propagation
func (p *Provider) TextMapPropagator() propagation.TextMapPropagator {
	return p.propagator
}

// Shutdown gracefully shuts down the OpenTelemetry provider
func (p *Provider) Shutdown(ctx context.Context) error {
	if p.tracerProvider == nil {
		return nil
	}
	p.logger.Debug("Shutting down OpenTelemetry provider")
	return p.tracerProvider.Shutdown(ctx)
}

// ForceFlush forces a flush of pending spans
func (p *Provider) ForceFlush(ctx context.Context) error {
	if p.tracerProvider == nil {
		return nil
	}
	return p.tracerProvider.ForceFlush(ctx)
}

// createResource creates an OpenTelemetry resource
func createResource(ctx context.Context, config *Config) (*resource.Resource, error) {
	var attrs []resource.Option

	// Custom resource attributes, all as strings. They come first: a later
	// option wins, so the service name and version resolved by the config
	// are not replaced by a service.name given here.
	if customAttrs := config.ResourceAttributes(); len(customAttrs) > 0 {
		custom := make([]attribute.KeyValue, 0, len(customAttrs))
		for key, value := range customAttrs {
			custom = append(custom, attribute.String(key, value))
		}
		attrs = append(attrs, resource.WithAttributes(custom...))
	}

	attrs = append(attrs,
		resource.WithAttributes(
			semconv.ServiceName(config.ServiceName()),
			semconv.ServiceVersion(config.ServiceVersion()),
		),
		resource.WithHost(),
		resource.WithTelemetrySDK(),
	)

	return resource.New(ctx, attrs...)
}

// createTraceExporter creates a trace exporter based on configuration
func createTraceExporter(ctx context.Context, config *Config, logger contract.Logger) (sdktrace.SpanExporter, error) {
	switch config.ExporterType() {
	case "stdout":
		return stdouttrace.New(stdouttrace.WithPrettyPrint())
	case "none":
		return &noopExporter{}, nil
	default: // "otlp", and any other value
		if config.otlpProtocol() == "" {
			logger.Warn("Unsupported OTEL_EXPORTER_OTLP_PROTOCOL; supported are grpc and http/protobuf, exporting over gRPC",
				"protocol", config.OTLPProtocol(),
			)
		}
		return createOTLPExporter(ctx, config)
	}
}

// createOTLPExporter creates an OTLP trace exporter. An endpoint written as an
// http or https URL, the standard form of OTEL_EXPORTER_OTLP_ENDPOINT, has its
// scheme decide whether the connection uses TLS. For a bare host:port the
// insecure setting decides.
func createOTLPExporter(ctx context.Context, config *Config) (sdktrace.SpanExporter, error) {
	if config.otlpProtocol() == protocolHTTPProtobuf {
		return createOTLPHTTPExporter(ctx, config)
	}

	var opts []otlptracegrpc.Option

	if endpoint := config.OTLPEndpoint(); isEndpointURL(endpoint) {
		// WithInsecure is left out here: it would override the scheme and
		// send to an https endpoint in plaintext.
		opts = append(opts, otlptracegrpc.WithEndpointURL(endpoint))
	} else {
		opts = append(opts, otlptracegrpc.WithEndpoint(endpoint))
		if config.OTLPInsecure() {
			opts = append(opts, otlptracegrpc.WithInsecure())
		}
	}

	if headers := config.OTLPHeaders(); len(headers) > 0 {
		opts = append(opts, otlptracegrpc.WithHeaders(headers))
	}

	return otlptracegrpc.New(ctx, opts...)
}

// otlpTracesPath is the path OTLP over HTTP posts traces to, below the
// endpoint's own path.
const otlpTracesPath = "v1/traces"

// createOTLPHTTPExporter creates the OTLP exporter for http/protobuf. The
// endpoint is the generic OTEL_EXPORTER_OTLP_ENDPOINT, so, as the
// OpenTelemetry specification says for it, the traces path is appended to a
// URL's path: http://collector:4318/otlp posts to /otlp/v1/traces. As for gRPC,
// the scheme of a URL decides TLS and the insecure setting applies to a bare
// host:port, which posts to /v1/traces.
func createOTLPHTTPExporter(ctx context.Context, config *Config) (sdktrace.SpanExporter, error) {
	var opts []otlptracehttp.Option

	if endpoint := config.OTLPEndpoint(); isEndpointURL(endpoint) {
		u, _ := url.Parse(endpoint) // isEndpointURL parsed it already
		u.Path = path.Join("/", u.Path, otlpTracesPath)
		opts = append(opts, otlptracehttp.WithEndpointURL(u.String()))
	} else {
		opts = append(opts, otlptracehttp.WithEndpoint(endpoint))
		if config.OTLPInsecure() {
			opts = append(opts, otlptracehttp.WithInsecure())
		}
	}

	if headers := config.OTLPHeaders(); len(headers) > 0 {
		opts = append(opts, otlptracehttp.WithHeaders(headers))
	}

	return otlptracehttp.New(ctx, opts...)
}

// isEndpointURL reports whether endpoint is an http or https URL rather than a
// bare host:port.
func isEndpointURL(endpoint string) bool {
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	return scheme == "http" || scheme == "https"
}

// createSampler creates a trace sampler based on configuration
func createSampler(config *Config) sdktrace.Sampler {
	samplerArg := config.TraceSamplerArg()

	switch config.TraceSampler() {
	case "always_on":
		return sdktrace.AlwaysSample()
	case "always_off":
		return sdktrace.NeverSample()
	case "traceidratio":
		return sdktrace.TraceIDRatioBased(samplerArg)
	case "parentbased_always_on":
		return sdktrace.ParentBased(sdktrace.AlwaysSample())
	case "parentbased_always_off":
		return sdktrace.ParentBased(sdktrace.NeverSample())
	case "parentbased_traceidratio":
		return sdktrace.ParentBased(sdktrace.TraceIDRatioBased(samplerArg))
	default:
		return sdktrace.ParentBased(sdktrace.TraceIDRatioBased(samplerArg))
	}
}

// createPropagator creates a text map propagator based on configuration. A
// name it does not support is left out, with one warning per name.
func createPropagator(config *Config, logger contract.Logger) propagation.TextMapPropagator {
	propagators := config.Propagators()
	var props []propagation.TextMapPropagator
	var unsupported []string

	for _, p := range propagators {
		switch p {
		case "tracecontext":
			props = append(props, propagation.TraceContext{})
		case "baggage":
			props = append(props, propagation.Baggage{})
		default:
			if !slices.Contains(unsupported, p) {
				unsupported = append(unsupported, p)
				logger.Warn("Unsupported propagator in OTEL_PROPAGATORS ignored",
					"propagator", p,
					"supported", "tracecontext, baggage",
				)
			}
		}
	}

	if len(props) == 0 {
		// Default to W3C Trace Context and Baggage
		return propagation.NewCompositeTextMapPropagator(
			propagation.TraceContext{},
			propagation.Baggage{},
		)
	}

	return propagation.NewCompositeTextMapPropagator(props...)
}

// noopExporter is a no-op span exporter
type noopExporter struct{}

func (e *noopExporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	return nil
}

func (e *noopExporter) Shutdown(ctx context.Context) error {
	return nil
}
