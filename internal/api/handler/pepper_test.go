package handler_test

import (
	"context"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/api/handler"
	"github.com/harehare/marquire/internal/auth"
)

// rotated starts a second API over e's store with a new pepper and the old one as previous (or
// not at all, when keepOld is false), as after a restart with new settings.
func (e *env) rotated(t *testing.T, keepOld bool) *env {
	t.Helper()
	newer, older := []byte("rotated-pepper"), []byte("test-pepper")

	return newEnv(t, func(c *handler.Config) {
		c.Store = e.store

		var prev [][]byte
		if keepOld {
			prev = append(prev, older)
		}
		c.Hasher, c.Sealer = auth.NewHasher(newer, prev...), auth.NewSealer(newer, prev...)
	})
}

func TestPepperRotationKeepsTokensMailedSecretsAndMFAWorking(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")
	e.signup("b@example.com") // its verification mail was written under the old pepper
	verifyTok := e.mailToken("b@example.com")

	var setup gen.TotpSetup
	e.do("POST", "/mfa/totp/setup", u.Token, nil).decode(t, &setup)
	var rc gen.RecoveryCodes
	e.do("POST", "/mfa/totp/confirm", u.Token, map[string]string{"code": e.totp(setup.Secret)}).decode(t, &rc)

	if len(rc.RecoveryCodes) != 10 {
		t.Fatalf("recovery codes: %v", rc)
	}

	// Without the old pepper nothing issued before the rotation works.
	bare := e.rotated(t, false)
	problem(t, bare.do("GET", "/me", u.Token, nil), 401, "unauthorized")

	n := e.rotated(t, true)
	// An API token keeps working, and is re-hashed under the new pepper on first use.
	if r := n.do("GET", "/me", u.Token, nil); r.Status != 200 {
		t.Fatalf("token after rotation: %d %s", r.Status, r.Body)
	}
	prefix, _ := auth.ParseToken(u.Token)

	tok, err := e.store.GetTokenByPrefix(context.Background(), prefix)
	if err != nil || tok.Hash != auth.NewHasher([]byte("rotated-pepper")).Hash(u.Token) {
		t.Fatalf("hash was not moved to the new pepper: %v", err)
	}
	// So it now also works where the old pepper is gone.
	if r := bare.do("GET", "/me", u.Token, nil); r.Status != 200 {
		t.Fatalf("migrated token without the old pepper: %d %s", r.Status, r.Body)
	}

	// A secret mailed before the rotation can still be used, once.
	if r := n.do("POST", "/verify-email", "", map[string]string{"token": verifyTok}); r.Status != 204 {
		t.Fatalf("verify with an old mail: %d %s", r.Status, r.Body)
	}
	problem(t, n.do("POST", "/verify-email", "", map[string]string{"token": verifyTok}), 400, "invalid-token")

	// MFA: the sealed TOTP secret opens, and a recovery code issued before works exactly once.
	login := func(code string) resp {
		return n.do("POST", "/login", "", map[string]string{"email": u.Email, "password": testPassword, "mfa_code": code})
	}
	n.advance(30 * time.Second)

	if r := login(n.totp(setup.Secret)); r.Status != 200 {
		t.Fatalf("totp after rotation: %d %s", r.Status, r.Body)
	}

	if r := login(rc.RecoveryCodes[0]); r.Status != 200 {
		t.Fatalf("recovery code after rotation: %d %s", r.Status, r.Body)
	}
	problem(t, login(rc.RecoveryCodes[0]), 401, "invalid-mfa-code")
}

func TestSealedValuesCanBeRewrapped(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")
	var setup gen.TotpSetup
	e.do("POST", "/mfa/totp/setup", u.Token, nil).decode(t, &setup)

	older, newer := []byte("test-pepper"), []byte("rotated-pepper")
	sealer := auth.NewSealer(newer, older)

	st, err := e.store.ResealSecrets(context.Background(), func(v string) (string, error) {
		out, _, err := sealer.Reseal(v)
		return out, err
	})
	if err != nil || st.Seen != 1 || st.Rewritten != 1 {
		t.Fatalf("%+v %v", st, err)
	}
	// Now the old pepper can go.
	user, _ := e.store.GetUser(context.Background(), u.ID)
	if got, err := auth.NewSealer(newer).Open(user.MFASecret); err != nil || got != setup.Secret {
		t.Fatalf("after rewrap: %q %v", got, err)
	}
}
