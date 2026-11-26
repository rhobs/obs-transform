package observability

import (
	"context"
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Metrics owns the server's Prometheus registry.
type Metrics struct {
	registry       *prometheus.Registry
	policies       *prometheus.CounterVec
	policyDuration *prometheus.HistogramVec
	lookups        *prometheus.HistogramVec
}

func NewMetrics() *Metrics {
	registry := prometheus.NewRegistry()
	policies := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "ext_proc_policy_evaluations_total",
		Help: "Prometheus policy executions by configured tenant, policy, and outcome.",
	}, []string{"tenant", "policy", "outcome"})
	policyDuration := prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "ext_proc_policy_duration_seconds",
		Help:    "Prometheus policy execution time by configured tenant and policy.",
		Buckets: prometheus.ExponentialBuckets(0.00001, 10, 6),
	}, []string{"tenant", "policy"})
	lookups := prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name: "ext_proc_alertmanager_lookup_duration_seconds",
		Help: "Alertmanager silence ownership lookup time by outcome.",
	}, []string{"outcome"})
	registry.MustRegister(policies, policyDuration, lookups,
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
	)
	return &Metrics{
		registry:       registry,
		policies:       policies,
		policyDuration: policyDuration,
		lookups:        lookups,
	}
}

type requestKey struct{}
type requestContext struct {
	metrics *Metrics
	tenant  string
}

// WithRequest scopes resource telemetry to this registry and a configured tenant.
func WithRequest(ctx context.Context, metrics *Metrics, tenant string) context.Context {
	return context.WithValue(ctx, requestKey{}, requestContext{metrics: metrics, tenant: tenant})
}

func Tenant(ctx context.Context) string {
	request, _ := ctx.Value(requestKey{}).(requestContext)
	return request.tenant
}

func ObservePolicy(ctx context.Context, policy, outcome string, elapsed time.Duration) {
	request, _ := ctx.Value(requestKey{}).(requestContext)
	if request.metrics == nil {
		return
	}
	request.metrics.policies.WithLabelValues(request.tenant, policy, outcome).Inc()
	request.metrics.policyDuration.WithLabelValues(request.tenant, policy).Observe(elapsed.Seconds())
}

func ObserveLookup(ctx context.Context, outcome string, elapsed time.Duration) {
	request, _ := ctx.Value(requestKey{}).(requestContext)
	if request.metrics != nil {
		request.metrics.lookups.WithLabelValues(outcome).Observe(elapsed.Seconds())
	}
}

func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.registry, promhttp.HandlerOpts{})
}
