package telemetry_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/telemetry"
)

func newTel(t *testing.T, s telemetry.Sampler) *telemetry.Telemetry {
	t.Helper()

	tel, err := telemetry.New(context.Background(), telemetry.Config{Service: "test", Sampler: s, CacheFor: time.Millisecond, OTLP: new(bool)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tel.Shutdown(context.Background()) })

	return tel
}

func scrape(t *testing.T, tel *telemetry.Telemetry, token string) (int, string) {
	t.Helper()

	req := httptest.NewRequest("GET", "/metrics", nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	tel.MetricsHandler("s3cret").ServeHTTP(rec, req)
	b, _ := io.ReadAll(rec.Body)

	return rec.Code, string(b)
}

func TestMetricsEndpointIsProtected(t *testing.T) {
	tel := newTel(t, nil)
	if c, _ := scrape(t, tel, ""); c != 401 {
		t.Errorf("no token: %d", c)
	}

	if c, _ := scrape(t, tel, "wrong"); c != 401 {
		t.Errorf("wrong token: %d", c)
	}

	if c, _ := scrape(t, tel, "s3cret"); c != 200 {
		t.Errorf("right token: %d", c)
	}
	rec := httptest.NewRecorder()
	tel.MetricsHandler("").ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))

	if rec.Code != 404 {
		t.Errorf("no token configured must disable the endpoint, got %d", rec.Code)
	}
}

func TestHTTPMetricsUseTheRouteTemplateAndTraceContextIsContinued(t *testing.T) {
	tel := newTel(t, nil)
	var gotTrace string
	h := tel.HTTPServer(func(r *http.Request) string { return "/databases/{id}" }, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotTrace = telemetry.Traceparent(r.Context())
		w.WriteHeader(http.StatusNotFound)
	}))
	req := httptest.NewRequest("GET", "/databases/01a249c9-4f8c-7dde-9265-6e9342dab6dc", nil)
	req.Header.Set("traceparent", "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01")
	h.ServeHTTP(httptest.NewRecorder(), req)

	if !strings.HasPrefix(gotTrace, "00-0af7651916cd43dd8448eb211c80319c-") || strings.Contains(gotTrace, "b7ad6b7169203331") {
		t.Fatalf("handler span is not a child of the caller's trace: %q", gotTrace)
	}

	_, body := scrape(t, tel, "s3cret")
	if !strings.Contains(body, `route="/databases/{id}"`) || !strings.Contains(body, `status_class="4xx"`) {
		t.Fatalf("metrics:\n%s", body)
	}

	if strings.Contains(body, "01a249c9") {
		t.Fatal("an id leaked into a label")
	}
}

func TestGaugesComeFromTheSamplerAndAreCached(t *testing.T) {
	calls := 0
	tel := newTel(t, func(ctx context.Context) (telemetry.Snapshot, error) {
		calls++

		return telemetry.Snapshot{OperationsByState: map[string]int{"pending": 3}, OldestUnfinishedAge: 90 * time.Second,
			InstancesByPhase: map[string]int{"running": 2}, AgentsAlive: 1, AgentsLost: 2}, nil
	})

	_, body := scrape(t, tel, "s3cret")
	for _, want := range []string{`marquire_operations{state="pending"} 3`, `marquire_operations_oldest_unfinished_age_seconds 90`,
		`marquire_instances{phase="running"} 2`, `marquire_agents{state="alive"} 1`, `marquire_agents{state="lost"} 2`} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in:\n%s", want, body)
		}
	}

	if calls != 1 {
		t.Errorf("the sampler ran %d times for one scrape", calls)
	}
}

func TestTraceparentRoundTrip(t *testing.T) {
	tel := newTel(t, nil)
	ctx, span := tel.Tracer.Start(context.Background(), "request")
	tp := telemetry.Traceparent(ctx)
	span.End()

	if len(tp) != 55 {
		t.Fatalf("traceparent = %q", tp)
	}
	later := telemetry.WithTraceparent(context.Background(), tp)

	_, child := tel.Tracer.Start(later, "job step")
	defer child.End()

	if got := telemetry.Traceparent(telemetry.WithTraceparent(context.Background(), tp)); got != tp {
		t.Fatalf("round trip: %q != %q", got, tp)
	}

	if telemetry.WithTraceparent(context.Background(), "") == nil || telemetry.Traceparent(context.Background()) != "" {
		t.Fatal("empty traceparent must be a no-op")
	}
}

func TestLogsAreCorrelatedAndSecretsAreRedacted(t *testing.T) {
	tel := newTel(t, nil)
	var buf bytes.Buffer
	log := slog.New(telemetry.NewLogHandler(slog.NewJSONHandler(&buf, nil))).With("component", "x", "api_key", "k-123")

	ctx, span := tel.Tracer.Start(context.Background(), "op")
	defer span.End()
	tok := "mqr_abcdefgh_" + strings.Repeat("a", 32)
	log.InfoContext(ctx, "calling with "+tok, "token", "abc", "operation_id", "op1", "note", "Bearer "+tok,
		"nested", slog.GroupValue(slog.String("password", "hunter2"), slog.String("ok", "fine")), "err", io.ErrUnexpectedEOF)
	log.Info("no span here", "authorization", "Bearer x", "Cookie", "c=1")

	out := buf.String()
	for _, leak := range []string{tok, "abc\"", "hunter2", "k-123", "Bearer x", "c=1"} {
		if strings.Contains(out, leak) {
			t.Errorf("%q leaked:\n%s", leak, out)
		}
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	var first, second map[string]any
	_ = json.Unmarshal([]byte(lines[0]), &first)
	_ = json.Unmarshal([]byte(lines[1]), &second)

	if len(first["trace_id"].(string)) != 32 || len(first["span_id"].(string)) != 16 || first["operation_id"] != "op1" {
		t.Errorf("correlation: %v", first)
	}

	if _, has := second["trace_id"]; has {
		t.Error("trace_id without a span")
	}

	if first["nested"].(map[string]any)["ok"] != "fine" {
		t.Errorf("harmless attributes must survive: %v", first["nested"])
	}
}
