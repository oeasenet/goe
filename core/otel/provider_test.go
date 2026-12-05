package otel

import (
	"context"
	"fmt"
	"maps"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.oease.dev/goe/v2/contract"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// recordingLogger records the warnings logged through it.
type recordingLogger struct {
	*testLogger
	mu    sync.Mutex
	warns []string
}

func newRecordingLogger(t *testing.T) *recordingLogger {
	return &recordingLogger{testLogger: &testLogger{t: t}}
}

func (l *recordingLogger) Warn(msg string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.warns = append(l.warns, strings.TrimSpace(msg+" "+fmt.Sprintln(args...)))
}

func (l *recordingLogger) With(...any) contract.Logger { return l }

func (l *recordingLogger) warnings() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.warns)
}

// newProvider builds a provider that exports nowhere from the given settings.
func newProvider(t *testing.T, values map[string]any) (*Provider, *recordingLogger) {
	t.Helper()
	cfg := newTestConfig()
	cfg.values["OTEL_EXPORTER_TYPE"] = "none"
	maps.Copy(cfg.values, values)

	logger := newRecordingLogger(t)
	provider, err := NewProvider(context.Background(), NewConfig(cfg), logger)
	require.NoError(t, err)
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
	return provider, logger
}

// OTEL_PROPAGATORS is usually written with a space after the comma; the name
// after it must not be lost.
func TestNewProvider_PropagatorNamesAreTrimmed(t *testing.T) {
	provider, logger := newProvider(t, map[string]any{"OTEL_PROPAGATORS": "tracecontext, baggage ,"})

	assert.ElementsMatch(t, []string{"traceparent", "tracestate", "baggage"}, provider.TextMapPropagator().Fields())
	assert.Empty(t, logger.warnings())
}

func TestNewProvider_WarnsOnceForEachUnsupportedPropagator(t *testing.T) {
	provider, logger := newProvider(t, map[string]any{"OTEL_PROPAGATORS": "tracecontext,b3, jaeger,b3"})

	assert.ElementsMatch(t, []string{"traceparent", "tracestate"}, provider.TextMapPropagator().Fields(),
		"the supported ones are still used")

	warns := logger.warnings()
	require.Len(t, warns, 2, "one line per unsupported name")
	assert.Contains(t, warns[0], "OTEL_PROPAGATORS")
	assert.Contains(t, warns[0], "b3")
	assert.Contains(t, warns[1], "jaeger")
}

func TestNewProvider_NoWarningForTheDefaultPropagators(t *testing.T) {
	provider, logger := newProvider(t, nil)

	assert.ElementsMatch(t, []string{"traceparent", "tracestate", "baggage"}, provider.TextMapPropagator().Fields())
	assert.Empty(t, logger.warnings())
}

// gRPC and http/protobuf are exported. Asking for another protocol must say
// so rather than export over gRPC without a word.
func TestNewProvider_WarnsWhenTheOTLPProtocolIsNotSupported(t *testing.T) {
	// Nothing listens here and nothing is exported; the exporter connects
	// only when it has a span to send.
	otlp := map[string]any{"OTEL_EXPORTER_TYPE": "otlp", "OTEL_EXPORTER_OTLP_ENDPOINT": "127.0.0.1:1"}
	with := func(protocol string) map[string]any {
		values := maps.Clone(otlp)
		values["OTEL_EXPORTER_OTLP_PROTOCOL"] = protocol
		return values
	}

	_, logger := newProvider(t, with("http/json"))
	warns := logger.warnings()
	require.Len(t, warns, 1)
	assert.Contains(t, warns[0], "OTEL_EXPORTER_OTLP_PROTOCOL")
	assert.Contains(t, warns[0], "http/json")
	assert.Contains(t, warns[0], "gRPC")

	for _, protocol := range []string{"grpc", "GRPC", " grpc ", "http/protobuf", "HTTP/Protobuf", "http"} {
		_, logger = newProvider(t, with(protocol))
		assert.Empty(t, logger.warnings(), protocol)
	}

	_, logger = newProvider(t, otlp)
	assert.Empty(t, logger.warnings(), "unset")

	// The protocol plays no part when nothing is exported over OTLP.
	_, logger = newProvider(t, map[string]any{"OTEL_EXPORTER_TYPE": "none", "OTEL_EXPORTER_OTLP_PROTOCOL": "http/json"})
	assert.Empty(t, logger.warnings())
}

// The two ways an exporter's connection can begin.
const (
	plaintext = "plaintext" // the HTTP/2 preface gRPC sends without TLS
	overTLS   = "TLS"       // a TLS handshake record
	noConnect = "no connection"
)

// exporterConnection builds the OTLP exporter for an endpoint written with
// endpointFormat (%s is a listener's host:port), exports one span, and
// reports how the exporter opened its connection to that listener.
func exporterConnection(t *testing.T, endpointFormat string, values map[string]any) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = listener.Close() }()

	first := make(chan []byte, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		buf := make([]byte, 64)
		n, _ := conn.Read(buf)
		first <- buf[:n]
	}()

	cfg := newTestConfig()
	cfg.values["OTEL_EXPORTER_OTLP_ENDPOINT"] = fmt.Sprintf(endpointFormat, listener.Addr().String())
	maps.Copy(cfg.values, values)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	exporter, err := createOTLPExporter(ctx, NewConfig(cfg))
	if err != nil {
		return noConnect
	}

	// The listener is no collector, so the export itself fails; only the
	// start of the connection matters.
	exported := make(chan struct{})
	go func() {
		defer close(exported)
		_ = exporter.ExportSpans(ctx, tracetest.SpanStubs{{Name: "probe"}}.Snapshots())
	}()
	defer func() {
		cancel()
		<-exported
		_ = exporter.Shutdown(context.Background())
	}()

	select {
	case b := <-first:
		switch {
		case strings.HasPrefix(string(b), "PRI * HTTP/2.0"):
			return plaintext
		case strings.HasPrefix(string(b), "POST "):
			// OTLP over HTTP: the request line names the path it posts to.
			target, _, _ := strings.Cut(strings.TrimPrefix(string(b), "POST "), " ")
			return "POST " + target
		case len(b) > 0 && b[0] == 0x16:
			return overTLS
		}
		return fmt.Sprintf("unexpected bytes %q", b)
	case <-ctx.Done():
		return noConnect
	}
}

// OTEL_EXPORTER_OTLP_ENDPOINT is a URL in its standard form. The exporter
// must reach the host in it, and the scheme, not the insecure setting (which
// defaults to true), decides whether the connection uses TLS.
func TestCreateOTLPExporter_EndpointURL(t *testing.T) {
	tests := []struct {
		name     string
		endpoint string
		values   map[string]any
		want     string
	}{
		{"http URL", "http://%s", nil, plaintext},
		{"http URL with a path", "http://%s/v1/traces", nil, plaintext},
		{"http URL, insecure switched off", "http://%s", map[string]any{"OTEL_EXPORTER_OTLP_INSECURE": false}, plaintext},
		{"https URL", "https://%s", nil, overTLS},
		{"https URL, insecure switched on", "https://%s", map[string]any{"OTEL_EXPORTER_OTLP_INSECURE": true}, overTLS},
		{"uppercase scheme", "HTTPS://%s", nil, overTLS},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, exporterConnection(t, tt.endpoint, tt.values))
		})
	}
}

// A bare host:port keeps reading the insecure setting.
func TestCreateOTLPExporter_BareEndpointFollowsTheInsecureSetting(t *testing.T) {
	assert.Equal(t, plaintext, exporterConnection(t, "%s", nil), "insecure by default")
	assert.Equal(t, plaintext, exporterConnection(t, "%s", map[string]any{"OTEL_EXPORTER_OTLP_INSECURE": true}))
	assert.Equal(t, overTLS, exporterConnection(t, "%s", map[string]any{"OTEL_EXPORTER_OTLP_INSECURE": false}))
}

func TestCreateResource_CarriesTheConfiguredResourceAttributes(t *testing.T) {
	cfg := newTestConfig()
	cfg.values["OTEL_SERVICE_NAME"] = "orders"
	cfg.values["OTEL_SERVICE_VERSION"] = "2.3.4"
	cfg.values["OTEL_RESOURCE_ATTRIBUTES"] = "deployment.environment=production, cloud.region=us-east-1,service.name=elsewhere"

	res, err := createResource(context.Background(), NewConfig(cfg))
	require.NoError(t, err)

	attrs := map[string]string{}
	for _, kv := range res.Attributes() {
		attrs[string(kv.Key)] = kv.Value.String()
	}
	assert.Equal(t, "production", attrs["deployment.environment"])
	assert.Equal(t, "us-east-1", attrs["cloud.region"])
	assert.Equal(t, "orders", attrs["service.name"], "the service name GOE resolved is not replaced")
	assert.Equal(t, "2.3.4", attrs["service.version"])
}

// OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf exports over HTTP. The endpoint is
// the generic OTEL_EXPORTER_OTLP_ENDPOINT, so the traces path is appended to it
// as the OpenTelemetry specification says, also below a path the URL has.
func TestCreateOTLPExporter_HTTPProtobuf(t *testing.T) {
	httpProtocol := map[string]any{"OTEL_EXPORTER_OTLP_PROTOCOL": "http/protobuf"}
	tests := []struct {
		name     string
		endpoint string
		values   map[string]any
		want     string
	}{
		{"host:port", "%s", nil, "POST /v1/traces"},
		{"http URL", "http://%s", nil, "POST /v1/traces"},
		{"http URL ending in a slash", "http://%s/", nil, "POST /v1/traces"},
		{"http URL with a base path", "http://%s/otlp", nil, "POST /otlp/v1/traces"},
		{"https URL", "https://%s", nil, overTLS},
		{"host:port, insecure switched off", "%s", map[string]any{"OTEL_EXPORTER_OTLP_INSECURE": false}, overTLS},
		{"the alias http", "%s", map[string]any{"OTEL_EXPORTER_OTLP_PROTOCOL": "http"}, "POST /v1/traces"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			values := maps.Clone(httpProtocol)
			maps.Copy(values, tt.values)
			assert.Equal(t, tt.want, exporterConnection(t, tt.endpoint, values))
		})
	}
}

// Without an endpoint the default follows the protocol: 4317 for gRPC, 4318
// for HTTP, the ports collectors listen on.
func TestConfig_OTLPEndpointDefaultFollowsTheProtocol(t *testing.T) {
	cfg := newTestConfig()
	assert.Equal(t, "localhost:4317", NewConfig(cfg).OTLPEndpoint())

	cfg.values["OTEL_EXPORTER_OTLP_PROTOCOL"] = "http/protobuf"
	assert.Equal(t, "localhost:4318", NewConfig(cfg).OTLPEndpoint())

	cfg.values["OTEL_EXPORTER_OTLP_ENDPOINT"] = "collector:9999"
	assert.Equal(t, "collector:9999", NewConfig(cfg).OTLPEndpoint())
}

// OTEL_ENABLED=false, or the specification's OTEL_SDK_DISABLED=true, turns
// tracing off where WithOTel turned it on: nothing is exported, no span is
// recorded, the global providers are left alone, and goe.OTel() still works.
func TestNewProvider_Disabled(t *testing.T) {
	for name, values := range map[string]map[string]any{
		"OTEL_ENABLED=false":     {"OTEL_ENABLED": false},
		"OTEL_SDK_DISABLED=true": {"OTEL_SDK_DISABLED": true},
	} {
		t.Run(name, func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			require.NoError(t, err)
			defer func() { _ = listener.Close() }()
			connected := make(chan struct{}, 1)
			go func() {
				if conn, err := listener.Accept(); err == nil {
					_ = conn.Close()
					connected <- struct{}{}
				}
			}()

			cfg := newTestConfig()
			cfg.values["OTEL_EXPORTER_TYPE"] = "otlp"
			cfg.values["OTEL_EXPORTER_OTLP_ENDPOINT"] = listener.Addr().String()
			maps.Copy(cfg.values, values)

			before := otel.GetTracerProvider()
			provider, err := NewProvider(context.Background(), NewConfig(cfg), newRecordingLogger(t))
			require.NoError(t, err)
			assert.Same(t, before, otel.GetTracerProvider(), "the global tracer provider was replaced")

			_, span := provider.Tracer("test").Start(context.Background(), "work")
			assert.False(t, span.IsRecording(), "a disabled provider records nothing")
			span.End()

			require.NoError(t, provider.ForceFlush(context.Background()))
			require.NoError(t, provider.Shutdown(context.Background()))
			assert.NotNil(t, provider.TracerProvider())
			assert.NotNil(t, provider.TextMapPropagator())

			select {
			case <-connected:
				t.Fatal("a disabled provider connected to the collector")
			case <-time.After(200 * time.Millisecond):
			}
		})
	}
}

// A disabled module adds no middleware: no span work on any request.
func TestModule_DisabledRegistersNoMiddleware(t *testing.T) {
	cfg := newTestConfig()
	cfg.values["OTEL_ENABLED"] = false
	module, err := NewModule(context.Background(), cfg, newRecordingLogger(t))
	require.NoError(t, err)

	app := fiber.New()
	before := app.HandlersCount()
	module.RegisterMiddleware(app)
	assert.Equal(t, before, app.HandlersCount())
}

// Keys that were documented and never had an effect are retired. Setting one
// logs a warning naming it, so a deployment that still sets it finds out.
func TestNewModule_WarnsAboutRetiredKeys(t *testing.T) {
	cfg := newTestConfig()
	cfg.values["OTEL_EXPORTER_TYPE"] = "none"
	cfg.values["OTEL_TRACES_ENABLED"] = false
	cfg.values["OTEL_METRICS_ENABLED"] = true
	logger := newRecordingLogger(t)

	module, err := NewModule(context.Background(), cfg, logger)
	require.NoError(t, err)
	t.Cleanup(func() { _ = module.OnStop(context.Background()) })

	var retired []string
	for _, w := range logger.warnings() {
		if strings.HasPrefix(w, "Configuration key has no effect and is ignored") {
			retired = append(retired, w)
		}
	}
	require.Len(t, retired, 2)
	assert.Contains(t, retired[0]+retired[1], "OTEL_TRACES_ENABLED")
	assert.Contains(t, retired[0]+retired[1], "OTEL_METRICS_ENABLED")

	_, logger = newProvider(t, nil)
	assert.Empty(t, logger.warnings(), "no warning when none is set")
}
