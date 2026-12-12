package supervise_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/supervise"
)

func quiet(failures *int) supervise.Supervisor {
	return supervise.Supervisor{Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Min: time.Millisecond, Max: 4 * time.Millisecond,
		OnFailure: func(context.Context, string) { *failures++ }}
}

func TestRunRestartsAfterPanicsAndErrorsUntilItSucceeds(t *testing.T) {
	failures, runs := 0, 0
	quiet(&failures).Run(context.Background(), "x", func(context.Context) error {
		runs++
		switch runs {
		case 1:
			panic("boom")
		case 2:
			return errors.New("no")
		}

		return nil
	})

	if runs != 3 || failures != 2 {
		t.Fatalf("runs %d, failures %d", runs, failures)
	}
}

func TestRunStopsWithItsContext(t *testing.T) {
	failures := 0
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	done := make(chan struct{})

	go func() {
		quiet(&failures).Loop(ctx, "x", func(context.Context) { panic("always") })
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("still restarting after its context ended")
	}

	if failures < 2 {
		t.Fatalf("failures %d", failures)
	}
}
