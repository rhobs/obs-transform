package observability

import (
	"net/http"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Metrics owns the server's Prometheus registry.
type Metrics struct {
	registry *prometheus.Registry
	streams  *prometheus.CounterVec
	messages *prometheus.CounterVec
}

func NewMetrics() *Metrics {
	registry := prometheus.NewRegistry()
	streams := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "ext_proc_streams_total",
		Help: "Completed external processing streams by gRPC status code.",
	}, []string{"code"})
	messages := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "ext_proc_messages_total",
		Help: "External processing messages received by stage.",
	}, []string{"stage"})
	registry.MustRegister(streams, messages,
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
	)
	return &Metrics{registry: registry, streams: streams, messages: messages}
}

func (m *Metrics) ObserveStream(code string) {
	m.streams.WithLabelValues(code).Inc()
}

func (m *Metrics) ObserveMessage(stage string) {
	m.messages.WithLabelValues(stage).Inc()
}

func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.registry, promhttp.HandlerOpts{})
}
