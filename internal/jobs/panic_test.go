package jobs_test

import (
	"context"
	"github.com/harehare/marquire/internal/ids"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/store"
)

// brokenStatus panics where nothing but the worker's own recovery is in the way: in OnFail.
type brokenStatus struct{ store.Store }

func (brokenStatus) SetDatabaseStatus(context.Context, ids.DatabaseID, store.DatabaseState, *int64, *time.Time, time.Time) error {
	panic("broken record")
}

func TestAnOperationThatKeepsPanickingIsGivenUp(t *testing.T) {
	e := newEnv(t)
	_, op := e.database("docs")
	w := e.worker("w1")
	w.Store = brokenStatus{e.st} // activate and OnFail both set the status

	for i := 0; i < 40 && e.get(op).State != "failed"; i++ {
		e.drain(w) // drain fails the test on an error; a panic must not come through either
		e.clk.Add(time.Hour)
	}

	got := e.get(op)
	if got.State != "failed" || !contains(string(got.Error), "panic: broken record") {
		t.Fatalf("operation: %+v %s", got, got.Error)
	}

	if got.Attempt != 12 { // three times MaxAttempts
		t.Fatalf("attempt: %d", got.Attempt)
	}
}
