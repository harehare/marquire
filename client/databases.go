package client

import (
	"context"
	"net/url"
	"strings"
	"time"
)

type Database struct {
	ID          string         `json:"id"`
	Name        string         `json:"name"`
	State       string         `json:"state"`
	MqdbVersion string         `json:"mqdb_version"`
	Config      DatabaseConfig `json:"config"`
	CreateTime  string         `json:"create_time"`
	// Access is what the caller may do with it as a member of the organization: AccessRead or
	// AccessWrite. The scopes of a token can allow less.
	Access string `json:"access,omitempty"`
	// DeleteTime and PurgeTime are set on a deleted database: when it was deleted, and when it
	// is removed for good.
	DeleteTime string `json:"delete_time,omitempty"`
	PurgeTime  string `json:"purge_time,omitempty"`
	// Branch is set on a branch: the database it was copied from and when it is deleted.
	Branch *struct {
		DatabaseID string `json:"database_id"`
		ExpireTime string `json:"expire_time"`
	} `json:"branch,omitempty"`
}

// DatabaseConfig holds a database's settings. A nil field is not set: in a request, the service
// leaves it as it is.
type DatabaseConfig struct {
	TimeoutS     *int  `json:"timeout_s,omitempty"`
	RateLimitRPS *int  `json:"rate_limit_rps,omitempty"`
	AccessLog    *bool `json:"access_log,omitempty"`
	Replicated   *bool `json:"replicated,omitempty"`
	// IdleAfterS is the seconds without a query before the database scales to zero; 0 keeps it
	// running (a plan limits how many may). Nil leaves the service's default.
	IdleAfterS *int `json:"idle_after_s,omitempty"`
	// Protected refuses writes made directly to the database, and deleting it: it changes by
	// merging a branch. Turning it on or off needs db:admin.
	Protected *bool `json:"protected,omitempty"`
	// RequireReview takes a branch's changes only once approved, and refuses direct writes.
	// ReviewByAdmins leaves approving to owners and admins. Only an owner or admin who is signed
	// in can change either.
	RequireReview  *bool `json:"require_review,omitempty"`
	ReviewByAdmins *bool `json:"review_by_admins,omitempty"`
	// SearchLog keeps what is searched for, for Searches. Turning it on or off needs db:admin, and
	// turning it off deletes what was kept.
	SearchLog *bool `json:"search_log,omitempty"`
	// SemanticSearch sends the documents to the service's embeddings API, so that Search also goes
	// by meaning. Turning it on or off needs db:admin.
	SemanticSearch *bool `json:"semantic_search,omitempty"`
	// DocumentHistory keeps earlier versions of the documents, for DocumentVersions and RestoreDocument.
	DocumentHistory *bool `json:"document_history,omitempty"`
}

// DatabaseSpec describes a database to create. Only Name is required.
type DatabaseSpec struct {
	Name        string          `json:"name"`
	MqdbVersion string          `json:"mqdb_version,omitempty"`
	Config      *DatabaseConfig `json:"config,omitempty"`
}

// DatabasePatch is a change to a database. At least one field must be set.
type DatabasePatch struct {
	Name        string          `json:"name,omitempty"`
	MqdbVersion string          `json:"mqdb_version,omitempty"`
	Config      *DatabaseConfig `json:"config,omitempty"`
}

func (c *Client) ListDatabases(ctx context.Context) ([]Database, error) {
	return c.listDatabases(ctx, "")
}

func (c *Client) listDatabases(ctx context.Context, filter string) ([]Database, error) {
	var all []Database
	tok := ""

	for {
		var page struct {
			Items []Database `json:"items"`
			Next  string     `json:"next_page_token"`
		}

		q := "/v1/databases?page_size=100" + filter
		if tok != "" {
			q += "&page_token=" + url.QueryEscape(tok)
		}

		if _, err := c.do(ctx, "GET", q, nil, nil, &page); err != nil {
			return nil, err
		}

		all = append(all, page.Items...)
		if page.Next == "" {
			return all, nil
		}
		tok = page.Next
	}
}

func (c *Client) GetDatabase(ctx context.Context, id string) (Database, error) {
	var d Database
	_, err := c.do(ctx, "GET", "/v1/databases/"+id, nil, nil, &d)

	return d, err
}

// FindDatabase accepts an ID or a name.
func (c *Client) FindDatabase(ctx context.Context, idOrName string) (Database, error) {
	if d, err := c.GetDatabase(ctx, idOrName); err == nil {
		return d, nil
	}

	dbs, err := c.ListDatabases(ctx)
	if err != nil {
		return Database{}, err
	}

	for _, d := range dbs {
		if d.Name == idOrName {
			return d, nil
		}
	}

	return Database{}, &Error{Status: 404, Title: "Not Found", Detail: "no database " + idOrName}
}

// CreateDatabase creates a database and waits until it is active.
func (c *Client) CreateDatabase(ctx context.Context, name string) (Database, error) {
	return c.CreateDatabaseWith(ctx, DatabaseSpec{Name: name})
}

// CreateDatabaseWith is CreateDatabase with settings. If the service accepted the request but the
// database did not become ready, the error comes with a Database that holds its ID and name.
func (c *Client) CreateDatabaseWith(ctx context.Context, spec DatabaseSpec) (Database, error) {
	var op Operation
	if _, err := c.do(ctx, "POST", "/v1/databases", spec, idem(), &op); err != nil {
		return Database{}, err
	}
	accepted := Database{ID: strings.TrimPrefix(op.Resource, "databases/"), Name: spec.Name}

	if err := c.Wait(ctx, op.ID); err != nil {
		return accepted, err
	}

	d, err := c.GetDatabase(ctx, accepted.ID)
	if err != nil {
		return accepted, err
	}

	return d, nil
}

// UpdateDatabase changes a database and waits until the change is applied. It overwrites
// whatever the database's current version is.
func (c *Client) UpdateDatabase(ctx context.Context, id string, patch DatabasePatch) (Database, error) {
	h, err := c.do(ctx, "GET", "/v1/databases/"+id, nil, nil, nil)
	if err != nil {
		return Database{}, err
	}

	var op Operation
	if _, err := c.do(ctx, "PATCH", "/v1/databases/"+id, patch, map[string]string{"If-Match": h.Get("ETag"), "Idempotency-Key": newKey()}, &op); err != nil {
		return Database{}, err
	}

	if err := c.Wait(ctx, op.ID); err != nil {
		return Database{}, err
	}

	return c.GetDatabase(ctx, id)
}

// DeleteDatabase deletes a database and waits until it is gone from the list. Where the service
// keeps deleted databases for a while, UndeleteDatabase brings it back.
func (c *Client) DeleteDatabase(ctx context.Context, id string) error {
	return c.deleteDatabase(ctx, id, "")
}

// DeleteDatabaseNow deletes a database, its data and backups for good.
func (c *Client) DeleteDatabaseNow(ctx context.Context, id string) error {
	return c.deleteDatabase(ctx, id, "?purge=true")
}

// ListDeletedDatabases lists the databases that were deleted and can still be brought back.
func (c *Client) ListDeletedDatabases(ctx context.Context) ([]Database, error) {
	return c.listDatabases(ctx, "&deleted=true")
}

// UndeleteDatabase brings a deleted database back. A name other than "" renames it, for when
// another database has taken its old one.
func (c *Client) UndeleteDatabase(ctx context.Context, id, name string) (Database, error) {
	body := map[string]string{}
	if name != "" {
		body["name"] = name
	}

	var d Database
	_, err := c.do(ctx, "POST", "/v1/databases/"+id+"/undelete", body, nil, &d)

	return d, err
}

// PurgeDatabase removes a deleted database for good and waits until it is done.
func (c *Client) PurgeDatabase(ctx context.Context, id string) error {
	var op Operation
	if _, err := c.do(ctx, "POST", "/v1/databases/"+id+"/purge", nil, idem(), &op); err != nil {
		return err
	}

	return c.Wait(ctx, op.ID)
}

func (c *Client) deleteDatabase(ctx context.Context, id, query string) error {
	h, err := c.do(ctx, "GET", "/v1/databases/"+id, nil, nil, nil)
	if err != nil {
		return err
	}

	var op Operation
	if _, err := c.do(ctx, "DELETE", "/v1/databases/"+id+query, nil, map[string]string{"If-Match": h.Get("ETag"), "Idempotency-Key": newKey()}, &op); err != nil {
		return err
	}

	return c.Wait(ctx, op.ID)
}

// Wake starts a database that is scaled to zero, so that the next query does not wait for it. It
// returns "running" or "starting".
func (c *Client) Wake(ctx context.Context, dbID string) (string, error) {
	var out struct {
		State string `json:"state"`
	}

	if _, err := c.do(ctx, "POST", "/v1/databases/"+dbID+"/wake", nil, nil, &out); err != nil {
		return "", err
	}

	return out.State, nil
}

// WakeAndWait starts a database that is scaled to zero and returns when it serves queries. progress,
// if not nil, is called with the instance's phase each time it is asked.
func (c *Client) WakeAndWait(ctx context.Context, dbID string, progress func(phase string)) error {
	for {
		var out struct {
			State             string `json:"state"`
			Phase             string `json:"phase"`
			RetryAfterSeconds int    `json:"retry_after_seconds"`
		}

		if _, err := c.do(ctx, "POST", "/v1/databases/"+dbID+"/wake", nil, nil, &out); err != nil {
			return err
		}

		if progress != nil {
			progress(out.Phase)
		}

		if out.State == "running" {
			return nil
		}
		wait := time.Duration(max(out.RetryAfterSeconds, 1)) * time.Second

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
	}
}
