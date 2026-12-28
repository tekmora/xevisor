package plugin

import (
	"sync"
	"sync/atomic"

	"github.com/prometheus/client_golang/prometheus"
)

// Adjustment outcome labels.
const (
	ResultApplied  = "applied"
	ResultIgnored  = "ignored"
	ResultRejected = "rejected"
)

// Fail-open reasons. Every one of these leaves the container unmodified.
const (
	ReasonOK                 = "ok"
	ReasonNoAnnotation       = "no_annotation"
	ReasonMalformed          = "malformed_annotation"
	ReasonNotSelected        = "container_not_selected"
	ReasonNoGPUDevice        = "no_gpu_device"
	ReasonMultipleGPUDevices = "multiple_gpu_devices"
	ReasonResolveFailed      = "device_resolution_failed"
	ReasonExceedsCapacity    = "exceeds_capacity"
	ReasonPanic              = "panic"
)

// Metrics is the plugin's Prometheus surface. Per-container gauges are dropped
// on RemoveContainer so a churning node cannot grow unbounded cardinality.
type Metrics struct {
	ready       prometheus.Gauge
	adjustments *prometheus.CounterVec
	configured  *prometheus.GaugeVec
	capacity    *prometheus.GaugeVec
	disconnects prometheus.Counter

	registered atomic.Bool

	mu    sync.Mutex
	byCtr map[string]prometheus.Labels
}

// NewMetrics registers the plugin metrics on reg.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		ready: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "xe_dmem_nri_ready",
			Help: "1 when the plugin is registered with the containerd NRI socket.",
		}),
		adjustments: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "xe_dmem_nri_adjustments_total",
			Help: "CreateContainer outcomes by result and reason.",
		}, []string{"result", "reason"}),
		configured: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "xe_dmem_nri_configured_max_bytes",
			Help: "dmem.max the plugin injected for a live container.",
		}, []string{"namespace", "pod", "container", "region"}),
		capacity: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "xe_dmem_nri_region_capacity_bytes",
			Help: "Observed dmem.capacity of a resolved VRAM region.",
		}, []string{"region"}),
		disconnects: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "xe_dmem_nri_disconnects_total",
			Help: "Times the NRI connection to containerd dropped.",
		}),
		byCtr: map[string]prometheus.Labels{},
	}
	reg.MustRegister(m.ready, m.adjustments, m.configured, m.capacity, m.disconnects)
	return m
}

// SetReady publishes plugin registration state.
func (m *Metrics) SetReady(ready bool) {
	m.registered.Store(ready)
	if ready {
		m.ready.Set(1)
		return
	}
	m.ready.Set(0)
}

// Ready reports whether the plugin is currently registered with containerd.
func (m *Metrics) Ready() bool { return m.registered.Load() }

// Disconnected records an NRI connection drop.
func (m *Metrics) Disconnected() {
	m.disconnects.Inc()
	m.SetReady(false)
}

// Outcome records one CreateContainer decision.
func (m *Metrics) Outcome(result, reason string) {
	m.adjustments.WithLabelValues(result, reason).Inc()
}

// Applied publishes the injected cap and the region capacity it was checked against.
func (m *Metrics) Applied(ctrID, namespace, pod, container, region string, maxBytes, capacity uint64) {
	labels := prometheus.Labels{
		"namespace": namespace, "pod": pod, "container": container, "region": region,
	}
	m.mu.Lock()
	m.byCtr[ctrID] = labels
	m.mu.Unlock()

	m.configured.With(labels).Set(float64(maxBytes))
	m.capacity.WithLabelValues(region).Set(float64(capacity))
}

// Forget drops the per-container series when the container goes away.
func (m *Metrics) Forget(ctrID string) {
	m.mu.Lock()
	labels, ok := m.byCtr[ctrID]
	delete(m.byCtr, ctrID)
	m.mu.Unlock()

	if ok {
		m.configured.Delete(labels)
	}
}
