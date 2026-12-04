package metrics

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.oease.dev/goe/v2/contract"
)

// errorRecorder keeps the names of the metrics the manager logs an error for.
type errorRecorder struct {
	*testLogger
	mu      sync.Mutex
	metrics []string
}

func (r *errorRecorder) Error(msg string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := 0; i+1 < len(args); i += 2 {
		if args[i] == "metric" {
			r.metrics = append(r.metrics, args[i+1].(string))
		}
	}
}

func (r *errorRecorder) With(...any) contract.Logger { return r }

func newRecordedManager(t *testing.T, registry *prometheus.Registry) (*Manager, *errorRecorder) {
	t.Helper()
	rec := &errorRecorder{testLogger: &testLogger{t: t}}
	if registry == nil {
		registry = prometheus.NewRegistry()
	}
	return newManager(NewConfig(newTestConfig()), rec, registry), rec
}

func exposition(t *testing.T, manager *Manager) string {
	t.Helper()
	rec := httptest.NewRecorder()
	manager.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	return rec.Body.String()
}

// A second registration of a name with other label names missed the manager's
// cache and panicked in MustRegister: per request, when it happens in a handler.
func TestManager_SameNameWithOtherLabelsDoesNotPanic(t *testing.T) {
	manager, rec := newRecordedManager(t, nil)

	first := manager.Counter("jobs_total", "Jobs.", "queue")
	first.WithLabelValues("mail").Inc()

	var second contract.Counter
	require.NotPanics(t, func() { second = manager.Counter("jobs_total", "Jobs.", "status") })
	require.NotPanics(t, func() {
		second.WithLabelValues("ok").Inc()
		second.WithLabelValues("ok").Add(3)
		second.Inc()
	}, "the metric returned does nothing")

	// Asking again neither panics nor logs again.
	require.NotPanics(t, func() { manager.Counter("jobs_total", "Jobs.", "status").WithLabelValues("ok").Inc() })
	assert.Equal(t, []string{"jobs_total"}, rec.metrics, "one error for the name")

	first.WithLabelValues("mail").Inc()
	body := exposition(t, manager)
	assert.Contains(t, body, `goe_jobs_total{queue="mail"} 2`, "the first registration keeps working")
	assert.NotContains(t, body, `status="ok"`)
}

// The label values of a vector are positional, so the same names in another
// order are not the same metric: reusing it would swap the values.
func TestManager_SameNameWithLabelsInAnotherOrderDoesNotPanic(t *testing.T) {
	manager, rec := newRecordedManager(t, nil)

	first := manager.Gauge("queue_depth", "Depth.", "queue", "region")
	first.WithLabelValues("mail", "eu").Set(7)

	var second contract.Gauge
	require.NotPanics(t, func() { second = manager.Gauge("queue_depth", "Depth.", "region", "queue") })
	require.NotPanics(t, func() { second.WithLabelValues("us", "sms").Set(1) })

	assert.Equal(t, []string{"queue_depth"}, rec.metrics)
	body := exposition(t, manager)
	assert.Contains(t, body, `goe_queue_depth{queue="mail",region="eu"} 7`)
	assert.NotContains(t, body, `queue="us"`, "values are not written under the wrong labels")
}

// A counter and a gauge, or a histogram, sharing a name.
func TestManager_SameNameAsAnotherTypeDoesNotPanic(t *testing.T) {
	buckets := []float64{1, 2}
	kinds := map[string]func(m *Manager, name string, labels ...string){
		"counter": func(m *Manager, name string, labels ...string) {
			c := m.Counter(name, "Help.", labels...)
			c.WithLabelValues(labels...).Inc()
			c.WithLabelValues(labels...).Add(2)
		},
		"gauge": func(m *Manager, name string, labels ...string) {
			g := m.Gauge(name, "Help.", labels...)
			g.WithLabelValues(labels...).Set(5)
			g.WithLabelValues(labels...).Inc()
			g.WithLabelValues(labels...).Dec()
			g.WithLabelValues(labels...).Add(1)
			g.WithLabelValues(labels...).Sub(1)
		},
		"histogram": func(m *Manager, name string, labels ...string) {
			m.Histogram(name, "Help.", buckets, labels...).WithLabelValues(labels...).Observe(1.5)
		},
	}
	// What the first registration alone exposes, per kind and with or
	// without a label.
	want := map[string][2]string{
		"counter":   {`goe_shared 3`, `goe_shared{kind="kind"} 3`},
		"gauge":     {`goe_shared 5`, `goe_shared{kind="kind"} 5`},
		"histogram": {`goe_shared_count 1`, `goe_shared_count{kind="kind"} 1`},
	}

	for first, registerFirst := range kinds {
		for second, registerSecond := range kinds {
			if first == second {
				continue
			}
			for i, labels := range [][]string{nil, {"kind"}} {
				t.Run(first+" then "+second+" "+[]string{"plain", "labelled"}[i], func(t *testing.T) {
					manager, rec := newRecordedManager(t, nil)

					registerFirst(manager, "shared", labels...)
					require.NotPanics(t, func() { registerSecond(manager, "shared", labels...) })
					require.NotPanics(t, func() { registerSecond(manager, "shared", labels...) })

					assert.Equal(t, []string{"shared"}, rec.metrics, "one error for the name")
					assert.Contains(t, exposition(t, manager), want[first][i],
						"the first registration is untouched by the second's writes")
				})
			}
		}
	}
}

// With an injected registry, the application may have registered the very
// metric GOE is asked for. The same collector is then used by both.
func TestManager_ReusesAnEqualCollectorOfTheApplication(t *testing.T) {
	registry := prometheus.NewRegistry()
	counter := prometheus.NewCounter(prometheus.CounterOpts{Name: "goe_orders_total", Help: "Orders."})
	counterVec := prometheus.NewCounterVec(prometheus.CounterOpts{Name: "goe_jobs_total", Help: "Jobs."}, []string{"queue"})
	gauge := prometheus.NewGauge(prometheus.GaugeOpts{Name: "goe_depth", Help: "Depth."})
	gaugeVec := prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "goe_workers", Help: "Workers."}, []string{"pool"})
	histogram := prometheus.NewHistogram(prometheus.HistogramOpts{Name: "goe_latency", Help: "Latency.", Buckets: []float64{1}})
	histogramVec := prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "goe_wait", Help: "Wait.", Buckets: []float64{1}}, []string{"queue"})
	registry.MustRegister(counter, counterVec, gauge, gaugeVec, histogram, histogramVec)
	counter.Inc()
	counterVec.WithLabelValues("mail").Inc()

	manager, rec := newRecordedManager(t, registry)
	require.NotPanics(t, func() {
		manager.Counter("orders_total", "Orders.").Inc()
		manager.Counter("jobs_total", "Jobs.", "queue").WithLabelValues("mail").Inc()
		manager.Gauge("depth", "Depth.").Set(4)
		manager.Gauge("workers", "Workers.", "pool").WithLabelValues("a").Set(2)
		manager.Histogram("latency", "Latency.", []float64{1}).Observe(0.5)
		manager.Histogram("wait", "Wait.", []float64{1}, "queue").WithLabelValues("mail").Observe(0.5)
	})

	assert.Empty(t, rec.metrics)
	body := exposition(t, manager)
	assert.Contains(t, body, "goe_orders_total 2", "the application's count and GOE's, in one collector")
	assert.Contains(t, body, `goe_jobs_total{queue="mail"} 2`)
	assert.Contains(t, body, "goe_depth 4")
	assert.Contains(t, body, `goe_workers{pool="a"} 2`)
	assert.Contains(t, body, "goe_latency_count 1")
	assert.Contains(t, body, `goe_wait_count{queue="mail"} 1`)
}

// The application's collector of another type under the name GOE is asked for.
func TestManager_ApplicationCollectorOfAnotherTypeDoesNotPanic(t *testing.T) {
	registry := prometheus.NewRegistry()
	appGauge := prometheus.NewGauge(prometheus.GaugeOpts{Name: "goe_orders_total", Help: "Orders."})
	registry.MustRegister(appGauge)
	appGauge.Set(40)

	manager, rec := newRecordedManager(t, registry)
	require.NotPanics(t, func() { manager.Counter("orders_total", "Orders.").Inc() })

	assert.Equal(t, []string{"orders_total"}, rec.metrics)
	assert.Contains(t, exposition(t, manager), "goe_orders_total 40", "the application's gauge is not written to")
}
