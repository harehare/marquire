package handler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/auth"
	"github.com/harehare/marquire/internal/ids"
	mailer "github.com/harehare/marquire/internal/mail"
	"github.com/harehare/marquire/internal/problem"
	"github.com/harehare/marquire/internal/store"
)

const (
	resetTTL     = time.Hour
	purposeReset = "reset-password"
)

// RequestPasswordReset mails a reset token. It answers 202 whether or not the address has an
// account, and both cases count against the same limits, so it cannot be used to find accounts.
func (s *Server) RequestPasswordReset(ctx context.Context, req gen.RequestPasswordResetRequestObject) (gen.RequestPasswordResetResponseObject, error) {
	ip := clientIP(ctx)

	email, err := normalizeEmail(string(req.Body.Email))
	if err != nil {
		return nil, err
	}

	for _, l := range []struct {
		lim RateLimiter
		key string
	}{{s.lim.resetIP, ip}, {s.lim.resetEmail, email}} {
		if ok, wait := l.lim.Allow(l.key); !ok {
			return nil, errTooMany(wait)
		}
		l.lim.Fail(l.key) // every request counts
	}

	u, err := s.cfg.Store.GetUserByEmail(ctx, email)
	if errors.Is(err, store.ErrNotFound) {
		return gen.RequestPasswordReset202Response{}, nil
	}

	if err != nil {
		return nil, err
	}
	secret := ids.Random(16)

	now := s.cfg.Now()
	if err := s.cfg.Store.PutEmailToken(ctx, store.EmailToken{Hash: s.cfg.Hasher.Hash("email:" + secret), UserID: u.ID, Purpose: purposeReset, ExpiresAt: now.Add(resetTTL), CreatedAt: now}); err != nil {
		return nil, err
	}

	body := fmt.Sprintf("Someone asked to reset the password of this Marquire account.\n\nReset token:\n\n  %s\n\nSend it to POST /v1/password-reset/confirm as {\"token\":\"...\",\"new_password\":\"...\"}. It expires in 1 hour and works once.\n\nIf you did not ask for this, ignore this mail: your password is unchanged.", secret)
	if err := s.cfg.Mailer.Send(ctx, mailer.Message{To: u.Email, Subject: "Reset your Marquire password", Body: body}); err != nil {
		s.cfg.Logger.ErrorContext(ctx, "send password reset mail", slog.Any("err", err))
	}

	return gen.RequestPasswordReset202Response{}, nil
}

// ConfirmPasswordReset sets a new password. The mailbox proves who the user is, but not their
// second factor, so an account with MFA still needs a code. Every token of the user is revoked.
func (s *Server) ConfirmPasswordReset(ctx context.Context, req gen.ConfirmPasswordResetRequestObject) (gen.ConfirmPasswordResetResponseObject, error) {
	ip := clientIP(ctx)
	if ok, wait := s.lim.confirmIP.Allow(ip); !ok {
		return nil, errTooMany(wait)
	}

	hash, err := auth.HashPassword(req.Body.NewPassword)
	if err != nil {
		return nil, err
	}
	var user store.User

	err = s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		now := s.cfg.Now()

		uid, err := s.consumeEmailToken(ctx, tx, strings.TrimSpace(req.Body.Token), purposeReset, now)
		if err != nil {
			return err
		}

		if user, err = tx.GetUser(ctx, uid); err != nil {
			return err
		}

		if user.MFAEnabledAt != nil {
			// Returning an error rolls the transaction back, so a wrong code does not use up the token.
			code := deref(req.Body.MfaCode)
			if code == "" {
				return newError(401, problem.MFARequired, "Unauthorized", "this account requires a multi-factor code (mfa_code)")
			}

			if ok, wait := s.lim.mfaUser.Allow(uid); !ok {
				return errTooMany(wait)
			}

			ok, err := s.checkMFA(ctx, tx, user, code)
			if err != nil {
				return err
			}

			if !ok {
				s.lim.mfaUser.Fail(uid)
				return newError(401, problem.InvalidMFACode, "Unauthorized", "the multi-factor code is wrong or was already used")
			}
		}

		if err := tx.SetPassword(ctx, uid, hash); err != nil {
			return err
		}

		if err := tx.MarkEmailVerified(ctx, uid, now); err != nil { // the mailbox answered
			return err
		}

		n, err := tx.RevokeUserTokens(ctx, uid, "", now)
		if err != nil {
			return err
		}

		return s.audit(ctx, tx, "", uid, store.AuditUserPasswordReset, "users/"+uid, fmt.Sprintf("%d tokens revoked", n))
	})
	if errors.Is(err, store.ErrNotFound) {
		s.lim.confirmIP.Fail(ip)
		return nil, newError(400, problem.InvalidToken, "Bad Request", "the reset token is invalid, expired or already used")
	}

	if err != nil {
		var e *Error
		if errors.As(err, &e) && e.Code == "invalid-mfa-code" {
			s.lim.confirmIP.Fail(ip)
		}

		return nil, err
	}
	s.lim.loginEmail.Reset(user.Email)
	s.lim.loginPair.Reset(user.Email + " " + rateKey(ip))
	s.notifyPasswordChanged(ctx, user.Email)

	return gen.ConfirmPasswordReset204Response{}, nil
}

// ChangePassword sets a new password for a signed-in user who knows the current one. Their other
// tokens are revoked, so a leaked token stops working; the one making the call keeps working.
func (s *Server) ChangePassword(ctx context.Context, req gen.ChangePasswordRequestObject) (gen.ChangePasswordResponseObject, error) {
	p, err := needUser(ctx, false)
	if err != nil {
		return nil, err
	}

	if ok, wait := s.lim.pwUser.Allow(p.UserID); !ok {
		return nil, errTooMany(wait)
	}

	u, err := s.cfg.Store.GetUser(ctx, p.UserID)
	if err != nil {
		return nil, err
	}

	if !auth.VerifyPassword(req.Body.CurrentPassword, u.PasswordHash) {
		s.lim.pwUser.Fail(p.UserID)
		return nil, newError(403, problem.InvalidCredentials, "Forbidden", "the current password is wrong")
	}

	hash, err := auth.HashPassword(req.Body.NewPassword)
	if err != nil {
		return nil, err
	}

	err = s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		if err := tx.SetPassword(ctx, u.ID, hash); err != nil {
			return err
		}

		n, err := tx.RevokeUserTokens(ctx, u.ID, p.TokenID, s.cfg.Now())
		if err != nil {
			return err
		}

		return s.audit(ctx, tx, p.OrgID, u.ID, store.AuditUserPasswordChange, "users/"+u.ID, fmt.Sprintf("%d other tokens revoked", n))
	})
	if err != nil {
		return nil, err
	}
	s.lim.pwUser.Reset(p.UserID)
	s.notifyPasswordChanged(ctx, u.Email)

	return gen.ChangePassword204Response{}, nil
}

// notifyPasswordChanged tells the owner of the address, so an unexpected change is noticed.
func (s *Server) notifyPasswordChanged(ctx context.Context, to string) {
	body := "The password of your Marquire account was changed and all other sessions were signed out.\n\nIf this was not you, reset your password now (POST /v1/password-reset) and contact the administrator."
	if err := s.cfg.Mailer.Send(ctx, mailer.Message{To: to, Subject: "Your Marquire password was changed", Body: body}); err != nil {
		s.cfg.Logger.ErrorContext(ctx, "send password changed mail", slog.Any("err", err))
	}
}
