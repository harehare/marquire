package handler

import (
	"context"
	"errors"
	"time"

	"github.com/harehare/marquire/internal/store"
)

// While a pepper rotation is in progress, a mailed secret may have been stored under a previous
// pepper, so lookups by hash try the current pepper first and then each previous one. These
// secrets are single use and short lived, so they are not migrated.

func (s *Server) consumeEmailToken(ctx context.Context, tx store.Store, secret, purpose string, now time.Time) (string, error) {
	var err error

	for _, hash := range s.cfg.Hasher.Candidates("email:" + secret) {
		var uid string
		if uid, err = tx.ConsumeEmailToken(ctx, hash, purpose, now); err == nil {
			return uid, nil
		}

		if !errors.Is(err, store.ErrNotFound) {
			return "", err
		}
	}

	return "", err
}

func (s *Server) consumeInvitation(ctx context.Context, tx store.Store, secret string, now time.Time) (store.Invitation, error) {
	return s.findInvitation(ctx, tx.ConsumeInvitation, secret, now)
}

func (s *Server) findInvitation(ctx context.Context, find func(context.Context, string, time.Time) (store.Invitation, error), secret string, now time.Time) (store.Invitation, error) {
	var err error

	for _, hash := range s.cfg.Hasher.Candidates("invite:" + secret) {
		var inv store.Invitation
		if inv, err = find(ctx, hash, now); err == nil {
			return inv, nil
		}

		if !errors.Is(err, store.ErrNotFound) {
			return store.Invitation{}, err
		}
	}

	return store.Invitation{}, err
}
