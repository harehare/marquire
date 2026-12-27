package handler

import (
	"context"
	"errors"
	"regexp"
	"strings"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/auth"
	"github.com/harehare/marquire/internal/problem"
	"github.com/harehare/marquire/internal/store"
)

var sixDigits = regexp.MustCompile(`^[0-9]{6}$`)

// checkMFA verifies a TOTP code or a recovery code for u. A TOTP code is accepted once per time
// step, and a recovery code once ever, so a captured code cannot be replayed.
func (s *Server) checkMFA(ctx context.Context, st store.Store, u store.User, code string) (bool, error) {
	code = strings.TrimSpace(code)
	if sixDigits.MatchString(code) {
		if u.MFASecret == "" {
			return false, nil
		}

		secret, err := s.cfg.Sealer.Open(u.MFASecret)
		if err != nil {
			return false, err
		}

		step, ok := auth.MatchTOTP(secret, code, s.cfg.Now())
		if !ok {
			return false, nil
		}

		return st.AdvanceMFAStep(ctx, u.ID, step)
	}
	// Codes issued before a pepper rotation are stored under the old pepper.
	for _, hash := range s.cfg.Hasher.Candidates("recovery:" + auth.NormalizeRecoveryCode(code)) {
		if ok, err := st.UseRecoveryCode(ctx, u.ID, hash, s.cfg.Now()); ok || err != nil {
			return ok, err
		}
	}

	return false, nil
}

func (s *Server) recoveryHash(code string) string {
	return s.cfg.Hasher.Hash("recovery:" + auth.NormalizeRecoveryCode(code))
}

func (s *Server) newRecoveryCodes() (plain, hashes []string) {
	plain = auth.NewRecoveryCodes(10)
	for _, c := range plain {
		hashes = append(hashes, s.recoveryHash(c))
	}

	return plain, hashes
}

// mfaAttempt enforces the per-user attempt limit and returns the loaded user.
func (s *Server) mfaAttempt(ctx context.Context) (*principal, store.User, error) {
	p, err := needUser(ctx, false)
	if err != nil {
		return nil, store.User{}, err
	}

	if ok, wait := s.lim.mfaUser.Allow(p.UserID); !ok {
		return nil, store.User{}, errTooMany(wait)
	}
	u, err := s.cfg.Store.GetUser(ctx, p.UserID)

	return p, u, err
}

func (s *Server) SetupTotp(ctx context.Context, _ gen.SetupTotpRequestObject) (gen.SetupTotpResponseObject, error) {
	p, err := needUser(ctx, false)
	if err != nil {
		return nil, err
	}

	u, err := s.cfg.Store.GetUser(ctx, p.UserID)
	if err != nil {
		return nil, err
	}

	if u.MFAEnabledAt != nil {
		return nil, errConflict("multi-factor authentication is already enabled; disable it first")
	}

	// Else a script in the page could set up a factor it knows, and confirm itself with that.
	if err := s.needConfirmed(ctx, p); err != nil {
		return nil, err
	}

	secret := auth.NewTOTPSecret()

	sealed, err := s.cfg.Sealer.Seal(secret)
	if err != nil {
		return nil, err
	}

	if err := s.cfg.Store.SetMFASecret(ctx, u.ID, sealed); err != nil {
		return nil, err
	}

	return gen.SetupTotp200JSONResponse{Secret: secret, OtpauthUri: auth.OTPAuthURI(s.cfg.Issuer, u.Email, secret)}, nil
}

func (s *Server) ConfirmTotp(ctx context.Context, req gen.ConfirmTotpRequestObject) (gen.ConfirmTotpResponseObject, error) {
	p, u, err := s.mfaAttempt(ctx)
	if err != nil {
		return nil, err
	}

	if u.MFAEnabledAt != nil {
		return nil, errConflict("multi-factor authentication is already enabled")
	}

	if u.MFASecret == "" {
		return nil, errConflict("start setup first (POST /v1/mfa/totp/setup)")
	}

	secret, err := s.cfg.Sealer.Open(u.MFASecret)
	if err != nil {
		return nil, err
	}

	step, ok := auth.MatchTOTP(secret, req.Body.Code, s.cfg.Now())
	if !ok {
		s.lim.mfaUser.Fail(u.ID)
		return nil, errInvalid("code", "the code does not match; check the clock on your device")
	}
	plain, hashes := s.newRecoveryCodes()

	err = s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		if err := tx.EnableMFA(ctx, u.ID, s.cfg.Now(), hashes); err != nil {
			return err
		}
		// The confirming code counts as used, so it cannot also log in.
		if _, err := tx.AdvanceMFAStep(ctx, u.ID, step); err != nil {
			return err
		}

		return s.audit(ctx, tx, p.OrgID, u.ID, store.AuditMFAEnable, "users/"+u.ID, "")
	})
	if errors.Is(err, store.ErrNotFound) {
		return nil, errConflict("multi-factor authentication is already enabled")
	}

	if err != nil {
		return nil, err
	}
	s.lim.mfaUser.Reset(u.ID)

	return gen.ConfirmTotp200JSONResponse{RecoveryCodes: plain}, nil
}

func (s *Server) DisableTotp(ctx context.Context, req gen.DisableTotpRequestObject) (gen.DisableTotpResponseObject, error) {
	p, u, err := s.mfaAttempt(ctx)
	if err != nil {
		return nil, err
	}

	if u.MFAEnabledAt == nil {
		return nil, errConflict("multi-factor authentication is not enabled")
	}

	ok := auth.VerifyPassword(req.Body.Password, u.PasswordHash)
	if ok {
		ok, err = s.checkMFA(ctx, s.cfg.Store, u, req.Body.Code)
		if err != nil {
			return nil, err
		}
	}

	if !ok {
		s.lim.mfaUser.Fail(u.ID)
		return nil, newError(401, problem.InvalidCredentials, "Unauthorized", "the password or code is wrong")
	}

	if err := s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		if err := tx.DisableMFA(ctx, u.ID); err != nil {
			return err
		}

		return s.audit(ctx, tx, p.OrgID, u.ID, store.AuditMFADisable, "users/"+u.ID, "")
	}); err != nil {
		return nil, err
	}
	s.lim.mfaUser.Reset(u.ID)

	return gen.DisableTotp204Response{}, nil
}

func (s *Server) RegenerateRecoveryCodes(ctx context.Context, req gen.RegenerateRecoveryCodesRequestObject) (gen.RegenerateRecoveryCodesResponseObject, error) {
	p, u, err := s.mfaAttempt(ctx)
	if err != nil {
		return nil, err
	}

	if u.MFAEnabledAt == nil {
		return nil, errConflict("multi-factor authentication is not enabled")
	}

	ok, err := s.checkMFA(ctx, s.cfg.Store, u, req.Body.Code)
	if err != nil {
		return nil, err
	}

	if !ok {
		s.lim.mfaUser.Fail(u.ID)
		return nil, newError(401, problem.InvalidMFACode, "Unauthorized", "the code is wrong or was already used")
	}

	plain, hashes := s.newRecoveryCodes()
	if err := s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		if err := tx.ReplaceRecoveryCodes(ctx, u.ID, hashes); err != nil {
			return err
		}

		return s.audit(ctx, tx, p.OrgID, u.ID, store.AuditMFARecoveryCodesRegenerate, "users/"+u.ID, "")
	}); err != nil {
		return nil, err
	}

	return gen.RegenerateRecoveryCodes200JSONResponse{RecoveryCodes: plain}, nil
}
