package handler

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/plan"
	"github.com/harehare/marquire/internal/problem"
	"github.com/harehare/marquire/internal/store"
)

func etag(version int64) string { return `"` + strconv.FormatInt(version, 10) + `"` }

// parseETag accepts "3" and W/"3". A missing header is 428; an unparsable one never matches (412).
func parseETag(h *string) (int64, *Error) {
	if h == nil || strings.TrimSpace(*h) == "" {
		return 0, newError(428, problem.PreconditionRequired, "Precondition Required", "If-Match header with the resource's ETag is required")
	}
	v := strings.Trim(strings.TrimPrefix(strings.TrimSpace(*h), "W/"), `"`)

	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return -1, nil
	}

	return n, nil
}

func errPrecondition() *Error {
	return newError(412, problem.PreconditionFailed, "Precondition Failed", "the resource changed; fetch it again and retry with the new ETag")
}

func toDatabase(d store.Database) gen.Database {
	out := gen.Database{Id: string(d.ID), Name: d.Name, State: gen.DatabaseState(d.State), MqdbVersion: d.MqdbVersion,
		Config:  gen.DatabaseConfig{TimeoutS: d.Config.TimeoutS, RateLimitRps: d.Config.RateLimitRPS, AccessLog: d.Config.AccessLog, Replicated: d.Config.Replicated, IdleAfterS: d.Config.IdleAfterS, Protected: d.Config.Protected, RequireReview: d.Config.RequireReview, ReviewByAdmins: d.Config.ReviewByAdmins, SearchLog: d.Config.SearchLog, SemanticSearch: d.Config.SemanticSearch, DocumentHistory: d.Config.DocumentHistory},
		Version: d.Version, Generation: d.Generation, CreateTime: d.CreatedAt}
	if d.BranchedFrom != "" && d.ExpiresAt != nil {
		out.Branch = &struct {
			DatabaseId  gen.Uuid  `json:"database_id"`
			ExpireTime  time.Time `json:"expire_time"`
			SharesPages *bool     `json:"shares_pages,omitempty"`
		}{DatabaseId: string(d.BranchedFrom), ExpireTime: *d.ExpiresAt}
	} else if d.RestoredFromBackup != "" {
		out.RestoredFrom = &struct {
			BackupId   gen.Uuid   `json:"backup_id"`
			DatabaseId gen.Uuid   `json:"database_id"`
			ToTime     *time.Time `json:"to_time,omitempty"`
		}{BackupId: d.RestoredFromBackup, DatabaseId: string(d.RestoredFromDatabase)}
		if t, err := time.Parse(time.RFC3339Nano, d.RestoredToTime); err == nil {
			out.RestoredFrom.ToTime = &t
		}
	}

	return out
}

// canReplicate refuses to promise a copy that nothing would make.
func (s *Server) canReplicate(c *gen.DatabaseConfig) *Error {
	if c != nil && c.Replicated != nil && *c.Replicated && s.cfg.NoReplication {
		return errInvalid("config.replicated", "this service has no backup destination (--backup-url), so databases cannot be replicated")
	}

	return nil
}

func (s *Server) canSearchByMeaning(c *gen.DatabaseConfig) *Error {
	if c != nil && c.SemanticSearch != nil && *c.SemanticSearch && s.cfg.NoSemanticSearch {
		return errInvalid("config.semantic_search", "this service has no embeddings API (--embed-url), so it cannot search by meaning")
	}

	return nil
}

func fromConfig(c *gen.DatabaseConfig, base store.DatabaseConfig) store.DatabaseConfig {
	if c == nil {
		return base
	}

	if c.TimeoutS != nil {
		base.TimeoutS = c.TimeoutS
	}

	if c.RateLimitRps != nil {
		base.RateLimitRPS = c.RateLimitRps
	}

	if c.Replicated != nil {
		base.Replicated = c.Replicated
	}

	if c.AccessLog != nil {
		base.AccessLog = c.AccessLog
	}

	if c.IdleAfterS != nil {
		base.IdleAfterS = c.IdleAfterS
	}

	if c.Protected != nil {
		base.Protected = c.Protected
	}

	if c.RequireReview != nil {
		base.RequireReview = c.RequireReview
	}

	if c.ReviewByAdmins != nil {
		base.ReviewByAdmins = c.ReviewByAdmins
	}

	if c.SearchLog != nil {
		base.SearchLog = c.SearchLog
	}

	if c.SemanticSearch != nil {
		base.SemanticSearch = c.SemanticSearch
	}

	if c.DocumentHistory != nil {
		base.DocumentHistory = c.DocumentHistory
	}

	return base
}

func (s *Server) ListDatabases(ctx context.Context, req gen.ListDatabasesRequestObject) (gen.ListDatabasesResponseObject, error) {
	p, err := need(ctx, gen.DbRead)
	if err != nil {
		return nil, err
	}

	page, err := pageFrom(req.Params.PageSize, req.Params.PageToken)
	if err != nil {
		return nil, err
	}

	list := s.cfg.Store.ListDatabases
	if req.Params.Deleted != nil && *req.Params.Deleted {
		list = s.cfg.Store.ListDeletedDatabases
	}

	items, next, err := list(ctx, p.OrgID, page)
	if err != nil {
		return nil, err
	}

	insts, err := s.cfg.Store.ListOrgInstances(ctx, p.OrgID)
	if err != nil {
		return nil, err
	}
	byID := make(map[ids.DatabaseID]store.Instance, len(insts))

	for _, in := range insts {
		byID[in.DatabaseID] = in
	}
	out := gen.DatabaseList{Items: make([]gen.Database, 0, len(items)), NextPageToken: nextToken(next)}

	for _, d := range items {
		if p.mayUse(d.ID) {
			g := toDatabase(d)
			setAccess(&g, p)
			if d.DeletedAt != nil {
				g.State, g.DeleteTime, g.PurgeTime = gen.DatabaseStateDeleted, d.DeletedAt, d.PurgeAt
			}

			if in, ok := byID[d.ID]; ok && d.State == store.DatabaseActive {
				setServing(&g, in)
			}
			out.Items = append(out.Items, g)
		}
	}

	return gen.ListDatabases200JSONResponse(out), nil
}

func (s *Server) GetDatabase(ctx context.Context, req gen.GetDatabaseRequestObject) (gen.GetDatabaseResponseObject, error) {
	p, err := need(ctx, gen.DbRead)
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
	tag := etag(d.Version)
	out := toDatabase(d)
	setAccess(&out, p)

	if in, err := s.cfg.Store.GetInstance(ctx, d.ID); err == nil && d.State == store.DatabaseActive {
		setServing(&out, in)
	}

	if d.Config.Replicated != nil && *d.Config.Replicated {
		in, err := s.cfg.Store.GetInstance(ctx, d.ID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
		out.ReplicatedTime = in.ReplicatedAt
	}

	return gen.GetDatabase200JSONResponse{Body: out, Headers: gen.GetDatabase200ResponseHeaders{ETag: &tag}}, nil
}

func (s *Server) CreateDatabase(ctx context.Context, req gen.CreateDatabaseRequestObject) (gen.CreateDatabaseResponseObject, error) {
	p, err := need(ctx, gen.DbWrite)
	if err != nil {
		return nil, err
	}
	b := req.Body

	// Where members are not to change every database, handing them out is the administrators'.
	if !p.manages() && p.memberAccess != store.AccessWrite {
		return nil, errForbidden("in this organization only an owner or admin creates databases")
	}

	op, err := s.idempotent(ctx, p.OrgID, req.Params.IdempotencyKey, "createDatabase", b, func(tx store.Store) (operationResult, error) {
		if err := s.canReplicate(b.Config); err != nil {
			return operationResult{}, err
		}

		if err := s.canSearchByMeaning(b.Config); err != nil {
			return operationResult{}, err
		}

		// Whoever may write may make a database, but not decide these.
		if cfg := fromConfig(b.Config, store.DatabaseConfig{}); cfg.Semantic() || cfg.LogsSearches() {
			if _, err := need(ctx, gen.DbAdmin); err != nil {
				return operationResult{}, err
			}
		}

		org, err := tx.GetOrg(ctx, p.OrgID)
		if err != nil {
			return operationResult{}, err
		}

		if err := tx.LockOrg(ctx, org.ID); err != nil {
			return operationResult{}, err
		}

		n, err := tx.CountDatabases(ctx, org.ID)
		if err != nil {
			return operationResult{}, err
		}

		if limit := plan.For(org.Plan, org.LimitOverrides).MaxDatabases; n >= limit {
			return operationResult{}, errQuota("databases", limit)
		}

		if err := s.checkIdle(ctx, tx, org, fromConfig(b.Config, store.DatabaseConfig{}), ""); err != nil {
			return operationResult{}, err
		}
		now := s.cfg.Now()

		ver := s.cfg.DefaultMqdbVersion
		if b.MqdbVersion != nil {
			ver = *b.MqdbVersion
		}

		d := store.Database{ID: ids.NewDatabaseID(), OrgID: p.OrgID, Name: b.Name, MqdbVersion: ver, State: store.DatabaseCreating,
			Config: fromConfig(b.Config, store.DatabaseConfig{}), Version: 1, Generation: 1, CreatedAt: now, UpdatedAt: now}
		if err := tx.CreateDatabase(ctx, d); err == store.ErrAlreadyExists {
			return operationResult{}, errConflict(fmt.Sprintf("database %q already exists", b.Name))
		} else if err != nil {
			return operationResult{}, err
		}

		op := newOperation(ctx, p.OrgID, store.OpCreateDatabase, d.ID.Resource(), d.ID.Resource(), now)
		if err := s.audit(ctx, tx, p.OrgID, p.UserID, store.AuditDatabaseCreate, d.ID.Resource(), "name "+d.Name); err != nil {
			return operationResult{}, err
		}

		return op, tx.CreateOperation(ctx, op)
	})
	if err != nil {
		return nil, err
	}

	return gen.CreateDatabase202JSONResponse{OperationAcceptedJSONResponse: accepted(op)}, nil
}

func (s *Server) UpdateDatabase(ctx context.Context, req gen.UpdateDatabaseRequestObject) (gen.UpdateDatabaseResponseObject, error) {
	p, err := need(ctx, gen.DbWrite)
	if err != nil {
		return nil, err
	}

	b := req.Body
	if b.Name == nil && b.MqdbVersion == nil && b.Config == nil {
		return nil, errInvalid("/", "patch must change at least one field")
	}

	op, err := s.idempotent(ctx, p.OrgID, req.Params.IdempotencyKey, "updateDatabase/"+req.Id+"/"+deref(req.Params.IfMatch), b, func(tx store.Store) (operationResult, error) {
		d, err := s.mutableDatabase(ctx, tx, p.OrgID, req.Id, req.Params.IfMatch)
		if err != nil {
			return operationResult{}, err
		}

		if b.Name != nil {
			d.Name = *b.Name
		}

		if b.MqdbVersion != nil {
			d.MqdbVersion = *b.MqdbVersion
		}
		// Whoever may write may not lift what stops writes: protection is the administrators'.
		if b.Config != nil && b.Config.Protected != nil && *b.Config.Protected != d.Config.ProtectionOn() {
			if _, err := need(ctx, gen.DbAdmin); err != nil {
				return operationResult{}, err
			}
		}
		// Keeping what people search for is theirs to decide too, and stopping forgets it.
		if b.Config != nil && b.Config.SearchLog != nil && *b.Config.SearchLog != d.Config.LogsSearches() {
			if _, err := need(ctx, gen.DbAdmin); err != nil {
				return operationResult{}, err
			}

			if err := tx.DeleteSearches(ctx, d.ID); err != nil {
				return operationResult{}, err
			}
		}
		// Whoever may write may not stop what undoes it.
		if b.Config != nil && b.Config.DocumentHistory != nil && *b.Config.DocumentHistory != d.Config.KeepsHistory() {
			if _, err := need(ctx, gen.DbAdmin); err != nil {
				return operationResult{}, err
			}
		}
		// It sends the documents to another service.
		if b.Config != nil && b.Config.SemanticSearch != nil && *b.Config.SemanticSearch != d.Config.Semantic() {
			if _, err := need(ctx, gen.DbAdmin); err != nil {
				return operationResult{}, err
			}
		}
		// Nor may a token made for code lift the review that stands between it and the database.
		if c := b.Config; c != nil && (c.RequireReview != nil && *c.RequireReview != d.Config.ReviewRequired() || c.ReviewByAdmins != nil && *c.ReviewByAdmins != d.Config.AdminsReview()) {
			if !p.signedIn() || !p.manages() {
				return operationResult{}, errForbidden("only an owner or admin who is signed in can change what review a database requires")
			}
		}
		d.Config = fromConfig(b.Config, d.Config)
		if err := s.canReplicate(b.Config); err != nil {
			return operationResult{}, err
		}

		if err := s.canSearchByMeaning(b.Config); err != nil {
			return operationResult{}, err
		}

		if b.Config != nil && b.Config.IdleAfterS != nil {
			org, err := tx.GetOrg(ctx, p.OrgID)
			if err != nil {
				return operationResult{}, err
			}

			if err := tx.LockOrg(ctx, org.ID); err != nil {
				return operationResult{}, err
			}

			if err := s.checkIdle(ctx, tx, org, d.Config, d.ID); err != nil {
				return operationResult{}, err
			}
		}

		return s.saveAndRecord(ctx, tx, d, store.OpUpdateDatabase, store.AuditDatabaseUpdate)
	})
	if err != nil {
		return nil, err
	}

	return gen.UpdateDatabase202JSONResponse{OperationAcceptedJSONResponse: accepted(op)}, nil
}

func (s *Server) DeleteDatabase(ctx context.Context, req gen.DeleteDatabaseRequestObject) (gen.DeleteDatabaseResponseObject, error) {
	p, err := need(ctx, gen.DbAdmin)
	if err != nil {
		return nil, err
	}

	now := req.Params.Purge != nil && *req.Params.Purge

	route := "deleteDatabase/" + req.Id + "/" + deref(req.Params.IfMatch)
	if now {
		route += "/purge"
	}

	op, err := s.idempotent(ctx, p.OrgID, req.Params.IdempotencyKey, route, struct{}{}, func(tx store.Store) (operationResult, error) {
		d, err := s.mutableDatabase(ctx, tx, p.OrgID, req.Id, req.Params.IfMatch)
		if err != nil {
			return operationResult{}, err
		}
		if d.Config.IsProtected() {
			return operationResult{}, errConflict("the database is protected or requires review; turn that off first")
		}

		if err := tx.LockOrg(ctx, p.OrgID); err != nil {
			return operationResult{}, err
		}

		if n, err := tx.CountCowBranches(ctx, d.ID); err != nil {
			return operationResult{}, err
		} else if n > 0 {
			return operationResult{}, errConflict("the database has branches that read its pages; delete them first")
		}
		// A branch is a scratch copy, and one that never became active holds nothing to keep.
		if !now && s.cfg.DeleteGrace > 0 && d.BranchedFrom == "" && d.State == store.DatabaseActive {
			at := s.cfg.Now().Add(s.cfg.DeleteGrace)
			d.PurgeAt = &at
		}
		d.State = store.DatabaseDeleting

		return s.saveAndRecord(ctx, tx, d, store.OpDeleteDatabase, store.AuditDatabaseDelete)
	})
	if err != nil {
		return nil, err
	}

	return gen.DeleteDatabase202JSONResponse{OperationAcceptedJSONResponse: accepted(op)}, nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}

	return *s
}

// mutableDatabase loads a database for change, enforcing If-Match and that it is not being deleted.
func (s *Server) mutableDatabase(ctx context.Context, tx store.Store, orgID ids.OrgID, name string, ifMatch *string) (store.Database, error) {
	want, perr := parseETag(ifMatch)
	if perr != nil {
		return store.Database{}, perr
	}

	d, err := tx.GetDatabase(ctx, orgID, ids.DatabaseID(name))
	if err == store.ErrNotFound {
		return d, errNotFound("database")
	}

	if err != nil {
		return d, err
	}

	if d.State == store.DatabaseDeleting {
		return d, errConflict("database is being deleted")
	}

	if d.Version != want {
		return d, errPrecondition()
	}

	return d, nil
}

// saveAndRecord bumps version and generation, saves d, and records the Operation for the change.
func (s *Server) saveAndRecord(ctx context.Context, tx store.Store, d store.Database, opType store.OperationType, action store.AuditAction) (operationResult, error) {
	now := s.cfg.Now()
	d.Version++
	d.Generation++

	d.UpdatedAt = now
	if err := tx.UpdateDatabase(ctx, d); err == store.ErrConflict {
		return operationResult{}, errPrecondition()
	} else if err == store.ErrAlreadyExists {
		return operationResult{}, errConflict(fmt.Sprintf("database name %q is already used", d.Name))
	} else if err != nil {
		return operationResult{}, err
	}

	op := newOperation(ctx, d.OrgID, opType, d.ID.Resource(), d.ID.Resource(), now)
	if err := s.audit(ctx, tx, d.OrgID, actor(ctx), action, d.ID.Resource(), "name "+d.Name); err != nil {
		return operationResult{}, err
	}

	return op, tx.CreateOperation(ctx, op)
}

// setServing says whether the instance serves queries, and what a compaction would reclaim.
func setServing(g *gen.Database, in store.Instance) {
	state := gen.DatabaseServingStateStopped

	switch {
	case in.Hold != "":
		state = gen.DatabaseServingStateCompacting
	case in.Run == store.RunRunning && in.Phase == store.PhaseRunning:
		state = gen.DatabaseServingStateRunning
	case in.Run == store.RunRunning:
		state = gen.DatabaseServingStateStarting
	case in.Run != store.RunStopped:
		return // being removed
	}
	if in.CowOf != "" && g.Branch != nil {
		shares := true
		g.Branch.SharesPages = &shares
	}
	g.Serving = &struct {
		ReclaimableBytes        *int64                   `json:"reclaimable_bytes,omitempty"`
		ReclaimableMeasuredTime *time.Time               `json:"reclaimable_measured_time,omitempty"`
		State                   gen.DatabaseServingState `json:"state"`
	}{State: state, ReclaimableBytes: in.DeadBytes, ReclaimableMeasuredTime: in.DeadMeasuredAt}
}
