package handler

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/plan"
	"github.com/harehare/marquire/internal/problem"
	"github.com/harehare/marquire/internal/store"
)

func toBackup(b store.Backup) gen.Backup {
	out := gen.Backup{Id: b.ID, DatabaseId: string(b.DatabaseID), Kind: gen.BackupKind(b.Kind), State: gen.BackupState(b.State), CreateTime: b.CreatedAt}
	if b.Bytes > 0 {
		out.Bytes = &b.Bytes
	}

	return out
}

func (s *Server) ListBackups(ctx context.Context, req gen.ListBackupsRequestObject) (gen.ListBackupsResponseObject, error) {
	p, err := need(ctx, gen.DbRead)
	if err != nil {
		return nil, err
	}

	page, err := pageFrom(req.Params.PageSize, req.Params.PageToken)
	if err != nil {
		return nil, err
	}

	d, err := s.cfg.Store.GetDatabase(ctx, p.OrgID, ids.DatabaseID(req.Id))
	if err == store.ErrNotFound {
		return nil, errNotFound("database")
	}

	if err != nil {
		return nil, err
	}

	items, next, err := s.cfg.Store.ListBackups(ctx, p.OrgID, d.ID, page)
	if err != nil {
		return nil, err
	}

	out := gen.BackupList{Items: make([]gen.Backup, 0, len(items)), NextPageToken: nextToken(next)}
	for _, b := range items {
		if b.Kind == store.BackupBranch {
			continue // the copy a branch is made from is not the person's to restore from
		}
		out.Items = append(out.Items, toBackup(b))
	}

	return gen.ListBackups200JSONResponse(out), nil
}

func (s *Server) CreateBackup(ctx context.Context, req gen.CreateBackupRequestObject) (gen.CreateBackupResponseObject, error) {
	p, err := need(ctx, gen.DbWrite)
	if err != nil {
		return nil, err
	}

	op, err := s.idempotent(ctx, p.OrgID, req.Params.IdempotencyKey, "createBackup/"+req.Id, struct{}{}, func(tx store.Store) (operationResult, error) {
		d, err := tx.GetDatabase(ctx, p.OrgID, ids.DatabaseID(req.Id))
		if err == store.ErrNotFound {
			return operationResult{}, errNotFound("database")
		}

		if err != nil {
			return operationResult{}, err
		}

		if d.State == store.DatabaseDeleting {
			return operationResult{}, errConflict("database is being deleted")
		}

		if in, err := tx.GetInstance(ctx, d.ID); err == nil && in.CowOf != "" {
			return operationResult{}, errConflict("this database is a copy-on-write branch, which shares pages with its source and cannot be backed up")
		}

		org, err := tx.GetOrg(ctx, p.OrgID)
		if err != nil {
			return operationResult{}, err
		}

		if err := tx.LockOrg(ctx, org.ID); err != nil {
			return operationResult{}, err
		}

		n, err := tx.CountBackups(ctx, p.OrgID, d.ID)
		if err != nil {
			return operationResult{}, err
		}

		if limit := plan.For(org.Plan, org.LimitOverrides).MaxBackupsPerDatabase; n >= limit {
			return operationResult{}, errQuota("backups per database", limit)
		}

		used, err := tx.StorageUsed(ctx, org.ID)
		if err != nil {
			return operationResult{}, err
		}

		if limit := plan.For(org.Plan, org.LimitOverrides).MaxStorageBytes; used >= limit {
			return operationResult{}, errStorageFull(limit)
		}
		now := s.cfg.Now()

		b := store.Backup{ID: ids.New(), OrgID: p.OrgID, DatabaseID: d.ID, Kind: store.BackupManual, State: store.BackupPending, CreatedAt: now}
		if err := tx.CreateBackup(ctx, b); err != nil {
			return operationResult{}, err
		}

		op := newOperation(ctx, p.OrgID, store.OpCreateBackup, d.ID.Resource(), "backups/"+b.ID, now)
		if err := s.audit(ctx, tx, p.OrgID, p.UserID, store.AuditBackupCreate, "backups/"+b.ID, "database "+string(d.ID)); err != nil {
			return operationResult{}, err
		}

		return op, tx.CreateOperation(ctx, op)
	})
	if err != nil {
		return nil, err
	}

	return gen.CreateBackup202JSONResponse{OperationAcceptedJSONResponse: accepted(op)}, nil
}

func (s *Server) GetBackup(ctx context.Context, req gen.GetBackupRequestObject) (gen.GetBackupResponseObject, error) {
	p, err := need(ctx, gen.DbRead)
	if err != nil {
		return nil, err
	}

	b, err := s.cfg.Store.GetBackup(ctx, p.OrgID, req.Id)
	if err == store.ErrNotFound {
		return nil, errNotFound("backup")
	}

	if err != nil {
		return nil, err
	}

	if !p.mayUse(b.DatabaseID) {
		return nil, errNotFound("backup")
	}

	return gen.GetBackup200JSONResponse(toBackup(b)), nil
}

func (s *Server) DeleteBackup(ctx context.Context, req gen.DeleteBackupRequestObject) (gen.DeleteBackupResponseObject, error) {
	p, err := need(ctx, gen.DbAdmin)
	if err != nil {
		return nil, err
	}

	if err := s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		b, err := tx.GetBackup(ctx, p.OrgID, req.Id)
		if err != nil {
			return err
		}

		if b.State == store.BackupPending {
			return errConflict("the backup is still being taken; delete it when it finishes")
		}

		if err := tx.DeleteBackup(ctx, p.OrgID, req.Id); err != nil {
			return err
		}
		// What the backup stored is removed by a job, so a failure there is retried, not lost.
		op := newOperation(ctx, p.OrgID, store.OpDeleteBackup, b.DatabaseID.Resource(), "backups/"+b.ID, s.cfg.Now())
		if err := tx.CreateOperation(ctx, op); err != nil {
			return err
		}

		return s.audit(ctx, tx, p.OrgID, p.UserID, store.AuditBackupDelete, "backups/"+req.Id, "")
	}); err == store.ErrNotFound {
		return nil, errNotFound("backup")
	} else if err != nil {
		return nil, err
	}

	return gen.DeleteBackup204Response{}, nil
}

// ExportTTL is how long an exported backup can be downloaded.
const ExportTTL = 24 * time.Hour

func (s *Server) exportPath(opID string) string {
	return filepath.Join(s.cfg.ExportDir, opID+".tar.gz")
}

// exportState describes an export op for the API. expired exports are reported as absent.
func (s *Server) exportState(b store.Backup, op store.InstanceOp) gen.BackupExport {
	out := gen.BackupExport{BackupId: b.ID, State: gen.BackupExportStatePending}
	switch op.State {
	case store.InstanceOpSucceeded:
		if st, err := os.Stat(s.exportPath(op.ID)); err == nil && s.cfg.Now().Sub(op.UpdatedAt) < ExportTTL {
			exp := op.UpdatedAt.Add(ExportTTL)
			out.State, out.Bytes, out.ExpireTime = gen.BackupExportStateReady, ptr(st.Size()), &exp
		} else {
			out.State, out.Message = gen.BackupExportStateFailed, ptr("the download expired; ask for a new export")
		}
	case store.InstanceOpFailed, store.InstanceOpRejected:
		out.State, out.Message = gen.BackupExportStateFailed, ptr(problem.Scrub(op.Message))
	}

	return out
}

func (s *Server) exportBackup(ctx context.Context, p *principal, id string) (store.Backup, store.InstanceOp, error) {
	b, err := s.cfg.Store.GetBackup(ctx, p.OrgID, id)
	if errors.Is(err, store.ErrNotFound) {
		return b, store.InstanceOp{}, errNotFound("backup")
	}

	if err != nil {
		return b, store.InstanceOp{}, err
	}

	op, err := s.cfg.Store.GetOp(ctx, store.InstanceExport, b.DatabaseID, b.ID)
	if errors.Is(err, store.ErrNotFound) {
		return b, store.InstanceOp{}, errNotFound("export")
	}

	return b, op, err
}

func (s *Server) CreateBackupExport(ctx context.Context, req gen.CreateBackupExportRequestObject) (gen.CreateBackupExportResponseObject, error) {
	p, err := need(ctx, gen.DbAdmin)
	if err != nil {
		return nil, err
	}

	b, err := s.cfg.Store.GetBackup(ctx, p.OrgID, req.Id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, errNotFound("backup")
	}

	if err != nil {
		return nil, err
	}

	if b.State != store.BackupAvailable {
		return nil, errConflict("the backup is not available")
	}

	if s.cfg.ExportDir == "" {
		return nil, errConflict("this deployment cannot export backups")
	}

	held, err := s.cfg.Store.GetOp(ctx, store.InstanceBackup, b.DatabaseID, b.ID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, errConflict("this deployment cannot export backups: no agent holds this one")
	}

	if err != nil {
		return nil, err
	}
	now := s.cfg.Now()
	var out gen.BackupExport

	err = s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		if old, err := tx.GetOp(ctx, store.InstanceExport, b.DatabaseID, b.ID); err == nil {
			cur := s.exportState(b, old)
			if cur.State != gen.BackupExportStateFailed {
				out = cur
				return nil
			}
			// Expired or failed: remove it, with its file, and ask again.
			_ = os.Remove(s.exportPath(old.ID))
			if err := tx.DeleteOp(ctx, store.InstanceExport, b.DatabaseID, b.ID); err != nil {
				return err
			}
		} else if !errors.Is(err, store.ErrNotFound) {
			return err
		}

		holder, err := store.BackupHolder(ctx, tx, held, now)
		if err != nil {
			return err
		}

		op, err := tx.PutOp(ctx, store.InstanceOp{ID: ids.New(), Kind: store.InstanceExport, AgentID: holder, DatabaseID: b.DatabaseID, BackupID: b.ID, MqdbVersion: held.MqdbVersion, CreatedAt: now})
		if err != nil {
			return err
		}
		out = s.exportState(b, op)

		return s.audit(ctx, tx, p.OrgID, p.UserID, store.AuditBackupExport, "backups/"+b.ID, "")
	})
	if err != nil {
		return nil, err
	}

	return gen.CreateBackupExport202JSONResponse(out), nil
}

func (s *Server) GetBackupExport(ctx context.Context, req gen.GetBackupExportRequestObject) (gen.GetBackupExportResponseObject, error) {
	p, err := need(ctx, gen.DbAdmin)
	if err != nil {
		return nil, err
	}

	b, op, err := s.exportBackup(ctx, p, req.Id)
	if err != nil {
		return nil, err
	}

	return gen.GetBackupExport200JSONResponse(s.exportState(b, op)), nil
}

func (s *Server) DownloadBackup(ctx context.Context, req gen.DownloadBackupRequestObject) (gen.DownloadBackupResponseObject, error) {
	p, err := need(ctx, gen.DbAdmin)
	if err != nil {
		return nil, err
	}

	b, op, err := s.exportBackup(ctx, p, req.Id)
	if err != nil {
		return nil, err
	}

	if st := s.exportState(b, op); st.State != gen.BackupExportStateReady {
		return nil, errConflict("the export is not ready")
	}

	f, err := os.Open(s.exportPath(op.ID))
	if err != nil {
		return nil, errConflict("the export is not ready")
	}

	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}

	if err := s.audit(ctx, s.cfg.Store, p.OrgID, p.UserID, store.AuditBackupDownload, "backups/"+b.ID, ""); err != nil {
		f.Close()
		return nil, err
	}

	return downloadFile{f: f, size: info.Size()}, nil
}

// downloadFile streams the export and closes it, whatever the transport does.
type downloadFile struct {
	f    *os.File
	size int64
}

func (d downloadFile) VisitDownloadBackupResponse(w http.ResponseWriter) error {
	defer d.f.Close()
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Length", strconv.FormatInt(d.size, 10))
	w.Header().Set("Content-Disposition", `attachment; filename="backup.tar.gz"`)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, err := io.Copy(w, d.f)

	return err
}

func ptr[T any](v T) *T { return &v }
