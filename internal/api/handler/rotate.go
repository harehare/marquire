package handler

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"github.com/harehare/marquire/internal/ids"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/store"
)

// RotateDatabaseKey stages a new instance key. The gateway keeps using the current key until the
// agent has made the instance accept the new one; the gateway's sweep then switches over.
func (s *Server) RotateDatabaseKey(ctx context.Context, req gen.RotateDatabaseKeyRequestObject) (gen.RotateDatabaseKeyResponseObject, error) {
	p, err := need(ctx, gen.DbAdmin)
	if err != nil {
		return nil, err
	}
	revoke := req.Body != nil && req.Body.RevokePrevious != nil && *req.Body.RevokePrevious

	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return nil, err
	}

	sealed, err := s.cfg.Sealer.Seal(hex.EncodeToString(raw))
	if err != nil {
		return nil, err
	}

	err = s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		d, err := tx.GetDatabase(ctx, p.OrgID, ids.DatabaseID(req.Id))
		if err == store.ErrNotFound {
			return errNotFound("database")
		}

		if err != nil {
			return err
		}

		if d.State != store.DatabaseActive {
			return errConflict(fmt.Sprintf("the database is %s; its key can be rotated once it is active", d.State))
		}

		switch _, err := tx.BeginKeyRotation(ctx, d.ID, sealed, revoke, s.cfg.Now()); err {
		case nil:
		case store.ErrNotFound:
			return errConflict("the database has no instance yet")
		case store.ErrConflict:
			return errConflict("a key rotation is already under way")
		default:
			return err
		}

		return s.audit(ctx, tx, p.OrgID, p.UserID, store.AuditDatabaseRotateKey, d.ID.Resource(), fmt.Sprintf("revoke_previous %t", revoke))
	})
	if err != nil {
		return nil, err
	}

	return gen.RotateDatabaseKey202JSONResponse{State: gen.Rotating, RevokePrevious: revoke}, nil
}
