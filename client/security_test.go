package client_test

import (
	"context"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/auth"
)

func TestSecondFactor(t *testing.T) {
	c, _ := startAt(t)
	ctx := context.Background()

	s, err := c.SetupTOTP(ctx)
	if err != nil || s.Secret == "" || s.URI == "" {
		t.Fatalf("setup: %+v %v", s, err)
	}

	code, err := auth.TOTPCode(s.Secret, auth.TOTPStep(time.Now()))
	if err != nil {
		t.Fatal(err)
	}

	recovery, err := c.ConfirmTOTP(ctx, code)
	if err != nil || len(recovery) == 0 {
		t.Fatalf("confirm: %v %v", recovery, err)
	}

	if me, err := c.Me(ctx); err != nil || !me.MFAEnabled {
		t.Fatalf("me: %+v %v", me, err)
	}

	if err := c.DisableTOTP(ctx, "a long enough pass", recovery[0]); err != nil {
		t.Fatal(err)
	}
}
