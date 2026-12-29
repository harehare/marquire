package store

import (
	"time"

	"github.com/harehare/marquire/internal/ids"
)

type AlertKind string

const (
	AlertBackupFailed  AlertKind = "backup.failed"
	AlertBackupSkipped AlertKind = "backup.skipped" // a scheduled one was due and there was no room for it
	AlertDatabaseDown  AlertKind = "database.down"
	AlertStorageNear   AlertKind = "storage.near"
	AlertStorageFull   AlertKind = "storage.full"
)

// Topic is what a person can turn the mail about off for.
type Topic string

const (
	TopicUsage     Topic = "usage"
	TopicBackups   Topic = "backups"
	TopicDatabases Topic = "databases"
	TopicDocuments Topic = "documents"
)

var Topics = []Topic{TopicUsage, TopicBackups, TopicDatabases, TopicDocuments}

// Alert is a problem an organization has. There is at most one of a kind for a database.
type Alert struct {
	OrgID      ids.OrgID
	Kind       AlertKind
	DatabaseID ids.DatabaseID // empty when it is about the whole organization
	Detail     string
	// Mailed says the organization was told of it, or need not be.
	Mailed     bool
	OpenedAt   time.Time
	ResolvedAt *time.Time
}
