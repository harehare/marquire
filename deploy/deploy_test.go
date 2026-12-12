package deploy_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/harehare/marquire/internal/telemetry"
)

// These tests do not run Prometheus or Grafana. They check what can be checked offline: the
// files parse, every alert has a severity and a runbook that exists, and every Marquire metric
// the rules and the dashboard mention is one the binary really exposes.

var metricRe = regexp.MustCompile(`\bmarquire_[a-z0-9_]+`)

// exposed returns the metric names a scrape shows, after exercising every instrument once.
func exposed(t *testing.T) map[string]bool {
	t.Helper()

	tel, err := telemetry.New(context.Background(), telemetry.Config{OTLP: new(bool), Sampler: func(context.Context) (telemetry.Snapshot, error) {
		return telemetry.Snapshot{OperationsByState: map[string]int{"pending": 1}, InstancesByPhase: map[string]int{"running": 1}}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer tel.Shutdown(context.Background())
	ctx, a := context.Background(), telemetry.Attr("x", "y")
	m := tel.M
	m.HTTPRequests.Add(ctx, 1, a)
	m.HTTPDuration.Record(ctx, 1, a)
	m.OperationsFinished.Add(ctx, 1, a)
	m.OperationDuration.Record(ctx, 1, a)
	m.StepRetries.Add(ctx, 1, a)
	m.ReconcileScheduled.Add(ctx, 1, a)
	m.GatewayRequests.Add(ctx, 1, a)
	m.GatewayDuration.Record(ctx, 1, a)
	m.ColdStarts.Add(ctx, 1, a)
	m.ColdStartDuration.Record(ctx, 1, a)
	m.ScaledToZero.Add(ctx, 1, a)
	m.AgentProcessRestarts.Add(ctx, 1, a)
	m.AuditEvents.Add(ctx, 1, a)
	m.Failures.Add(ctx, 1, a)
	rec := &recorder{}
	tel.MetricsHandler("t").ServeHTTP(rec, authed())

	out := map[string]bool{}
	for _, n := range metricRe.FindAllString(rec.b.String(), -1) {
		out[n] = true
	}

	return out
}

// base strips histogram suffixes: a rule may use _bucket, _sum or _count of a metric.
func base(n string) string {
	for _, s := range []string{"_bucket", "_sum", "_count"} {
		n = strings.TrimSuffix(n, s)
	}

	return n
}

// written by `marquire audit verify --prom-file`, not by the server.
var external = map[string]bool{"marquire_audit_verify_ok": true, "marquire_audit_entries": true, "marquire_audit_verify_timestamp_seconds": true}

func check(t *testing.T, what, text string, have map[string]bool) {
	t.Helper()

	for _, n := range metricRe.FindAllString(text, -1) {
		b := base(n)
		if !have[n] && !have[b] && !external[b] {
			t.Errorf("%s uses %s, which the binary does not expose", what, n)
		}
	}
}

func TestAlertRules(t *testing.T) {
	raw, err := os.ReadFile("observability/prometheus-alerts.yml")
	if err != nil {
		t.Fatal(err)
	}

	var f struct {
		Groups []struct {
			Name  string
			Rules []struct {
				Alert       string
				Expr        string
				Labels      map[string]string
				Annotations map[string]string
			}
		}
	}
	if err := yaml.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	have, n := exposed(t), 0

	for _, g := range f.Groups {
		for _, r := range g.Rules {
			n++

			if r.Alert == "" || strings.TrimSpace(r.Expr) == "" {
				t.Errorf("incomplete rule in %s: %+v", g.Name, r)
			}

			if r.Labels["severity"] != "page" && r.Labels["severity"] != "ticket" {
				t.Errorf("%s: severity must be page or ticket", r.Alert)
			}

			if r.Annotations["summary"] == "" {
				t.Errorf("%s: no summary", r.Alert)
			}

			rb := r.Annotations["runbook_url"]
			if _, err := os.Stat(filepath.Join("..", rb)); rb == "" || err != nil {
				t.Errorf("%s: runbook %q does not exist", r.Alert, rb)
			}
			check(t, r.Alert, r.Expr, have)
		}
	}

	if n < 10 {
		t.Errorf("only %d alerts", n)
	}
}

func TestDashboardAndCollector(t *testing.T) {
	raw, err := os.ReadFile("observability/grafana-dashboard.json")
	if err != nil {
		t.Fatal(err)
	}

	var d struct {
		Panels []struct {
			Title   string
			Targets []struct{ Expr string }
		}
	}
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatal(err)
	}

	if len(d.Panels) < 10 {
		t.Fatalf("%d panels", len(d.Panels))
	}
	have := exposed(t)

	for _, p := range d.Panels {
		for _, tg := range p.Targets {
			check(t, "panel "+p.Title, tg.Expr, have)
		}
	}
	var c map[string]any

	raw, _ = os.ReadFile("observability/otel-collector.yaml")
	if err := yaml.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}

	if _, ok := c["service"]; !ok {
		t.Fatal("collector config has no service section")
	}
}
