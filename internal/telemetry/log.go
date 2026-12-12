package telemetry

import (
	"context"
	"log/slog"
	"net/http"
	"regexp"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

var (
	secretKey   = regexp.MustCompile(`(?i)(token|secret|password|passwd|authorization|api[-_]?key|cookie|data_key|pepper)`)
	secretValue = regexp.MustCompile(`mqr_[a-z0-9]{8}_[a-z0-9]{32}`) // an API token pasted into a message
)

const redacted = "[redacted]"

// NewLogHandler wraps next: it adds trace_id and span_id when the context has a span, and it
// replaces anything that looks like a secret, by attribute name or by value shape. This is the
// second line of defence; code should not log secrets in the first place.
func NewLogHandler(next slog.Handler) slog.Handler { return &logHandler{next: next} }

type logHandler struct{ next slog.Handler }

func (h *logHandler) Enabled(ctx context.Context, l slog.Level) bool { return h.next.Enabled(ctx, l) }

func (h *logHandler) Handle(ctx context.Context, r slog.Record) error {
	out := slog.NewRecord(r.Time, r.Level, secretValue.ReplaceAllString(r.Message, redacted), r.PC)
	if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
		out.AddAttrs(slog.String("trace_id", sc.TraceID().String()), slog.String("span_id", sc.SpanID().String()))
	}
	r.Attrs(func(a slog.Attr) bool { out.AddAttrs(clean(a)); return true })

	return h.next.Handle(ctx, out)
}

func (h *logHandler) WithAttrs(as []slog.Attr) slog.Handler {
	c := make([]slog.Attr, len(as))
	for i, a := range as {
		c[i] = clean(a)
	}

	return &logHandler{next: h.next.WithAttrs(c)}
}

func (h *logHandler) WithGroup(n string) slog.Handler { return &logHandler{next: h.next.WithGroup(n)} }

func clean(a slog.Attr) slog.Attr {
	if secretKey.MatchString(a.Key) {
		return slog.String(a.Key, redacted)
	}

	v := a.Value.Resolve()
	switch v.Kind() {
	case slog.KindGroup:
		g := v.Group()

		c := make([]slog.Attr, len(g))
		for i, x := range g {
			c[i] = clean(x)
		}

		return slog.Attr{Key: a.Key, Value: slog.GroupValue(c...)}
	case slog.KindString:
		return slog.String(a.Key, secretValue.ReplaceAllString(v.String(), redacted))
	case slog.KindAny:
		if err, ok := v.Any().(error); ok {
			return slog.String(a.Key, secretValue.ReplaceAllString(err.Error(), redacted))
		}
	}

	return a
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(c int) {
	if w.status == 0 {
		w.status = c
	}
	w.ResponseWriter.WriteHeader(c)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}

	return w.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController (and the reverse proxy) reach the real writer.
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// HTTPServer traces and measures requests. route maps a request to a low-cardinality template
// ("/databases/{id}"), never the raw path. The incoming traceparent becomes the parent, and the
// span is in the request context so logs and downstream calls join it.
func (t *Telemetry) HTTPServer(route func(*http.Request) string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := propagator.Extract(r.Context(), propagation.HeaderCarrier(r.Header))
		tmpl := route(r)

		ctx, span := t.Tracer.Start(ctx, r.Method+" "+tmpl, trace.WithSpanKind(trace.SpanKindServer),
			trace.WithAttributes(attribute.String("http.request.method", r.Method), attribute.String("http.route", tmpl)))
		defer span.End()
		sw := &statusWriter{ResponseWriter: w}
		start := time.Now()
		next.ServeHTTP(sw, r.WithContext(ctx))

		if sw.status == 0 {
			sw.status = http.StatusOK
		}
		span.SetAttributes(attribute.Int("http.response.status_code", sw.status))

		if sw.status >= 500 {
			span.SetStatus(codes.Error, http.StatusText(sw.status))
		}
		attrs := Attrs("route", tmpl, "method", r.Method, "status_class", StatusClass(sw.status))
		t.M.HTTPRequests.Add(ctx, 1, attrs)
		t.M.HTTPDuration.Record(ctx, time.Since(start).Seconds(), attrs)
	})
}
