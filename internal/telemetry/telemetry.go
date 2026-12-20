// Package telemetry wires OpenTelemetry: metrics (exposed for Prometheus at /metrics and,
// when OTEL_EXPORTER_OTLP_ENDPOINT is set, pushed over OTLP), traces (OTLP only; spans exist
// either way so logs can carry trace ids), and a log handler that correlates and redacts.
//
// Label policy: metrics carry only low-cardinality labels (route template, operation type,
// result, phase). Never an id, a tenant, a path or a SQL statement.
package telemetry

import (
	"context"
	"crypto/subtle"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	otelprom "go.opentelemetry.io/otel/exporters/prometheus"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.40.0"
	"go.opentelemetry.io/otel/trace"
)

// Snapshot is a point-in-time view of the system that the gauges report.
type Snapshot struct {
	OperationsByState map[string]int
	// OldestUnfinishedAge is how long the oldest pending or running operation has existed; 0 if none.
	OldestUnfinishedAge time.Duration
	InstancesByPhase    map[string]int
	AgentsAlive         int
	AgentsLost          int
}

// Sampler produces a Snapshot. It is called at most once per CacheFor, however often gauges are read.
type Sampler func(ctx context.Context) (Snapshot, error)

type Config struct {
	Service string
	Version string
	// Sampler feeds the gauges; nil means no gauges.
	Sampler Sampler
	// CacheFor is how long a Snapshot is reused (default 5s).
	CacheFor time.Duration
	// OTLP turns on pushing over OTLP/HTTP. By default it is on when OTEL_EXPORTER_OTLP_ENDPOINT is set.
	OTLP *bool
}

type Telemetry struct {
	Meter    metric.Meter
	Tracer   trace.Tracer
	Registry *prometheus.Registry
	M        *Metrics

	shutdown []func(context.Context) error
}

var propagator = propagation.TraceContext{}

// New builds the providers and instruments.
func New(ctx context.Context, c Config) (*Telemetry, error) {
	if c.Service == "" {
		c.Service = "marquire"
	}

	if c.CacheFor == 0 {
		c.CacheFor = 5 * time.Second
	}

	res, err := resource.Merge(resource.Default(), resource.NewSchemaless(semconv.ServiceName(c.Service), semconv.ServiceVersion(c.Version)))
	if err != nil {
		return nil, err
	}
	t := &Telemetry{Registry: prometheus.NewRegistry()}

	promReader, err := otelprom.New(otelprom.WithRegisterer(t.Registry), otelprom.WithoutScopeInfo(), otelprom.WithoutTargetInfo())
	if err != nil {
		return nil, err
	}
	mopts := []sdkmetric.Option{sdkmetric.WithResource(res), sdkmetric.WithReader(promReader)}
	topts := []sdktrace.TracerProviderOption{sdktrace.WithResource(res), sdktrace.WithSampler(sdktrace.ParentBased(sdktrace.AlwaysSample()))}

	push := os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") != "" || os.Getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT") != ""
	if c.OTLP != nil {
		push = *c.OTLP
	}

	if push {
		me, err := otlpmetrichttp.New(ctx)
		if err != nil {
			return nil, err
		}
		mopts = append(mopts, sdkmetric.WithReader(sdkmetric.NewPeriodicReader(me, sdkmetric.WithInterval(15*time.Second))))

		te, err := otlptracehttp.New(ctx)
		if err != nil {
			return nil, err
		}
		topts = append(topts, sdktrace.WithBatcher(te))
	}
	mp := sdkmetric.NewMeterProvider(mopts...)
	tp := sdktrace.NewTracerProvider(topts...)
	t.shutdown = []func(context.Context) error{mp.Shutdown, tp.Shutdown}
	t.Meter, t.Tracer = mp.Meter("marquire"), tp.Tracer("marquire")
	otel.SetTextMapPropagator(propagator)

	if t.M, err = newMetrics(t.Meter, c); err != nil {
		return nil, err
	}

	return t, nil
}

// Noop returns a Telemetry that records nothing, for tests and callers that have none.
func Noop() *Telemetry { return noop() }

var noop = sync.OnceValue(func() *Telemetry {
	t, err := New(context.Background(), Config{OTLP: ptr(false)})
	if err != nil {
		panic(err)
	}

	return t
})

func ptr[T any](v T) *T { return &v }

// Shutdown flushes exporters.
func (t *Telemetry) Shutdown(ctx context.Context) {
	for _, f := range t.shutdown {
		_ = f(ctx)
	}
}

// MetricsHandler serves the Prometheus text format. It requires the bearer token when one is set,
// because metrics reveal load and error patterns. An empty token disables the endpoint (404).
func (t *Telemetry) MetricsHandler(token string) http.Handler {
	h := promhttp.HandlerFor(t.Registry, promhttp.HandlerOpts{})

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if token == "" {
			http.NotFound(w, r)
			return
		}

		got, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if subtle.ConstantTimeCompare([]byte(got), []byte(token)) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "unauthorized", http.StatusUnauthorized)

			return
		}
		h.ServeHTTP(w, r)
	})
}

// Traceparent returns the W3C traceparent of the span in ctx, or "".
func Traceparent(ctx context.Context) string {
	c := propagation.MapCarrier{}
	propagator.Inject(ctx, c)

	return c["traceparent"]
}

// WithTraceparent returns ctx carrying a remote parent from a stored traceparent, so work done
// later (a job, an agent) joins the trace of the request that caused it.
func WithTraceparent(ctx context.Context, tp string) context.Context {
	if tp == "" {
		return ctx
	}

	return propagator.Extract(ctx, propagation.MapCarrier{"traceparent": tp})
}

// Inject writes the trace context into outgoing HTTP headers.
func Inject(ctx context.Context, h http.Header) { propagator.Inject(ctx, propagation.HeaderCarrier(h)) }

// Metrics are the instruments. Each is documented where it is recorded.
type Metrics struct {
	HTTPRequests metric.Int64Counter
	HTTPDuration metric.Float64Histogram

	OperationsFinished metric.Int64Counter
	OperationDuration  metric.Float64Histogram
	StepRetries        metric.Int64Counter
	ReconcileScheduled metric.Int64Counter

	GatewayRequests      metric.Int64Counter
	GatewayDuration      metric.Float64Histogram
	QueryDuration        metric.Float64Histogram
	ColdStarts           metric.Int64Counter
	ColdStartDuration    metric.Float64Histogram
	ScaledToZero         metric.Int64Counter
	AgentProcessRestarts metric.Int64Counter
	AuditEvents          metric.Int64Counter
	Failures             metric.Int64Counter

	snap struct {
		mu   sync.Mutex
		at   time.Time
		last Snapshot
	}
}

func newMetrics(m metric.Meter, c Config) (*Metrics, error) {
	x := &Metrics{}
	var err error
	counter := func(dst *metric.Int64Counter, name, desc string) {
		if err == nil {
			*dst, err = m.Int64Counter(name, metric.WithDescription(desc))
		}
	}
	hist := func(dst *metric.Float64Histogram, name, desc string, buckets ...float64) {
		if err == nil {
			*dst, err = m.Float64Histogram(name, metric.WithDescription(desc), metric.WithUnit("s"), metric.WithExplicitBucketBoundaries(buckets...))
		}
	}
	fast := []float64{.005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10}
	slow := []float64{.5, 1, 2, 5, 10, 30, 60, 120, 300, 600}
	counter(&x.HTTPRequests, "marquire.http.requests", "API requests by route template, method and status class")
	hist(&x.HTTPDuration, "marquire.http.request.duration", "API request duration", fast...)
	counter(&x.OperationsFinished, "marquire.operations.finished", "Operations that ended, by type and result (succeeded, failed)")
	hist(&x.OperationDuration, "marquire.operation.duration", "Time from request to the operation ending, by type and result", slow...)
	counter(&x.StepRetries, "marquire.operation.step.retries", "Step failures that were retried, by operation type and step")
	counter(&x.ReconcileScheduled, "marquire.reconcile.scheduled", "Operations created by the reconciler, by type")
	counter(&x.GatewayRequests, "marquire.gateway.requests", "Data-path requests by result")
	hist(&x.GatewayDuration, "marquire.gateway.request.duration", "Data-path request duration including any cold start", fast...)
	hist(&x.QueryDuration, "marquire.gateway.query.duration", "Time the database took for one SQL statement, by operation (select, insert, ...) and result. Per-statement figures are in the console's insights, not here: a statement is too many distinct values for a label", fast...)
	counter(&x.ColdStarts, "marquire.gateway.cold_starts", "Requests that had to wake a stopped database, by result")
	hist(&x.ColdStartDuration, "marquire.gateway.cold_start.duration", "Time a request waited for a database to start", .1, .25, .5, 1, 2, 5, 10, 30)
	counter(&x.ScaledToZero, "marquire.gateway.scaled_to_zero", "Databases stopped for being idle")
	counter(&x.AgentProcessRestarts, "marquire.agent.process.restarts", "mq-db processes the agent restarted after a crash")
	counter(&x.Failures, "marquire.supervisor.failures", "Panics recovered and background components that stopped with an error, by component")
	counter(&x.AuditEvents, "marquire.audit.events", "Audit log entries by action")

	if err != nil {
		return nil, err
	}

	if c.Sampler == nil {
		return x, nil
	}
	sample := func(ctx context.Context) Snapshot {
		x.snap.mu.Lock()
		defer x.snap.mu.Unlock()

		if time.Since(x.snap.at) >= c.CacheFor {
			if s, e := c.Sampler(ctx); e == nil {
				x.snap.last, x.snap.at = s, time.Now()
			}
		}

		return x.snap.last
	}

	byKey := func(name, desc, key string, pick func(Snapshot) map[string]int) error {
		g, e := m.Int64ObservableGauge(name, metric.WithDescription(desc))
		if e != nil {
			return e
		}
		_, e = m.RegisterCallback(func(ctx context.Context, o metric.Observer) error {
			for k, v := range pick(sample(ctx)) {
				o.ObserveInt64(g, int64(v), metric.WithAttributes(attribute.String(key, k)))
			}

			return nil
		}, g)

		return e
	}
	if err := byKey("marquire.operations", "Operations by state", "state", func(s Snapshot) map[string]int { return s.OperationsByState }); err != nil {
		return nil, err
	}

	if err := byKey("marquire.instances", "mq-db instances by reported phase", "phase", func(s Snapshot) map[string]int { return s.InstancesByPhase }); err != nil {
		return nil, err
	}

	if err := byKey("marquire.agents", "Agents by liveness", "state", func(s Snapshot) map[string]int {
		return map[string]int{"alive": s.AgentsAlive, "lost": s.AgentsLost}
	}); err != nil {
		return nil, err
	}

	age, err := m.Float64ObservableGauge("marquire.operations.oldest_unfinished.age", metric.WithUnit("s"), metric.WithDescription("Age of the oldest pending or running operation; 0 when none"))
	if err != nil {
		return nil, err
	}
	_, err = m.RegisterCallback(func(ctx context.Context, o metric.Observer) error {
		o.ObserveFloat64(age, sample(ctx).OldestUnfinishedAge.Seconds())
		return nil
	}, age)

	return x, err
}

// Result labels.
func Attr(k, v string) metric.MeasurementOption { return metric.WithAttributes(attribute.String(k, v)) }

func Attrs(kv ...string) metric.MeasurementOption {
	a := make([]attribute.KeyValue, 0, len(kv)/2)
	for i := 0; i+1 < len(kv); i += 2 {
		a = append(a, attribute.String(kv[i], kv[i+1]))
	}

	return metric.WithAttributes(a...)
}

// StatusClass turns 404 into "4xx".
func StatusClass(code int) string {
	return string(rune('0'+code/100)) + "xx"
}
