package metrics

import (
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.oease.dev/goe/v2/contract"
)

// Manager implements the MetricsManager interface using Prometheus
type Manager struct {
	mu         sync.RWMutex
	registry   *prometheus.Registry
	config     *Config
	logger     contract.Logger
	counters   map[string]*prometheusCounter
	gauges     map[string]*prometheusGauge
	histograms map[string]*prometheusHistogram
}

// NewManager creates a new metrics manager with a registry of its own
func NewManager(config *Config, logger contract.Logger) *Manager {
	return newManager(config, logger, prometheus.NewRegistry())
}

// newManager creates a metrics manager registering into registry.
func newManager(config *Config, logger contract.Logger, registry *prometheus.Registry) *Manager {
	m := &Manager{
		registry:   registry,
		config:     config,
		logger:     logger,
		counters:   make(map[string]*prometheusCounter),
		gauges:     make(map[string]*prometheusGauge),
		histograms: make(map[string]*prometheusHistogram),
	}

	// Register Go runtime metrics
	if config.EnableGoMetrics() {
		m.registerOnce(collectors.NewGoCollector())
	}

	// Register process metrics
	if config.EnableProcessMetrics() {
		m.registerOnce(collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	}

	m.registerOnce(newBuildInfo(config.Namespace(), config.AppVersion()))

	return m
}

// registerOnce registers c, tolerating a registry — the application's own —
// that already holds an equal collector. When it holds a conflicting one (its
// own build_info, a Go collector set up differently), that one stays and c is
// left out, with a warning.
func (m *Manager) registerOnce(c prometheus.Collector) {
	err := m.registry.Register(c)
	if err == nil {
		return
	}
	if _, ok := errors.AsType[prometheus.AlreadyRegisteredError](err); ok {
		return
	}
	m.logger.Warn("Metrics collector not registered; the registry holds a conflicting one",
		"error", err.Error(),
	)
}

// register registers c for the metric name and returns the collector to use:
// c itself, or the equal collector the registry already holds (the
// application's own, in an injected registry). When the name is taken by a
// metric with other labels or of another type, or c cannot be registered at
// all, register logs an error and returns nil; the caller then hands out a
// metric that does nothing, and caches it, so the error is logged once.
func (m *Manager) register(name string, c prometheus.Collector) prometheus.Collector {
	err := m.registry.Register(c)
	if err == nil {
		return c
	}
	if registered, ok := errors.AsType[prometheus.AlreadyRegisteredError](err); ok {
		if sameMetric(registered.ExistingCollector, c) {
			return registered.ExistingCollector
		}
		// The registry compares label names as a set, and not the type.
		err = errors.New("the name is registered as another type of metric, or with its labels in another order")
	}
	m.logger.Error("Metric not registered; its values are dropped",
		"metric", name,
		"error", err.Error(),
	)
	return nil
}

// sameMetric reports whether existing can stand in for c: the same type of
// collector, described the same way, label order included. Label values are
// positional, so a vector with its labels in another order is another metric.
func sameMetric(existing, c prometheus.Collector) bool {
	return reflect.TypeOf(existing) == reflect.TypeOf(c) &&
		slices.Equal(descriptions(existing), descriptions(c))
}

// descriptions returns the descriptors of c as text.
func descriptions(c prometheus.Collector) []string {
	descs := make(chan *prometheus.Desc)
	go func() {
		c.Describe(descs)
		close(descs)
	}()
	var texts []string
	for desc := range descs {
		texts = append(texts, desc.String())
	}
	return texts
}

// Counter returns a counter metric by name, creating it if necessary. A name
// already in use with other labels, or by a gauge or histogram, cannot be
// registered again: an error is logged and the counter returned does nothing.
func (m *Manager) Counter(name, help string, labels ...string) contract.Counter {
	m.mu.Lock()
	defer m.mu.Unlock()

	key := m.metricKey(name, labels)
	if counter, exists := m.counters[key]; exists {
		return counter
	}

	opts := prometheus.CounterOpts{
		Namespace: m.config.Namespace(),
		Subsystem: m.config.Subsystem(),
		Name:      name,
		Help:      help,
	}

	var promCounter prometheus.Counter
	var promCounterVec *prometheus.CounterVec

	if len(labels) > 0 {
		if c := m.register(name, prometheus.NewCounterVec(opts, labels)); c != nil {
			promCounterVec = c.(*prometheus.CounterVec)
		}
	} else {
		if c := m.register(name, prometheus.NewCounter(opts)); c != nil {
			promCounter = c.(prometheus.Counter)
		}
	}

	counter := &prometheusCounter{
		counter:    promCounter,
		counterVec: promCounterVec,
	}
	m.counters[key] = counter
	return counter
}

// Gauge returns a gauge metric by name, creating it if necessary. As with
// Counter, a name that cannot be registered again gives a gauge that does
// nothing.
func (m *Manager) Gauge(name, help string, labels ...string) contract.Gauge {
	m.mu.Lock()
	defer m.mu.Unlock()

	key := m.metricKey(name, labels)
	if gauge, exists := m.gauges[key]; exists {
		return gauge
	}

	opts := prometheus.GaugeOpts{
		Namespace: m.config.Namespace(),
		Subsystem: m.config.Subsystem(),
		Name:      name,
		Help:      help,
	}

	var promGauge prometheus.Gauge
	var promGaugeVec *prometheus.GaugeVec

	if len(labels) > 0 {
		if c := m.register(name, prometheus.NewGaugeVec(opts, labels)); c != nil {
			promGaugeVec = c.(*prometheus.GaugeVec)
		}
	} else {
		if c := m.register(name, prometheus.NewGauge(opts)); c != nil {
			promGauge = c.(prometheus.Gauge)
		}
	}

	gauge := &prometheusGauge{
		gauge:    promGauge,
		gaugeVec: promGaugeVec,
	}
	m.gauges[key] = gauge
	return gauge
}

// Histogram returns a histogram metric by name, creating it if necessary. As
// with Counter, a name that cannot be registered again gives a histogram that
// does nothing.
func (m *Manager) Histogram(name, help string, buckets []float64, labels ...string) contract.Histogram {
	m.mu.Lock()
	defer m.mu.Unlock()

	key := m.metricKey(name, labels)
	if histogram, exists := m.histograms[key]; exists {
		return histogram
	}

	if buckets == nil {
		buckets = prometheus.DefBuckets
	}

	opts := prometheus.HistogramOpts{
		Namespace: m.config.Namespace(),
		Subsystem: m.config.Subsystem(),
		Name:      name,
		Help:      help,
		Buckets:   buckets,
	}

	var promHistogram prometheus.Histogram
	var promHistogramVec *prometheus.HistogramVec

	if len(labels) > 0 {
		if c := m.register(name, prometheus.NewHistogramVec(opts, labels)); c != nil {
			promHistogramVec = c.(*prometheus.HistogramVec)
		}
	} else {
		if c := m.register(name, prometheus.NewHistogram(opts)); c != nil {
			promHistogram = c.(prometheus.Histogram)
		}
	}

	histogram := &prometheusHistogram{
		histogram:    promHistogram,
		histogramVec: promHistogramVec,
	}
	m.histograms[key] = histogram
	return histogram
}

// Handler returns an HTTP handler for exposing metrics
func (m *Manager) Handler() http.Handler {
	return promhttp.HandlerFor(m.registry, promhttp.HandlerOpts{
		EnableOpenMetrics: true,
	})
}

// MustRegister registers custom collectors (must be prometheus.Collector compatible)
func (m *Manager) MustRegister(collectors ...any) {
	for _, c := range collectors {
		if pc, ok := c.(prometheus.Collector); ok {
			m.registry.MustRegister(pc)
		}
	}
}

// Registry returns the underlying Prometheus registry
func (m *Manager) Registry() *prometheus.Registry {
	return m.registry
}

// metricKey creates a unique key for a metric
func (m *Manager) metricKey(name string, labels []string) string {
	var key strings.Builder
	key.WriteString(name)
	for _, label := range labels {
		key.WriteString("_" + label)
	}
	return key.String()
}
