package webhook_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/webhook"
)

type panics struct{}

func (panics) RoundTrip(*http.Request) (*http.Response, error) { panic("broken transport") }

// A delivery that panics is a failed attempt: the sender goes on, and gives it up in the end.
func TestAPanickingDeliveryIsCounted(t *testing.T) {
	r := newRig(t)
	h := r.hook("https://example.com/hook", true, "*")
	_, err := webhook.Enqueue(ctx, r.st, h, "webhook.test", map[string]any{}, r.Now())
	must(t, err)
	w := r.worker(false)
	w.Client = &http.Client{Transport: panics{}}

	for range webhook.MaxAttempts {
		if n, err := w.RunOnce(ctx); err != nil || n != 1 {
			t.Fatalf("%d %v", n, err)
		}
		r.advance(time.Hour)
	}

	if n, err := w.RunOnce(ctx); err != nil || n != 0 {
		t.Fatalf("still being sent: %d %v", n, err)
	}
}
