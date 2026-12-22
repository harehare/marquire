package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

type Backup struct {
	ID         string `json:"id"`
	DatabaseID string `json:"database_id"`
	Kind       string `json:"kind"`
	State      string `json:"state"`
	Bytes      int64  `json:"bytes"`
	CreateTime string `json:"create_time"`
}

func (c *Client) ListBackups(ctx context.Context, dbID string) ([]Backup, error) {
	var page struct {
		Items []Backup `json:"items"`
	}
	_, err := c.do(ctx, "GET", "/v1/databases/"+dbID+"/backups?page_size=100", nil, nil, &page)

	return page.Items, err
}

// CreateBackup takes a manual backup and waits for it.
func (c *Client) CreateBackup(ctx context.Context, dbID string) error {
	var op Operation
	if _, err := c.do(ctx, "POST", "/v1/databases/"+dbID+"/backups", nil, idem(), &op); err != nil {
		return err
	}

	return c.Wait(ctx, op.ID)
}

// Restore creates a new database from a backup and waits for it. The source is not changed.
func (c *Client) Restore(ctx context.Context, dbID, backupID, newName string) (Database, error) {
	var op Operation

	body := map[string]string{"backup_id": backupID, "name": newName}
	if _, err := c.do(ctx, "POST", "/v1/databases/"+dbID+"/restore", body, idem(), &op); err != nil {
		return Database{}, err
	}

	if err := c.Wait(ctx, op.ID); err != nil {
		return Database{}, err
	}

	return c.GetDatabase(ctx, strings.TrimPrefix(op.Resource, "databases/"))
}

// BackupExport is the state of an exported backup. State is pending, ready or failed.
type BackupExport struct {
	BackupID   string `json:"backup_id"`
	State      string `json:"state"`
	Bytes      int64  `json:"bytes"`
	ExpireTime string `json:"expire_time"`
	Message    string `json:"message"`
}

// ExportBackup asks for a downloadable copy of a backup and waits until it is ready. The copy is
// a gzipped tar of the backup directory (what `mq-db restore --from` reads) and is kept for 24
// hours. It needs db:admin.
func (c *Client) ExportBackup(ctx context.Context, backupID string) (BackupExport, error) {
	var ex BackupExport
	if _, err := c.do(ctx, "POST", "/v1/backups/"+backupID+"/export", nil, nil, &ex); err != nil {
		return ex, err
	}

	for ex.State == "pending" {
		select {
		case <-ctx.Done():
			return ex, ctx.Err()
		case <-time.After(max(c.PollInterval, 20*time.Millisecond)):
		}

		if _, err := c.do(ctx, "GET", "/v1/backups/"+backupID+"/export", nil, nil, &ex); err != nil {
			return ex, err
		}
	}

	if ex.State == "failed" {
		return ex, fmt.Errorf("export failed: %s", ex.Message)
	}

	return ex, nil
}

// DownloadBackup streams a ready export to w and returns the bytes written. Call ExportBackup first.
func (c *Client) DownloadBackup(ctx context.Context, backupID string, w io.Writer) (int64, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", c.BaseURL+"/v1/backups/"+backupID+"/download", nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)

	res, err := c.send(req, true)
	if err != nil {
		return 0, errors.New(strings.ReplaceAll(err.Error(), c.Token, "[redacted]"))
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(res.Body, 1<<16))
		e := &Error{Status: res.StatusCode, Title: http.StatusText(res.StatusCode)}

		var p struct{ Title, Detail string }
		if json.Unmarshal(b, &p) == nil && p.Title != "" {
			e.Title, e.Detail = p.Title, p.Detail
		}

		return 0, e
	}

	return io.Copy(w, res.Body)
}

// DeleteBackup removes a backup.
func (c *Client) DeleteBackup(ctx context.Context, backupID string) error {
	_, err := c.do(ctx, "DELETE", "/v1/backups/"+backupID, nil, nil, nil)

	return err
}

// BackupPolicy is when a database is backed up by itself.
type BackupPolicy struct {
	Enabled         bool  `json:"enabled"`
	IntervalSeconds int64 `json:"interval_seconds"`
	// Retain is how many scheduled backups are kept.
	Retain int `json:"retain"`
}

// GetBackupPolicy reads the policy; a database without one has it disabled.
func (c *Client) GetBackupPolicy(ctx context.Context, dbID string) (BackupPolicy, error) {
	var p BackupPolicy
	_, err := c.do(ctx, "GET", "/v1/databases/"+dbID+"/backup-policy", nil, nil, &p)

	return p, err
}

// SetBackupPolicy replaces the policy.
func (c *Client) SetBackupPolicy(ctx context.Context, dbID string, p BackupPolicy) error {
	_, err := c.do(ctx, "PUT", "/v1/databases/"+dbID+"/backup-policy", p, nil, nil)

	return err
}
