package otel

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.oease.dev/goe/v2/contract"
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

func TestCreateResource_CarriesTheConfiguredResourceAttributes(t *testing.T) {
	cfg := newTestConfig()
	cfg.values["OTEL_SERVICE_NAME"] = "orders"
	cfg.values["OTEL_SERVICE_VERSION"] = "2.3.4"
	cfg.values["OTEL_RESOURCE_ATTRIBUTES"] = "deployment.environment=production, cloud.region=us-east-1,service.name=elsewhere"

	res, err := createResource(context.Background(), NewConfig(cfg))
	require.NoError(t, err)

	attrs := map[string]string{}
	for _, kv := range res.Attributes() {
		attrs[string(kv.Key)] = kv.Value.Emit()
	}
	assert.Equal(t, "production", attrs["deployment.environment"])
	assert.Equal(t, "us-east-1", attrs["cloud.region"])
	assert.Equal(t, "orders", attrs["service.name"], "the service name GOE resolved is not replaced")
	assert.Equal(t, "2.3.4", attrs["service.version"])
}
