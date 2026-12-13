package handler_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/api/gen"
)

const newPassword = "an entirely new passphrase"

// mailToken returns the 26-character token in the newest mail to the address.
func (e *env) mailToken(email string) string {
	e.t.Helper()

	m, ok := e.mail.Last(email)
	if !ok {
		e.t.Fatalf("no mail to %s", email)
	}

	tok := verifyToken.FindStringSubmatch(m.Body)
	if tok == nil {
		e.t.Fatalf("no token in mail: %q", m.Body)
	}

	return tok[1]
}

// join invites an address into the owner's org and has the user accept it.
func (e *env) join(owner, invitee user, email, role string) {
	e.t.Helper()

	r := e.do("POST", "/orgs/"+string(owner.OrgID)+"/invitations", owner.Token, map[string]any{"email": email, "role": role})
	if r.Status != 201 {
		e.t.Fatalf("invite %s: %d %s", email, r.Status, r.Body)
	}

	r = e.do("POST", "/invitations/accept", invitee.Token, map[string]string{"token": e.mailToken(strings.ToLower(email))})
	if r.Status != 200 {
		e.t.Fatalf("accept: %d %s", r.Status, r.Body)
	}
	var org gen.Org
	r.decode(e.t, &org)

	if org.Id != string(owner.OrgID) {
		e.t.Fatalf("joined %s, want %s", org.Id, owner.OrgID)
	}
}

func TestPasswordReset(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")

	// An unknown address gets the same answer and no mail.
	before := len(e.mail.Messages())
	if r := e.do("POST", "/password-reset", "", map[string]string{"email": "ghost@example.com"}); r.Status != 202 {
		t.Fatalf("unknown: %d %s", r.Status, r.Body)
	}

	if len(e.mail.Messages()) != before {
		t.Fatal("mail was sent to an address without an account")
	}

	if r := e.do("POST", "/password-reset", "", map[string]string{"email": "A@Example.com"}); r.Status != 202 {
		t.Fatalf("request: %d %s", r.Status, r.Body)
	}
	tok := e.mailToken(u.Email)

	problem(t, e.do("POST", "/password-reset/confirm", "", map[string]string{"token": "nope", "new_password": newPassword}), 400, "invalid-token")
	problem(t, e.do("POST", "/password-reset/confirm", "", map[string]string{"token": tok, "new_password": "short"}), 400, "bad-request")
	// A verification token is not a reset token.
	problem(t, e.do("POST", "/password-reset/confirm", "", map[string]string{"token": e.verifyTokenFor(t, "b@example.com"), "new_password": newPassword}), 400, "invalid-token")

	if r := e.do("POST", "/password-reset/confirm", "", map[string]string{"token": tok, "new_password": newPassword}); r.Status != 204 {
		t.Fatalf("confirm: %d %s", r.Status, r.Body)
	}
	// The token works once; the old password and the old token no longer do.
	problem(t, e.do("POST", "/password-reset/confirm", "", map[string]string{"token": tok, "new_password": newPassword + "2"}), 400, "invalid-token")
	problem(t, e.do("POST", "/login", "", map[string]string{"email": u.Email, "password": testPassword}), 401, "invalid-credentials")
	problem(t, e.do("GET", "/me", u.Token, nil), 401, "unauthorized")

	if r := e.do("POST", "/login", "", map[string]string{"email": u.Email, "password": newPassword}); r.Status != 200 {
		t.Fatalf("login with the new password: %d %s", r.Status, r.Body)
	}

	if m, _ := e.mail.Last(u.Email); !strings.Contains(m.Subject, "changed") {
		t.Fatalf("no change notice: %+v", m)
	}

	if !strings.Contains(e.auditActions(), "user.password_reset") {
		t.Fatal("reset is not in the audit log")
	}
}

func (e *env) verifyTokenFor(t *testing.T, email string) string {
	t.Helper()
	e.signup(email)

	return e.mailToken(email)
}

func TestPasswordResetVerifiesTheAddress(t *testing.T) {
	e := newEnv(t)
	u := e.signup("a@example.com") // never verified
	e.do("POST", "/password-reset", "", map[string]string{"email": u.Email})

	if r := e.do("POST", "/password-reset/confirm", "", map[string]string{"token": e.mailToken(u.Email), "new_password": newPassword}); r.Status != 204 {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	var res gen.AuthResult
	e.do("POST", "/login", "", map[string]string{"email": u.Email, "password": newPassword}).decode(t, &res)

	if !res.User.EmailVerified {
		t.Fatal("the mailbox answered, so the address should be verified")
	}
}

func TestPasswordResetDoesNotBypassMFA(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")
	var setup gen.TotpSetup
	e.do("POST", "/mfa/totp/setup", u.Token, nil).decode(t, &setup)

	if r := e.do("POST", "/mfa/totp/confirm", u.Token, map[string]string{"code": e.totp(setup.Secret)}); r.Status != 200 {
		t.Fatalf("confirm: %d %s", r.Status, r.Body)
	}

	e.do("POST", "/password-reset", "", map[string]string{"email": u.Email})
	tok := e.mailToken(u.Email)
	problem(t, e.do("POST", "/password-reset/confirm", "", map[string]string{"token": tok, "new_password": newPassword}), 401, "mfa-required")
	problem(t, e.do("POST", "/password-reset/confirm", "", map[string]string{"token": tok, "new_password": newPassword, "mfa_code": "000000"}), 401, "invalid-mfa-code")
	// The failed attempts did not use up the token.
	e.advance(31 * time.Second) // a fresh TOTP step

	if r := e.do("POST", "/password-reset/confirm", "", map[string]string{"token": tok, "new_password": newPassword, "mfa_code": e.totp(setup.Secret)}); r.Status != 204 {
		t.Fatalf("confirm with MFA: %d %s", r.Status, r.Body)
	}
}

func TestPasswordResetIsRateLimited(t *testing.T) {
	e := newEnv(t)

	u := e.verifiedUser("a@example.com")
	for i := 0; i < 3; i++ {
		if r := e.do("POST", "/password-reset", "", map[string]string{"email": u.Email}); r.Status != 202 {
			t.Fatalf("request %d: %d", i, r.Status)
		}
	}
	problem(t, e.do("POST", "/password-reset", "", map[string]string{"email": u.Email}), 429, "too-many-requests")
	// An unknown address is limited the same way, so the limit shows nothing.
	for i := 0; i < 3; i++ {
		e.do("POST", "/password-reset", "", map[string]string{"email": "ghost@example.com"})
	}
	problem(t, e.do("POST", "/password-reset", "", map[string]string{"email": "ghost@example.com"}), 429, "too-many-requests")
}

func TestChangePassword(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")
	var other gen.AuthResult
	e.do("POST", "/login", "", map[string]string{"email": u.Email, "password": testPassword}).decode(t, &other)

	problem(t, e.do("POST", "/me/password", u.Token, map[string]string{"current_password": "wrong password!", "new_password": newPassword}), 403, "invalid-credentials")
	problem(t, e.do("POST", "/me/password", "", map[string]string{"current_password": testPassword, "new_password": newPassword}), 401, "unauthorized")

	if r := e.do("POST", "/me/password", u.Token, map[string]string{"current_password": testPassword, "new_password": newPassword}); r.Status != 204 {
		t.Fatalf("change: %d %s", r.Status, r.Body)
	}
	// The caller's token survives; the other one does not.
	if r := e.do("GET", "/me", u.Token, nil); r.Status != 200 {
		t.Fatalf("calling token: %d", r.Status)
	}
	problem(t, e.do("GET", "/me", other.Token.Secret, nil), 401, "unauthorized")
	problem(t, e.do("POST", "/login", "", map[string]string{"email": u.Email, "password": testPassword}), 401, "invalid-credentials")

	if !strings.Contains(e.auditActions(), "user.password_change") {
		t.Fatal("change is not in the audit log")
	}
}

func TestChangePasswordLimitsGuesses(t *testing.T) {
	e := newEnv(t)

	u := e.verifiedUser("a@example.com")
	for i := 0; i < 5; i++ {
		problem(t, e.do("POST", "/me/password", u.Token, map[string]string{"current_password": fmt.Sprintf("wrong guess %d", i), "new_password": newPassword}), 403, "invalid-credentials")
	}
	problem(t, e.do("POST", "/me/password", u.Token, map[string]string{"current_password": testPassword, "new_password": newPassword}), 429, "too-many-requests")
}
