package otel

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"go.oease.dev/goe/v2/contract"
)

// Config holds configuration for the OpenTelemetry module
type Config struct {
	config contract.Config
}

// NewConfig creates a new OpenTelemetry configuration from the application config
func NewConfig(cfg contract.Config) *Config {
	return &Config{config: cfg}
}

// Enabled returns whether OpenTelemetry is enabled
func (c *Config) Enabled() bool {
	if c.config.Has("OTEL_ENABLED") {
		return c.config.GetBool("OTEL_ENABLED")
	}
	return true // Enabled by default when WithOTel is set
}

// ServiceName returns the service name
func (c *Config) ServiceName() string {
	// Check OTEL_SERVICE_NAME first, then fall back to APP_NAME
	name := c.config.GetString("OTEL_SERVICE_NAME")
	if name == "" {
		name = c.config.GetString("APP_NAME")
	}
	if name == "" {
		return "goe-app"
	}
	return name
}

// ServiceVersion returns the service version
func (c *Config) ServiceVersion() string {
	version := c.config.GetString("OTEL_SERVICE_VERSION")
	if version == "" {
		version = c.config.GetString("APP_VERSION")
	}
	if version == "" {
		return "1.0.0"
	}
	return version
}

// TracesEnabled returns whether traces are enabled
func (c *Config) TracesEnabled() bool {
	if c.config.Has("OTEL_TRACES_ENABLED") {
		return c.config.GetBool("OTEL_TRACES_ENABLED")
	}
	return true // Enabled by default
}

// MetricsEnabled returns whether OTel metrics export is enabled
func (c *Config) MetricsEnabled() bool {
	if c.config.Has("OTEL_METRICS_ENABLED") {
		return c.config.GetBool("OTEL_METRICS_ENABLED")
	}
	return false // Disabled by default (use Prometheus metrics instead)
}

// TraceSampler returns the trace sampling strategy
func (c *Config) TraceSampler() string {
	sampler := c.config.GetString("OTEL_TRACES_SAMPLER")
	if sampler == "" {
		return "parentbased_traceidratio"
	}
	return sampler
}

// TraceSamplerArg returns the argument for ratio-based samplers: the ratio in
// OTEL_TRACES_SAMPLER_ARG, where an explicit 0 samples nothing, or 0.1 when
// it is unset, empty, negative or not a number.
func (c *Config) TraceSamplerArg() float64 {
	const defaultRatio = 0.1 // 10% sampling

	arg := c.config.GetFloat64("OTEL_TRACES_SAMPLER_ARG")
	if arg < 0 || math.IsNaN(arg) {
		return defaultRatio
	}
	// GetFloat64 also reads zero for a value that is missing or does not
	// parse; only a zero that was written means "sample nothing".
	if arg == 0 && !c.isWrittenZero("OTEL_TRACES_SAMPLER_ARG") {
		return defaultRatio
	}
	return arg
}

// isWrittenZero reports whether key holds a value that is the number zero,
// as text or as a number.
func (c *Config) isWrittenZero(key string) bool {
	val := c.config.Get(key)
	if val == nil {
		return false
	}
	f, err := strconv.ParseFloat(fmt.Sprint(val), 64)
	return err == nil && f == 0
}

// ExporterType returns the exporter type (otlp, stdout, none)
func (c *Config) ExporterType() string {
	exporter := c.config.GetString("OTEL_EXPORTER_TYPE")
	if exporter == "" {
		exporter = c.config.GetString("OTEL_EXPORTER")
		if exporter == "" {
			return "otlp"
		}
	}
	return exporter
}

// OTLPEndpoint returns the OTLP collector endpoint: a host:port, or an http or
// https URL such as http://collector:4317
func (c *Config) OTLPEndpoint() string {
	endpoint := c.config.GetString("OTEL_EXPORTER_OTLP_ENDPOINT")
	if endpoint == "" {
		return "localhost:4317"
	}
	return endpoint
}

// OTLPProtocol returns the OTLP protocol asked for. Only grpc is implemented;
// the provider warns about any other value and exports over gRPC.
func (c *Config) OTLPProtocol() string {
	protocol := c.config.GetString("OTEL_EXPORTER_OTLP_PROTOCOL")
	if protocol == "" {
		return "grpc"
	}
	return protocol
}

// OTLPInsecure returns whether TLS should be disabled. It applies to an
// endpoint given as host:port; the scheme of an http or https URL decides for
// itself.
func (c *Config) OTLPInsecure() bool {
	if c.config.Has("OTEL_EXPORTER_OTLP_INSECURE") {
		return c.config.GetBool("OTEL_EXPORTER_OTLP_INSECURE")
	}
	return true // Insecure by default for local development
}

// OTLPHeaders returns additional headers for OTLP requests
func (c *Config) OTLPHeaders() map[string]string {
	headers := c.config.GetString("OTEL_EXPORTER_OTLP_HEADERS")
	if headers == "" {
		return nil
	}

	result := make(map[string]string)
	pairs := strings.SplitSeq(headers, ",")
	for pair := range pairs {
		parts := strings.SplitN(pair, "=", 2)
		if len(parts) == 2 {
			result[strings.TrimSpace(parts[0])] = strings.TrimSpace(parts[1])
		}
	}
	return result
}

// Propagators returns the list of propagators to use: the comma-separated
// names in OTEL_PROPAGATORS, trimmed and without the empty ones, or
// tracecontext and baggage when there is none.
func (c *Config) Propagators() []string {
	var names []string
	for name := range strings.SplitSeq(c.config.GetString("OTEL_PROPAGATORS"), ",") {
		if name = strings.TrimSpace(name); name != "" {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return []string{"tracecontext", "baggage"}
	}
	return names
}

// ResourceAttributes returns additional resource attributes
func (c *Config) ResourceAttributes() map[string]string {
	attrs := c.config.GetString("OTEL_RESOURCE_ATTRIBUTES")
	if attrs == "" {
		return nil
	}

	result := make(map[string]string)
	pairs := strings.SplitSeq(attrs, ",")
	for pair := range pairs {
		parts := strings.SplitN(pair, "=", 2)
		if len(parts) == 2 {
			result[strings.TrimSpace(parts[0])] = strings.TrimSpace(parts[1])
		}
	}
	return result
}

// ToContractConfig converts to contract.OTelConfig
func (c *Config) ToContractConfig() contract.OTelConfig {
	return contract.OTelConfig{
		Enabled:            c.Enabled(),
		ServiceName:        c.ServiceName(),
		ServiceVersion:     c.ServiceVersion(),
		TracesEnabled:      c.TracesEnabled(),
		MetricsEnabled:     c.MetricsEnabled(),
		TraceSampler:       c.TraceSampler(),
		TraceSamplerArg:    c.TraceSamplerArg(),
		ExporterType:       c.ExporterType(),
		OTLPEndpoint:       c.OTLPEndpoint(),
		OTLPProtocol:       c.OTLPProtocol(),
		OTLPInsecure:       c.OTLPInsecure(),
		OTLPHeaders:        c.OTLPHeaders(),
		Propagators:        c.Propagators(),
		ResourceAttributes: c.ResourceAttributes(),
	}
}
