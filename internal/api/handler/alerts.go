package handler

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/harehare/marquire/internal/alert"
	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/store"
)

func (s *Server) ListAlerts(ctx context.Context, _ gen.ListAlertsRequestObject) (gen.ListAlertsResponseObject, error) {
	p, err := need(ctx, gen.DbRead)
	if err != nil {
		return nil, err
	}

	all, err := s.cfg.Store.ListAlerts(ctx, p.OrgID)
	if err != nil {
		return nil, err
	}
	out := gen.AlertList{Items: []gen.Alert{}}

	full := slices.ContainsFunc(all, func(a store.Alert) bool { return a.Kind == store.AlertStorageFull })

	for _, a := range all {
		if a.DatabaseID == "" && p.dbs != nil || a.DatabaseID != "" && !p.mayUse(a.DatabaseID) || full && a.Kind == store.AlertStorageNear {
			continue
		}
		x := gen.Alert{Kind: gen.AlertKind(a.Kind.Public()), OpenTime: a.OpenedAt}
		var name string

		if a.DatabaseID == "" {
			o, err := s.cfg.Store.GetOrg(ctx, p.OrgID)
			if err != nil {
				return nil, err
			}
			name = o.Name
		} else {
			d, err := s.cfg.Store.GetDatabase(ctx, p.OrgID, a.DatabaseID)
			if errors.Is(err, store.ErrNotFound) {
				continue // deleted since
			} else if err != nil {
				return nil, err
			}
			id := string(a.DatabaseID)
			x.DatabaseId, name = &id, d.Name
		}

		t := alert.Describe(a.Kind, name)
		x.Title, x.Detail = t.Title, strings.TrimSpace(a.Detail+" "+t.Advice)
		out.Items = append(out.Items, x)
	}

	return gen.ListAlerts200JSONResponse(out), nil
}

func (s *Server) GetNotifications(ctx context.Context, _ gen.GetNotificationsRequestObject) (gen.GetNotificationsResponseObject, error) {
	p, err := needUser(ctx, false)
	if err != nil {
		return nil, err
	}

	muted, err := s.cfg.Store.ListMutedTopics(ctx, p.UserID)
	if err != nil {
		return nil, err
	}
	on := func(t store.Topic) bool { return !slices.Contains(muted, t) }
	documents := on(store.TopicDocuments)

	return gen.GetNotifications200JSONResponse{Usage: on(store.TopicUsage), Backups: on(store.TopicBackups), Databases: on(store.TopicDatabases), Documents: &documents}, nil
}

func (s *Server) SetNotifications(ctx context.Context, req gen.SetNotificationsRequestObject) (gen.SetNotificationsResponseObject, error) {
	p, err := needUser(ctx, false)
	if err != nil {
		return nil, err
	}

	if !p.signedIn() {
		return nil, errForbidden("sign in to change this: an API token, or a session made with one, cannot")
	}
	var muted []store.Topic

	for t, on := range map[store.Topic]bool{store.TopicUsage: req.Body.Usage, store.TopicBackups: req.Body.Backups, store.TopicDatabases: req.Body.Databases} {
		if !on {
			muted = append(muted, t)
		}
	}

	// Left out by who does not know of it: it stays as it is.
	if req.Body.Documents == nil {
		was, err := s.cfg.Store.ListMutedTopics(ctx, p.UserID)
		if err != nil {
			return nil, err
		}
		on := !slices.Contains(was, store.TopicDocuments)
		req.Body.Documents = &on
	}

	if !*req.Body.Documents {
		muted = append(muted, store.TopicDocuments)
	}

	if err := s.cfg.Store.Tx(ctx, func(tx store.Store) error { return tx.SetMutedTopics(ctx, p.UserID, muted) }); err != nil {
		return nil, err
	}

	return gen.SetNotifications200JSONResponse(*req.Body), nil
}
