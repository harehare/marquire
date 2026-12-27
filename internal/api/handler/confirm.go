package handler

import (
	"context"
	"time"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/auth"
	"github.com/harehare/marquire/internal/browserauth"
	"github.com/harehare/marquire/internal/problem"
	"github.com/harehare/marquire/internal/store"
)

// confirmedFor is how long after a sign-in, or a confirmation, the console may open a lasting way in.
const confirmedFor = 10 * time.Minute

func errSignInAgain() *Error {
	return newError(403, problem.SignInRequired, "Forbidden", "this needs a recent sign-in: log out, log in again and repeat it within 10 minutes")
}

// needConfirmed refuses to open a way in that outlives the session (a token, an application, another
// sign-in or member), or to change an organization's roles and sign-in rules, to a console whose
// person has not lately shown that it is them. A script that got into the page can act as them, but
// must not be able to come back. Only the console is asked: whoever holds a bearer token has it already.
func (s *Server) needConfirmed(ctx context.Context, p *principal) error {
	if !browserauth.ByCookie(ctx) || (p.confirmedAt != nil && s.cfg.Now().Sub(*p.confirmedAt) < confirmedFor) {
		return nil
	}

	u, err := s.cfg.Store.GetUser(ctx, p.UserID)
	if err != nil {
		return err
	}

	if u.NoPassword && u.MFAEnabledAt == nil {
		return errSignInAgain()
	}

	return newError(403, problem.ConfirmationRequired, "Forbidden", "confirm that it is you first, with your password or an authentication code")
}

// ConfirmSession takes a code from someone with multi-factor authentication, else the password.
func (s *Server) ConfirmSession(ctx context.Context, req gen.ConfirmSessionRequestObject) (gen.ConfirmSessionResponseObject, error) {
	p, u, err := s.mfaAttempt(ctx)
	if err != nil {
		return nil, err
	}

	if p.Kind != store.TokenSession {
		return nil, errForbidden("only a session can be confirmed, not an API token")
	}

	var ok bool

	what := "password"

	switch {
	case u.MFAEnabledAt != nil:
		what = "authentication code"

		if ok, err = s.checkMFA(ctx, s.cfg.Store, u, deref(req.Body.Code)); err != nil {
			return nil, err
		}
	case u.NoPassword:
		return nil, errSignInAgain()
	default:
		ok = auth.VerifyPassword(deref(req.Body.Password), u.PasswordHash)
	}

	if !ok {
		s.lim.mfaUser.Fail(u.ID)
		return nil, newError(403, problem.InvalidCredentials, "Forbidden", "the "+what+" is missing or wrong")
	}

	if err := s.cfg.Store.ConfirmSession(ctx, p.TokenID, s.cfg.Now()); err != nil {
		return nil, err
	}
	s.lim.mfaUser.Reset(u.ID)

	return gen.ConfirmSession204Response{}, nil
}

// keepSession moves a new session's secret from the answer to a cookie, for the console.
func keepSession(ctx context.Context, tok *gen.TokenCreated) {
	if browserauth.Keep(ctx, tok.Token.Id, tok.Secret) {
		tok.Secret = ""
	}
}
