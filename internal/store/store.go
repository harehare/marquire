// Package store defines the control plane's persistence interface.
// Implementations live in sub-packages; storetest holds the shared contract tests.
package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/plan"
)

var (
	ErrNotFound      = errors.New("not found")
	ErrAlreadyExists = errors.New("already exists")
	// ErrConflict means an optimistic-lock version did not match.
	ErrConflict = errors.New("version conflict")
	// ErrHeld says an instance is held stopped (Instance.Hold) and cannot be set running.
	ErrHeld = errors.New("instance is held")
	// ErrLeaseLost means the worker no longer owns the operation: its lease expired and another worker took it.
	ErrLeaseLost = errors.New("lease lost")
)

type User struct {
	ID              string
	Email           string
	PasswordHash    string
	EmailVerifiedAt *time.Time
	// MFASecret is the sealed TOTP secret. It is set while setup is pending and after enabling.
	MFASecret    string
	MFAEnabledAt *time.Time
	// MFALastStep is the last accepted TOTP time step, to reject replays.
	MFALastStep int64
	CreatedAt   time.Time
	// NoPassword is true for a user who signed up with an identity provider and has not set a
	// password. PasswordHash then holds a hash nobody can match.
	NoPassword bool
	// Suspended is set by a platform administrator: none of the user's tokens work, in any organization.
	Suspended bool
}

// Identity links a user to a person at an identity provider.
type Identity struct {
	Provider  string
	Subject   string
	UserID    string
	Email     string
	CreatedAt time.Time
}

type Org struct {
	ID        ids.OrgID
	Name      string
	Plan      string
	CreatedAt time.Time
	// AllowedCIDRs limits where the organization's tokens may be used from; empty means anywhere.
	// RequireMFA closes the organization to members without multi-factor authentication.
	RequireMFA   bool
	AllowedCIDRs []string
	// RequireSSO closes the organization to sessions that were not made by signing in with its
	// identity provider (see OrgSSO). Owners are not held to it, so a broken provider cannot
	// lock everyone out; API tokens are not sessions and are not held to it either.
	RequireSSO bool
	// Suspended is set by a platform administrator: the organization's data is closed to it, and
	// what is left is looking around and deleting.
	Suspended bool
	// LimitOverrides are limits an operator set for this organization alone, over its plan's.
	LimitOverrides plan.Override
	// MemberAccess is what a member may do with a database on which nobody gave them an access of
	// their own.
	MemberAccess Access
}

type Membership struct {
	OrgID     ids.OrgID
	UserID    string
	Role      Role
	CreatedAt time.Time
}

// OrgMembership is an org together with the caller's role in it.
type OrgMembership struct {
	Org
	Role     Role
	JoinedAt time.Time
}

// TokenHolder is a token, whoever holds it and the organization it acts in.
type TokenHolder struct {
	Token Token
	Role  Role
	// The user's.
	Verified, MFA, UserSuspended bool
	// The organization's.
	AllowedCIDRs                         []string
	RequireMFA, RequireSSO, OrgSuspended bool
	MemberAccess                         Access
	// OwnAccess says that ListDatabaseAccess has something for them.
	OwnAccess bool
}

// Member is a user's membership in an org.
type Member struct {
	UserID    string
	Email     string
	Role      Role
	CreatedAt time.Time
}

type EmailToken struct {
	Hash      string
	UserID    string
	Purpose   string
	ExpiresAt time.Time
	CreatedAt time.Time
}

// Invitation asks an address to join an org. It is pending until accepted, revoked or expired.
type Invitation struct {
	ID        string
	OrgID     ids.OrgID
	Email     string
	Role      Role
	InvitedBy string
	// Hash is the hash of the secret that was mailed.
	Hash       string
	ExpiresAt  time.Time
	CreatedAt  time.Time
	AcceptedAt *time.Time
	RevokedAt  *time.Time
}

// Webhook is an endpoint of an org that receives events.
type Webhook struct {
	ID          string
	OrgID       ids.OrgID
	URL         string
	Description string
	// Events are the event types it receives; "*" means all.
	Events []string
	// Secret is the sealed signing secret.
	Secret    string
	Enabled   bool
	CreatedBy string
	CreatedAt time.Time
}

// Delivery is one event on its way to one webhook.
type Delivery struct {
	ID        string
	WebhookID string
	OrgID     ids.OrgID
	EventID   string
	EventType string
	// Payload is the JSON body that is sent, kept so every retry sends the same bytes.
	Payload string
	// State is pending, succeeded or failed (given up).
	State         DeliveryState
	Attempts      int
	NextAttemptAt time.Time
	LastStatus    int
	LastError     string
	CreatedAt     time.Time
	DeliveredAt   *time.Time
}

// OwnedToken is an API token and the address of the member it belongs to.
type OwnedToken struct {
	Token
	Email string
}

// ExpiringToken is what the warning about a token names.
type ExpiringToken struct {
	ID, Name, Prefix, Email, Org string
	ExpiresAt                    time.Time
}

type Token struct {
	ID     string
	UserID string
	OrgID  ids.OrgID
	Name   string
	Prefix string
	Hash   string
	Scopes []string
	// DatabaseIDs limits the token to these databases; empty means every database of the org.
	DatabaseIDs []ids.DatabaseID
	CreatedAt   time.Time
	ExpiresAt   *time.Time
	RevokedAt   *time.Time
	LastUsedAt  *time.Time
	// Kind is TokenAPI (made by a person for code) or TokenSession (a sign-in).
	Kind string
	// UserAgent and IP describe where a session was created; LastUsedIP where it was last seen.
	UserAgent, IP, LastUsedIP string
	// GrantID is the OAuth grant of a TokenOAuth.
	GrantID string
	// Person marks a session someone signed in to make, or one made from such a session. An API
	// token can make a session too, which is not this.
	Person bool
	// SSO marks a session made by signing in with the organization's own identity provider.
	SSO bool
	// ConfirmedAt is when the person last showed that a session is theirs; nil for never.
	ConfirmedAt *time.Time
	// AllowedCIDRs limits where the token may be used from, on top of the organization's own list;
	// empty means anywhere that list allows.
	AllowedCIDRs []string
}

// OrgSSO is the OpenID Connect identity provider one organization signs in with. The endpoints
// are those the provider's discovery document named when it was registered.
type OrgSSO struct {
	OrgID    ids.OrgID
	Issuer   string
	ClientID string
	// ClientSecret is sealed.
	ClientSecret                                  string
	AuthEndpoint, TokenEndpoint, UserinfoEndpoint string
	CreatedAt, UpdatedAt                          time.Time
}

// Role is what a member may do in an org.
type Role string

const (
	RoleOwner  Role = "owner"
	RoleAdmin  Role = "admin"
	RoleMember Role = "member"
)

// Access is what a member may do with a database. Owners and admins may do anything with every one.
type Access string

const (
	AccessNone  Access = "none"
	AccessRead  Access = "read"
	AccessWrite Access = "write"
)

// DatabaseState is where a database is in its life.
type DatabaseState string

const (
	DatabaseCreating DatabaseState = "creating"
	DatabaseActive   DatabaseState = "active"
	DatabaseDeleting DatabaseState = "deleting"
	DatabaseFailed   DatabaseState = "failed"
)

// OperationState is where a user-visible operation is in its run.
type OperationState string

const (
	OperationPending   OperationState = "pending"
	OperationRunning   OperationState = "running"
	OperationSucceeded OperationState = "succeeded"
	OperationFailed    OperationState = "failed"
	OperationCancelled OperationState = "cancelled"
)

// OperationType is what an operation does; each has a plan in package jobs.
type OperationType string

const (
	OpCreateDatabase  OperationType = "create_database"
	OpUpdateDatabase  OperationType = "update_database"
	OpDeleteDatabase  OperationType = "delete_database"
	OpRestoreDatabase OperationType = "restore_database"
	OpBranchDatabase  OperationType = "branch_database"
	OpCompactDatabase OperationType = "compact_database"
	// OpDetachDatabase makes a copy-on-write branch a database of its own that does not expire.
	OpDetachDatabase OperationType = "detach_database"
	// OpMergeBranch publishes a copy-on-write branch's changes on the database it was cut from.
	OpMergeBranch OperationType = "merge_branch"
	// OpResetBranch discards a copy-on-write branch's changes: back to its source as it is, or as it was at the fork.
	OpResetBranch OperationType = "reset_branch"
	// OpResetBranchToFork is OpResetBranch to the commit the branch was cut from.
	OpResetBranchToFork OperationType = "reset_branch_to_fork"
	// OpRevertMerge undoes the newest merge of a branch on its source.
	OpRevertMerge  OperationType = "revert_merge"
	OpCreateBackup OperationType = "create_backup"
	OpDeleteBackup OperationType = "delete_backup"
)

// SagaPhase is whether an operation is running its steps or undoing them.
type SagaPhase string

const (
	SagaForward    SagaPhase = "forward"
	SagaCompensate SagaPhase = "compensate"
)

// BackupKind says who asked for a backup.
type BackupKind string

const (
	BackupManual    BackupKind = "manual"
	BackupScheduled BackupKind = "scheduled"
	// BackupBranch is the copy a branch is made from. It is removed when the branch is ready.
	BackupBranch BackupKind = "branch"
	// BackupCompact is the base backup a compaction takes on the store's new log. It is kept like a manual one.
	BackupCompact BackupKind = "compact"
)

// BackupState is where a backup is in its life.
type BackupState string

const (
	BackupPending   BackupState = "pending"
	BackupAvailable BackupState = "available"
	BackupFailed    BackupState = "failed"
)

// RunState is what the control plane wants an instance to be doing.
type RunState string

const (
	RunRunning RunState = "running"
	RunStopped RunState = "stopped"
	RunAbsent  RunState = "absent"
)

// InstancePhase is what an agent reports an instance is doing.
type InstancePhase string

const (
	PhaseStarting InstancePhase = "starting"
	PhaseRunning  InstancePhase = "running"
	PhaseStopped  InstancePhase = "stopped"
	PhaseFailed   InstancePhase = "failed"
	PhaseAbsent   InstancePhase = "absent"
)

// InstanceOpKind is a thing an agent is asked to do on its host.
type InstanceOpKind string

const (
	InstanceBackup       InstanceOpKind = "backup"
	InstanceRestore      InstanceOpKind = "restore"
	InstanceDeleteBackup InstanceOpKind = "delete_backup"
	InstanceExport       InstanceOpKind = "export"
	// InstanceCompact runs mq-db vacuum on a stopped instance (BackupID names the compaction, not a backup).
	InstanceCompact InstanceOpKind = "compact"
	// InstanceMeasure vacuums a copy of a stopped instance's store and reports (Bytes) what that reclaimed.
	InstanceMeasure InstanceOpKind = "measure"
	// InstanceBranch makes the instance a copy-on-write branch of SourceDatabaseID, on this host.
	InstanceBranch InstanceOpKind = "branch"
	// InstanceDetach makes a copy-on-write branch standalone: its store is rewritten with every page
	// of its own, and given a write-ahead log.
	InstanceDetach InstanceOpKind = "detach"
	// InstanceMerge publishes the branch DatabaseID on its base SourceDatabaseID (mq-db branch
	// merge). Both are stopped. BackupID names the operation, not a backup.
	InstanceMerge InstanceOpKind = "merge"
	// InstanceReset discards the branch's commits: back to its base's newest commit. The base may be running.
	InstanceReset InstanceOpKind = "reset"
	// InstanceResetFork is InstanceReset to the commit the branch was cut from.
	InstanceResetFork InstanceOpKind = "reset_fork"
	// InstanceRevert undoes the newest merge of the branch on its base, with both held stopped.
	InstanceRevert InstanceOpKind = "revert_merge"
)

// InstanceOpState is where an agent's task stands; rejected means it cannot succeed.
type InstanceOpState string

const (
	InstanceOpPending   InstanceOpState = "pending"
	InstanceOpSucceeded InstanceOpState = "succeeded"
	InstanceOpFailed    InstanceOpState = "failed"
	InstanceOpRejected  InstanceOpState = "rejected"
)

// DeliveryState is where a webhook delivery stands; failed means it was given up.
type DeliveryState string

const (
	DeliveryPending   DeliveryState = "pending"
	DeliverySucceeded DeliveryState = "succeeded"
	DeliveryFailed    DeliveryState = "failed"
)

// Token kinds.
const (
	TokenAPI     = "api"
	TokenSession = "session"
)

type DatabaseConfig struct {
	TimeoutS     *int  `json:"timeout_s,omitempty"`
	RateLimitRPS *int  `json:"rate_limit_rps,omitempty"`
	AccessLog    *bool `json:"access_log,omitempty"`
	// Replicated keeps a copy off the database's host up to date.
	Replicated *bool `json:"replicated,omitempty"`
	// IdleAfterS is how many seconds without a query scale the database to zero. nil is the
	// service's default; 0 is never (the database stays running, which a plan limits).
	IdleAfterS *int `json:"idle_after_s,omitempty"`
	// Protected refuses every write through the gateway (documents, imports, and SQL that changes
	// anything), whoever asks: the database changes by merging a branch, or after protection is
	// turned off. It also cannot be deleted. A branch or a restore made from it is not protected.
	Protected *bool `json:"protected,omitempty"`
	// RequireReview takes a branch's changes only once another member has approved them, and,
	// like Protected, refuses every direct write. ReviewByAdmins leaves approving to owners and
	// admins.
	RequireReview  *bool `json:"require_review,omitempty"`
	ReviewByAdmins *bool `json:"review_by_admins,omitempty"`
	// SearchLog keeps what is searched for in the database, for GetSearches. Off unless turned on:
	// it is the one place where something a caller typed is kept.
	SearchLog *bool `json:"search_log,omitempty"`
	// SemanticSearch sends the documents to the embeddings API of the service and ranks by meaning too.
	SemanticSearch *bool `json:"semantic_search,omitempty"`
	// DocumentHistory keeps earlier versions of the documents, in the database itself.
	DocumentHistory *bool `json:"document_history,omitempty"`
}

// IsProtected says whether the database refuses direct writes: one that takes changes only after
// review does too.
func (c DatabaseConfig) IsProtected() bool { return c.ProtectionOn() || c.ReviewRequired() }

// ProtectionOn says whether protection itself is turned on.
func (c DatabaseConfig) ProtectionOn() bool { return c.Protected != nil && *c.Protected }

// ReviewRequired says whether a branch needs an approval to be merged into the database.
func (c DatabaseConfig) ReviewRequired() bool { return c.RequireReview != nil && *c.RequireReview }

// AdminsReview says whether only owners and admins may approve.
func (c DatabaseConfig) AdminsReview() bool { return c.ReviewByAdmins != nil && *c.ReviewByAdmins }

// LogsSearches says whether what is searched for is kept.
func (c DatabaseConfig) LogsSearches() bool { return c.SearchLog != nil && *c.SearchLog }

// KeepsHistory says whether earlier versions of the documents are kept.
func (c DatabaseConfig) KeepsHistory() bool { return c.DocumentHistory != nil && *c.DocumentHistory }

// Semantic says whether searches also go by meaning.
func (c DatabaseConfig) Semantic() bool { return c.SemanticSearch != nil && *c.SemanticSearch }

// IdleAfterColumn is how a config's idle time is kept beside it for queries: 0 for the default,
// -1 for never, otherwise the seconds.
func (c DatabaseConfig) IdleAfterColumn() int64 {
	switch {
	case c.IdleAfterS == nil:
		return 0
	case *c.IdleAfterS == 0:
		return -1
	}

	return int64(*c.IdleAfterS)
}

// AlwaysOn says whether the database is kept running.
func (c DatabaseConfig) AlwaysOn() bool { return c.IdleAfterS != nil && *c.IdleAfterS == 0 }

type Database struct {
	ID          ids.DatabaseID
	OrgID       ids.OrgID
	Name        string
	MqdbVersion string
	State       DatabaseState
	Config      DatabaseConfig
	// Version is the ETag of the desired spec; it changes only when a user changes the spec.
	Version    int64
	Generation int64
	// ObservedGeneration is the generation the data plane has applied. Generation > Observed is drift.
	ObservedGeneration int64
	// RestoredFromDatabase and RestoredFromBackup name the backup this database was restored from.
	RestoredFromDatabase ids.DatabaseID
	RestoredFromBackup   string
	// RestoredToTime is the point in time asked for (RFC 3339, UTC); empty means the latest.
	RestoredToTime string
	// BranchedFrom is the database this one is a branch of; empty if it is not a branch. A branch
	// is deleted at ExpiresAt, and does not count against the plan's number of databases.
	BranchedFrom ids.DatabaseID
	ExpiresAt    *time.Time
	CreatedAt    time.Time
	UpdatedAt    time.Time
	DeletedAt    *time.Time
	// PurgeAt is set by a delete that keeps the data for a while: until then the database, once
	// DeletedAt is set, can be brought back.
	PurgeAt *time.Time
}

type Operation struct {
	ID       string
	OrgID    ids.OrgID
	Type     OperationType
	Target   string
	Resource string
	State    OperationState
	Step     string
	Progress float64
	Attempt  int
	// Traceparent is the W3C trace context of the request that created the operation.
	Traceparent string
	// Error is the last error: it explains a retry while pending and the failure once failed.
	Error json.RawMessage
	// Phase is "forward" while running the steps and "compensate" while undoing them.
	Phase SagaPhase
	// StepIndex is the next step to run (forward) or the next step to undo (compensate; -1 = done).
	StepIndex int
	// NextRunAt is the earliest time a pending operation may be claimed (retry backoff).
	NextRunAt      time.Time
	LeaseOwner     string
	LeaseExpiresAt *time.Time
	// LeaseEpoch increases on every claim and fences writes from a worker that lost its lease.
	LeaseEpoch int64
	CreatedAt  time.Time
	UpdatedAt  time.Time
	FinishedAt *time.Time
}

type Backup struct {
	ID         string
	OrgID      ids.OrgID
	DatabaseID ids.DatabaseID
	Kind       BackupKind
	State      BackupState
	Bytes      int64
	CreatedAt  time.Time
}

// BackupPolicy says how often a database is backed up on a schedule and how many scheduled
// backups to keep. Manual backups are never removed by it.
type BackupPolicy struct {
	DatabaseID      ids.DatabaseID
	OrgID           ids.OrgID
	Enabled         bool
	IntervalSeconds int64
	Retain          int
	UpdatedAt       time.Time
}

// MaintenanceWindow is an organization's weekly slot for scheduled work (see package maint).
type MaintenanceWindow struct {
	OrgID           ids.OrgID
	Days            int
	StartMinute     int
	DurationMinutes int
	// AutoCompact lets scheduled maintenance compact the organization's databases in the window.
	AutoCompact bool
	UpdatedAt   time.Time
}

// UsageRow is one day of one database's metered use. Day is "YYYY-MM-DD" in UTC.
type UsageRow struct {
	OrgID           ids.OrgID
	DatabaseID      ids.DatabaseID
	Day             string
	Queries, Errors int64
	BytesOut        int64
	RunningSeconds  int64
	// ColdStarts counts the queries that waited for a stopped database to start.
	ColdStarts int64
}

// InsightRow is what one database was asked in one shape on one day. Shape is the statement with
// its literals removed (see package insights); ShapeID names it.
type InsightRow struct {
	OrgID      ids.OrgID
	DatabaseID ids.DatabaseID
	Day        string
	ShapeID    string
	Shape      string
	Queries    int64
	Errors     int64
	// TotalMS is the time all of them took together, MaxMS the longest one.
	TotalMS, MaxMS int64
	BytesOut       int64
}

// SearchRow is one search (its words, folded to lower case) in one database on one day. Empty is
// how many of the searches found nothing.
type SearchRow struct {
	OrgID           ids.OrgID
	DatabaseID      ids.DatabaseID
	Day             string
	Words           string
	Searches, Empty int64
}

// MaxSearchesPerDay is how many different searches a database keeps for a day. Later ones are not kept.
const MaxSearchesPerDay = 500

// MaxShapesPerDay is how many different shapes a database keeps for a day. The rest are counted
// under one, OtherShape.
const (
	MaxShapesPerDay = 200
	OtherShape      = "other"
)

// InsightSort says what ListInsights orders by, largest first.
type InsightSort string

const (
	InsightByTotalTime InsightSort = "total_time"
	InsightByCount     InsightSort = "count"
	InsightByMaxTime   InsightSort = "max_time"
	InsightByErrors    InsightSort = "errors"
	InsightByBytes     InsightSort = "bytes_out"
)

// OrgQueries is an organization's plan and its query count over a range of days.
type OrgQueries struct {
	OrgID     ids.OrgID
	Plan      string
	Overrides plan.Override
	Queries   int64
}

// Overview counts what the service holds, for operators. It contains no tenant content.
type Overview struct {
	Users, Orgs      int64
	Databases        map[string]int64 // by state
	Operations       map[string]int64 // by state
	RunningInstances int64
	DeliveriesDue    int64 // webhook deliveries waiting to be sent
	DeliveriesFailed int64 // given up
}

// Health is what a status page needs, read in one pass.
type Health struct {
	// OldestDueOperation is when the longest-waiting claimable operation became due; nil if none waits.
	OldestDueOperation *time.Time
	// RunningInstances wanted running and claimed by an agent; StaleInstances of those have not
	// been reported on by their agent since the cutoff.
	RunningInstances, StaleInstances int64
	// OldestDueDelivery is the oldest webhook delivery that is overdue; nil if none.
	OldestDueDelivery *time.Time
}

// Instance is the mq-db process behind one database: what the control plane wants, what the
// agent last reported, and when the gateway last served a request.
type Instance struct {
	DatabaseID  ids.DatabaseID
	OrgID       ids.OrgID
	MqdbVersion string
	Config      DatabaseConfig
	Generation  int64
	// DataKey is the API key the gateway presents to the instance, sealed at rest.
	DataKey string
	// NextDataKey and PrevDataKey are sealed keys the instance also accepts: the one a rotation
	// is moving to, and the one it moved from. KeyEpoch counts changes to the set of accepted
	// keys; ObservedKeyEpoch is the last epoch the agent has applied. RevokeOld drops the
	// previous key as soon as the rotation completes instead of after the grace period.
	NextDataKey, PrevDataKey string
	RevokeOld                bool
	KeyEpoch                 int64
	ObservedKeyEpoch         int64
	KeysRotatedAt            *time.Time
	// StoreBytes, Documents and MeasuredAt are the size the agent last measured; nil before the first time.
	StoreBytes, Documents *int64
	MeasuredAt            *time.Time
	// Run is the desired state: "running", "stopped" (scaled to zero) or "absent" (delete it).
	Run     RunState
	AgentID string

	ObservedGeneration int64
	// Phase is what the agent reports: starting, running, stopped, failed or absent.
	Phase      InstancePhase
	Addr       string
	Message    string
	ReportedAt *time.Time

	// Traceparent is the trace context of the job that last wrote the spec.
	Traceparent   string
	LastRequestAt *time.Time
	CreatedAt     time.Time
	UpdatedAt     time.Time
	// ReplicatedAt is up to when a replicated database's data is off its host; nil if never.
	ReplicatedAt *time.Time
	// Epoch counts takeovers; ReplicaEpoch is the epoch whose replica was last copied.
	Epoch, ReplicaEpoch int64
	// MoveTo is the agent the database is being moved to; empty when it is not moving.
	MoveTo string
	// Hold, when set, is why the instance must stay stopped ("compact"): nothing wakes it.
	Hold string
	// DeadBytes is what a trial vacuum of a copy of the store reclaimed, measured at DeadMeasuredAt;
	// nil when it has not been measured (or since a compaction).
	DeadBytes      *int64
	DeadMeasuredAt *time.Time
	// CowOf is the database whose store this one reads shared pages from (a copy-on-write branch).
	// Such an instance has no write-ahead log, cannot be backed up or compacted, and lives on the
	// host of the database it names.
	CowOf ids.DatabaseID
}

// Measure is the size of a database's store. MemoryBytes and CPUMicros are what its process uses,
// when the agent could read them (nil when it could not): the memory held now, and the CPU time used
// since the process started, which only grows and starts again at zero with a new process.
type Measure struct {
	StoreBytes, Documents  int64
	MemoryBytes, CPUMicros *int64
}

// MetricSample is one reading of a running database, kept for MetricsRetention.
type MetricSample struct {
	Time                   time.Time
	StoreBytes, Documents  int64
	MemoryBytes, CPUMicros *int64
}

// MetricsRetention is how long readings are kept.
const MetricsRetention = 7 * 24 * time.Hour

// InstanceReport is an agent's observation of one instance.
type InstanceReport struct {
	// Measure, when set, is a fresh size reading; a report without one leaves the last reading alone.
	Measure *Measure
	// Epoch must be the instance's: a report from before a takeover is refused.
	Epoch int64
	// ReplicatedAt, when set, is up to when the data is off the host.
	ReplicatedAt       *time.Time
	ObservedGeneration int64
	ObservedKeyEpoch   int64
	Phase              InstancePhase
	Addr               string
	Message            string
}

// InstanceOp is one thing an agent is asked to do on its host. Kind is "backup" (of DatabaseID),
// "restore" (into DatabaseID, from backup BackupID of SourceDatabaseID) or "delete_backup" or "export" (upload backup BackupID of DatabaseID to the control plane).
// State is pending, succeeded, failed (try again) or rejected (it cannot succeed).
type InstanceOp struct {
	ID               string
	Kind             InstanceOpKind
	AgentID          string
	DatabaseID       ids.DatabaseID
	SourceDatabaseID ids.DatabaseID
	BackupID         string
	// ToTime is for a restore: the point in time to restore to (RFC 3339, UTC); empty means the latest.
	ToTime      string
	MqdbVersion string
	State       InstanceOpState
	Bytes       int64
	Message     string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// Checkpoint is the progress a worker saves after each step.
type Checkpoint struct {
	Phase     SagaPhase
	StepIndex int
	Step      string
	Progress  float64
	At        time.Time
	// Error, if set, replaces the stored last error (the reason compensation began).
	Error json.RawMessage
}

// Cursor is a keyset position in (created_at, id) order.
type Cursor struct {
	CreatedAt time.Time
	ID        string
}

// Page asks for up to Size items after After (nil = from the start).
type Page struct {
	Size  int
	After *Cursor
}

// Idempotency is a saved response for an Idempotency-Key.
type Idempotency struct {
	OrgID       ids.OrgID
	Key         string
	RequestHash string
	Response    []byte
	CreatedAt   time.Time
}

// ResealStats counts the sealed values ResealSecrets looked at and rewrote.
type ResealStats struct{ Seen, Rewritten int }

// Store is the control plane's persistence. Every org resource method takes the org id and
// matches on it, so one tenant can never read or change another's rows.
type Store interface {
	// Tx runs fn atomically. The Store passed to fn must be used for all work inside it.
	Tx(ctx context.Context, fn func(Store) error) error
	Close() error
	OAuthStore

	CreateUser(ctx context.Context, u User) error
	GetUser(ctx context.Context, id string) (User, error)
	GetUserByEmail(ctx context.Context, email string) (User, error)
	// SetUserSuspended suspends a user, or lifts the suspension.
	SetUserSuspended(ctx context.Context, userID string, suspended bool) error
	MarkEmailVerified(ctx context.Context, userID string, at time.Time) error
	// SetPassword replaces the password hash, and clears NoPassword.
	SetPassword(ctx context.Context, userID, hash string) error

	// DisablePassword replaces the password hash with one nobody can match and sets NoPassword.
	DisablePassword(ctx context.Context, userID, hash string) error

	// CreateIdentity links an identity to a user; ErrAlreadyExists if that provider account is
	// linked to anyone, or the user already has an identity at that provider.
	CreateIdentity(ctx context.Context, i Identity) error
	// GetIdentity finds who a provider account is linked to; ErrNotFound if nobody.
	GetIdentity(ctx context.Context, provider, subject string) (Identity, error)
	ListIdentities(ctx context.Context, userID string) ([]Identity, error)
	// DeleteIdentity unlinks the user's identity at provider; ErrNotFound if there is none.
	DeleteIdentity(ctx context.Context, userID, provider string) error

	// SetMFASecret stores a pending secret; ErrConflict if MFA is already enabled.
	SetMFASecret(ctx context.Context, userID, sealed string) error
	// EnableMFA turns MFA on and replaces the recovery codes (stored as hashes).
	EnableMFA(ctx context.Context, userID string, at time.Time, recoveryHashes []string) error
	DisableMFA(ctx context.Context, userID string) error
	ReplaceRecoveryCodes(ctx context.Context, userID string, hashes []string) error
	// AdvanceMFAStep records step if it is newer than the last accepted one.
	AdvanceMFAStep(ctx context.Context, userID string, step int64) (bool, error)
	// UseRecoveryCode consumes an unused code and reports whether it existed.
	UseRecoveryCode(ctx context.Context, userID, hash string, at time.Time) (bool, error)

	PutEmailToken(ctx context.Context, t EmailToken) error
	// ConsumeEmailToken marks a valid, unused token used and returns its user id.
	ConsumeEmailToken(ctx context.Context, hash, purpose string, now time.Time) (string, error)

	CreateOrg(ctx context.Context, o Org) error
	GetOrg(ctx context.Context, id ids.OrgID) (Org, error)
	// RenameOrg changes the name; ErrAlreadyExists if another organization has it.
	RenameOrg(ctx context.Context, orgID ids.OrgID, name string) error
	// SetOrgAllowedCIDRs replaces the organization's IP allowlist; empty removes it.
	// LockUser holds the user's row until the transaction ends.
	LockUser(ctx context.Context, id string) error
	CountOwnedOrgs(ctx context.Context, userID, plan string) (int, error)
	SetOrgRequireMFA(ctx context.Context, orgID ids.OrgID, require bool) error
	// SetOrgRequireSSO turns the requirement that sessions come from the organization's identity
	// provider on or off.
	SetOrgRequireSSO(ctx context.Context, orgID ids.OrgID, require bool) error
	// PutOrgSSO sets the organization's identity provider, replacing any.
	PutOrgSSO(ctx context.Context, s OrgSSO) error
	// GetOrgSSO returns it; ErrNotFound if the organization has none.
	GetOrgSSO(ctx context.Context, orgID ids.OrgID) (OrgSSO, error)
	// DeleteOrgSSO removes the provider, the requirement, and every identity linked through it.
	DeleteOrgSSO(ctx context.Context, orgID ids.OrgID) error
	// SessionAddresses lists where the user's sessions, ended ones too, were started and last used.
	SessionAddresses(ctx context.Context, userID string) ([]string, error)
	SetOrgAllowedCIDRs(ctx context.Context, orgID ids.OrgID, cidrs []string) error
	SetOrgMemberAccess(ctx context.Context, orgID ids.OrgID, a Access) error

	// ListDatabaseAccess returns the access a member was given on databases, and on the branches of
	// those, which follow them. The organization's MemberAccess goes for the rest.
	ListDatabaseAccess(ctx context.Context, orgID ids.OrgID, userID string) (map[ids.DatabaseID]Access, error)
	// ListAccessTo returns the access members were given on one database, by user. For a branch it is
	// that on the database it was made from.
	ListAccessTo(ctx context.Context, orgID ids.OrgID, id ids.DatabaseID) (map[string]Access, error)
	// PutDatabaseAccess gives a member an access of their own on a database that is not a branch.
	PutDatabaseAccess(ctx context.Context, orgID ids.OrgID, id ids.DatabaseID, userID string, a Access, at time.Time) error
	// DeleteDatabaseAccess takes it back, which leaves MemberAccess; ErrNotFound if there is none.
	DeleteDatabaseAccess(ctx context.Context, orgID ids.OrgID, id ids.DatabaseID, userID string) error
	// CopyDatabaseAccess gives members on a database made from another what they have on that one.
	CopyDatabaseAccess(ctx context.Context, orgID ids.OrgID, from, to ids.DatabaseID, at time.Time) error
	// LockOrg serializes quota checks for one org until the transaction ends.
	LockOrg(ctx context.Context, id ids.OrgID) error
	ListOrgsForUser(ctx context.Context, userID string, p Page) ([]OrgMembership, *Cursor, error)
	CreateMembership(ctx context.Context, m Membership) error
	GetMembership(ctx context.Context, orgID ids.OrgID, userID string) (Membership, error)
	ListMembers(ctx context.Context, orgID ids.OrgID, p Page) ([]Member, *Cursor, error)
	// SetMemberRole changes the role of a member; ErrNotFound if they are not one.
	SetMemberRole(ctx context.Context, orgID ids.OrgID, userID string, role Role) error
	DeleteMembership(ctx context.Context, orgID ids.OrgID, userID string) error
	CountOwners(ctx context.Context, orgID ids.OrgID) (int, error)

	// CreateInvitation stores a pending invitation; ErrAlreadyExists if the address already has one for the org.
	CreateInvitation(ctx context.Context, inv Invitation) error
	// ListInvitations returns the org's pending invitations: not accepted, not revoked, not expired at now.
	ListInvitations(ctx context.Context, orgID ids.OrgID, now time.Time, p Page) ([]Invitation, *Cursor, error)
	// RevokeInvitation revokes a pending invitation; ErrNotFound if there is none.
	RevokeInvitation(ctx context.Context, orgID ids.OrgID, id string, at time.Time) error
	// RevokePendingInvitations revokes any pending invitation of the address, and reports how many.
	RevokePendingInvitations(ctx context.Context, orgID ids.OrgID, email string, at time.Time) (int, error)
	// GetPendingInvitation returns the invitation without using it; ErrNotFound as ConsumeInvitation.
	GetPendingInvitation(ctx context.Context, hash string, now time.Time) (Invitation, error)
	// ConsumeInvitation marks a pending invitation accepted and returns it; ErrNotFound if the secret is unknown, used, revoked or expired.
	ConsumeInvitation(ctx context.Context, hash string, now time.Time) (Invitation, error)
	CountMembers(ctx context.Context, orgID ids.OrgID) (int, error)

	CreateWebhook(ctx context.Context, w Webhook) error
	GetWebhook(ctx context.Context, orgID ids.OrgID, id string) (Webhook, error)
	ListWebhooks(ctx context.Context, orgID ids.OrgID, p Page) ([]Webhook, *Cursor, error)
	// ListEnabledWebhooks returns every enabled webhook of the org, for fan-out of one event.
	ListEnabledWebhooks(ctx context.Context, orgID ids.OrgID) ([]Webhook, error)
	// UpdateWebhook replaces URL, Description, Events and Enabled.
	UpdateWebhook(ctx context.Context, w Webhook) error
	// DeleteWebhook removes the webhook and its deliveries.
	DeleteWebhook(ctx context.Context, orgID ids.OrgID, id string) error
	CountWebhooks(ctx context.Context, orgID ids.OrgID) (int, error)

	CreateDelivery(ctx context.Context, d Delivery) error
	// ListDeliveries returns a webhook's deliveries, newest first. The cursor's ID is the delivery id.
	ListDeliveries(ctx context.Context, orgID ids.OrgID, webhookID string, p Page) ([]Delivery, *Cursor, error)
	// ClaimDeliveries takes up to limit pending deliveries that are due and pushes their next
	// attempt to now+lease, so no other worker takes them while this one is sending.
	ClaimDeliveries(ctx context.Context, now time.Time, lease time.Duration, limit int) ([]Delivery, error)
	// FinishDelivery records the result of an attempt.
	FinishDelivery(ctx context.Context, d Delivery) error
	// DeleteOldDeliveries removes finished deliveries created before t, and reports how many.
	DeleteOldDeliveries(ctx context.Context, before time.Time) (int, error)

	// ResealSecrets passes every sealed value (MFA secrets, webhook secrets and instance keys)
	// to fn in one transaction and stores what it returns when that differs. An error from fn
	// aborts the whole run, so a value that cannot be opened is reported, not skipped.
	ResealSecrets(ctx context.Context, fn func(sealed string) (string, error)) (ResealStats, error)

	CreateToken(ctx context.Context, t Token) error
	GetTokenByPrefix(ctx context.Context, prefix string) (Token, error)
	// GetTokenHolder is the token with what its use depends on, read together because every
	// request asks. ErrNotFound if the token, its user or the user's membership is gone.
	GetTokenHolder(ctx context.Context, prefix string) (TokenHolder, error)
	ListTokens(ctx context.Context, orgID ids.OrgID, userID string, p Page) ([]Token, *Cursor, error)
	RevokeToken(ctx context.Context, orgID ids.OrgID, userID, id string, at time.Time) error
	// GetAPIToken returns an API token of the organization that is not revoked, whoever's it is.
	GetAPIToken(ctx context.Context, orgID ids.OrgID, id string) (Token, error)
	// ListOrgTokens is every member's API tokens that are not revoked, with their owners' addresses.
	ListOrgTokens(ctx context.Context, orgID ids.OrgID, p Page) ([]OwnedToken, *Cursor, error)
	// ListExpiringTokens is the API tokens that expire after now and by until, were made to last
	// longer than until-now, and whose owner, still a member, has not been told. Suspended users and
	// organizations are left out.
	ListExpiringTokens(ctx context.Context, now, until time.Time, limit int) ([]ExpiringToken, error)
	// MarkTokenExpiryWarned claims the one warning of a token: false if it was claimed already.
	MarkTokenExpiryWarned(ctx context.Context, id string, at time.Time) (bool, error)
	// PutReview opens a request for the branch, replacing any there was.
	PutReview(ctx context.Context, r Review) error
	GetReview(ctx context.Context, orgID ids.OrgID, branchID ids.DatabaseID) (Review, error)
	ListReviews(ctx context.Context, orgID ids.OrgID) ([]Review, error)
	DeleteReview(ctx context.Context, orgID ids.OrgID, branchID ids.DatabaseID) error
	// ApproveReview approves the revision the reviewer saw: ErrNotFound if written to since, or
	// if a write heard of within ReviewWriteLapse is in progress.
	ApproveReview(ctx context.Context, branchID ids.DatabaseID, userID string, revision int64, now time.Time) error
	// UseReview spends the approval on the merge made by opID.
	UseReview(ctx context.Context, branchID ids.DatabaseID, opID string) error
	// WriteReviewed notes a write to the branch, if it has a request: writing is +1 as one
	// begins, -1 as it ends, 0 for one made at once or still going.
	WriteReviewed(ctx context.Context, branchID ids.DatabaseID, writing int, now time.Time) error
	// AddBranchWriter notes that the user has changed the branch; ListBranchWriters is who has.
	AddBranchWriter(ctx context.Context, branchID ids.DatabaseID, userID string) error
	ListBranchWriters(ctx context.Context, branchID ids.DatabaseID) ([]User, error)
	CreateSavedQuery(ctx context.Context, q SavedQuery) error
	// GetSavedQuery returns it whoever may see it: ask VisibleTo.
	GetSavedQuery(ctx context.Context, dbID ids.DatabaseID, id string) (SavedQuery, error)
	// ListSavedQueries lists the user's own and the shared ones, by name.
	ListSavedQueries(ctx context.Context, dbID ids.DatabaseID, userID string) ([]SavedQuery, error)
	// UpdateSavedQuery also drops the check that runs the query, if it is not shared any more.
	UpdateSavedQuery(ctx context.Context, q SavedQuery) error
	// DeleteSavedQuery deletes the check that runs it, too.
	DeleteSavedQuery(ctx context.Context, id string) error
	// PutCheck adds a check, or changes when it runs.
	PutCheck(ctx context.Context, c Check) error
	GetCheck(ctx context.Context, dbID ids.DatabaseID, id string) (Check, error)
	ListChecks(ctx context.Context, dbID ids.DatabaseID) ([]Check, error)
	DeleteCheck(ctx context.Context, dbID ids.DatabaseID, id string) error
	// ListDueChecks lists checks to run by now, of active databases of organizations not suspended.
	ListDueChecks(ctx context.Context, now time.Time, limit int) ([]Check, error)
	// ClaimCheck moves the next run of a check, unless someone else has moved it since it was read.
	ClaimCheck(ctx context.Context, c Check, next time.Time) (bool, error)
	SetCheckResult(ctx context.Context, dbID ids.DatabaseID, id string, r CheckResult) error
	CreateCITrust(ctx context.Context, t CITrust) error
	// GetCITrust returns it whatever its organization.
	GetCITrust(ctx context.Context, id string) (CITrust, error)
	ListCITrusts(ctx context.Context, orgID ids.OrgID) ([]CITrust, error)
	// DeleteCITrust removes it and revokes the tokens issued under it.
	DeleteCITrust(ctx context.Context, orgID ids.OrgID, id string, at time.Time) error
	// UseCITrust notes a use and pins the repository's ID: ErrNotFound if pinned to another.
	UseCITrust(ctx context.Context, id, repositoryID string, at time.Time) error
	// RevokeUserTokens also removes the CI trusts the user made. It revokes every live token of the user in every org except exceptID (may be
	// empty), and reports how many. It ends all of the user's OAuth grants too.
	RevokeUserTokens(ctx context.Context, userID, exceptID string, at time.Time) (int, error)
	// TouchToken records that the token was used at at, from ip.
	TouchToken(ctx context.Context, id string, at time.Time, ip string) error
	// ListSessions returns the user's live sessions (kind session, not revoked, not expired) in
	// every organization, newest first.
	ListSessions(ctx context.Context, userID string, now time.Time) ([]Token, error)
	// RevokeSession revokes one of the user's sessions; ErrNotFound if it is not theirs, not a session, or already revoked.
	// ConfirmSession notes that the person behind a session has just shown that it is them.
	ConfirmSession(ctx context.Context, id string, at time.Time) error
	RevokeSession(ctx context.Context, userID, id string, at time.Time) error
	// RevokeUserSessions revokes every live session of the user except exceptID, and reports how many. API tokens stay.
	RevokeUserSessions(ctx context.Context, userID, exceptID string, at time.Time) (int, error)
	// SetTokenHash replaces a token's stored hash, when its pepper has been rotated.
	SetTokenHash(ctx context.Context, id, hash string) error
	CountTokens(ctx context.Context, orgID ids.OrgID) (int, error)

	CreateDatabase(ctx context.Context, d Database) error
	GetDatabase(ctx context.Context, orgID ids.OrgID, id ids.DatabaseID) (Database, error)
	ListDatabases(ctx context.Context, orgID ids.OrgID, p Page) ([]Database, *Cursor, error)
	// UpdateDatabase writes d only if the stored version equals d.Version-1; otherwise ErrConflict.
	// A name that is taken yields ErrAlreadyExists.
	UpdateDatabase(ctx context.Context, d Database) error
	// GetDeletedDatabase, ListDeletedDatabases and CountDeletedDatabases are of the databases
	// that were deleted and can still be brought back; every other method leaves them out.
	GetDeletedDatabase(ctx context.Context, orgID ids.OrgID, id ids.DatabaseID) (Database, error)
	ListDeletedDatabases(ctx context.Context, orgID ids.OrgID, p Page) ([]Database, *Cursor, error)
	CountDeletedDatabases(ctx context.Context, orgID ids.OrgID) (int, error)
	// ListPurgeDue lists the deleted databases whose time to be removed has come.
	ListPurgeDue(ctx context.Context, now time.Time, limit int) ([]Database, error)
	// CountDatabases counts databases other than branches.
	CountDatabases(ctx context.Context, orgID ids.OrgID) (int, error)
	// CountBranches counts the organization's branches.
	CountBranches(ctx context.Context, orgID ids.OrgID) (int, error)
	// ListDatabasesNotAtVersion returns active databases, other than branches, that run an mq-db
	// version other than the one given, those changed longest ago first.
	ListDatabasesNotAtVersion(ctx context.Context, version string, limit int) ([]Database, error)
	// ListBranchIDs returns the ids of the databases of the org that were branched from any of
	// sources, those being deleted among them.
	ListBranchIDs(ctx context.Context, orgID ids.OrgID, sources []ids.DatabaseID) ([]ids.DatabaseID, error)
	// ListExpiredBranches returns branches whose time is up and that are not yet being deleted.
	ListExpiredBranches(ctx context.Context, now time.Time, limit int) ([]Database, error)

	CreateOperation(ctx context.Context, o Operation) error
	GetOperation(ctx context.Context, orgID ids.OrgID, id string) (Operation, error)
	ListOperations(ctx context.Context, orgID ids.OrgID, target string, p Page) ([]Operation, *Cursor, error)
	// CancelOperation cancels a pending operation; any other state returns ErrConflict.
	CancelOperation(ctx context.Context, orgID ids.OrgID, id string, at time.Time) (Operation, error)

	// Job execution. These cross org boundaries on purpose: they are for the control plane's own
	// workers, never for API handlers acting for a tenant.

	// ClaimOperation takes the oldest runnable operation: pending and due, or running with an
	// expired lease. An operation waits for older unfinished operations on the same target, and
	// the claim bumps LeaseEpoch and Attempt. It returns ErrNotFound when nothing is runnable.
	ClaimOperation(ctx context.Context, owner string, now time.Time, lease time.Duration) (Operation, error)
	// ExtendLease renews the lease; ErrLeaseLost if the epoch is no longer current.
	ExtendLease(ctx context.Context, id string, epoch int64, now time.Time, lease time.Duration) error
	// CheckpointOperation records progress. Phase, step index, step name and progress are saved
	// together; ErrLeaseLost if the epoch is stale.
	CheckpointOperation(ctx context.Context, id string, epoch int64, cp Checkpoint) error
	// RetryOperation releases the lease and schedules another attempt at nextRun.
	RetryOperation(ctx context.Context, id string, epoch int64, nextRun time.Time, lastError json.RawMessage, now time.Time) error
	// FinishOperation ends the operation as succeeded or failed.
	FinishOperation(ctx context.Context, id string, epoch int64, state OperationState, lastError json.RawMessage, now time.Time) error
	HasActiveOperation(ctx context.Context, target string) (bool, error)
	// ListDriftedDatabases returns databases whose desired and actual state differ and that have
	// no active operation and no operation that failed within cooldown.
	ListDriftedDatabases(ctx context.Context, now time.Time, cooldown time.Duration, limit int) ([]Database, error)
	// GetDatabaseAny reads a database by id regardless of org or deletion.
	GetDatabaseAny(ctx context.Context, id ids.DatabaseID) (Database, error)
	// SetDatabaseStatus changes the observed status without touching the spec version (ETag).
	SetDatabaseStatus(ctx context.Context, id ids.DatabaseID, state DatabaseState, observedGeneration *int64, deletedAt *time.Time, at time.Time) error
	SetBackupStatus(ctx context.Context, orgID ids.OrgID, id string, state BackupState, bytes int64) error

	// Instances. PutInstance creates the row, or updates the spec (version, config, generation)
	// of an existing one without touching its key, run state or owner.
	PutInstance(ctx context.Context, in Instance) error
	GetInstance(ctx context.Context, databaseID ids.DatabaseID) (Instance, error)
	// ListInstances returns the instances an agent should handle: its own and the unclaimed.
	ListInstances(ctx context.Context, agentID string) ([]Instance, error)
	// ListOrgInstances returns the instances of an organization, with their last size reading.
	ListOrgInstances(ctx context.Context, orgID ids.OrgID) ([]Instance, error)
	// ClaimInstance gives an unclaimed instance to the agent; ErrConflict if another owns it.
	ClaimInstance(ctx context.Context, databaseID ids.DatabaseID, agentID string) error
	// TakeOverInstance gives an instance from one agent to another and raises its epoch.
	TakeOverInstance(ctx context.Context, databaseID ids.DatabaseID, from, to string, at time.Time) error
	// SetInstanceMove asks the agent holding an instance to hand it to another; an empty to
	// cancels that. FinishMove is that agent saying it has: the instance changes hands under a new
	// epoch, to be rebuilt from the copy made under the old one.
	SetInstanceMove(ctx context.Context, databaseID ids.DatabaseID, from, to string, at time.Time) error
	FinishMove(ctx context.Context, databaseID ids.DatabaseID, from string, epoch int64, at time.Time) error
	// ReportInstance records an observation; ErrConflict if the agent does not own the instance.
	ReportInstance(ctx context.Context, databaseID ids.DatabaseID, agentID string, r InstanceReport, at time.Time) error
	// SetInstanceRun changes the desired run state. Nothing leaves "absent" (ErrConflict).
	SetInstanceRun(ctx context.Context, databaseID ids.DatabaseID, run RunState, at time.Time) error
	// HoldInstance stops an instance and keeps it stopped until ReleaseInstance; setting it
	// running meanwhile returns ErrHeld.
	HoldInstance(ctx context.Context, databaseID ids.DatabaseID, why string, at time.Time) error
	ReleaseInstance(ctx context.Context, databaseID ids.DatabaseID, at time.Time) error
	// ExpireBranchesOf makes every branch that shares base's pages due at at, and says how many.
	ExpireBranchesOf(ctx context.Context, base ids.DatabaseID, at time.Time) (int, error)
	// SetInstanceCow records that the instance is a copy-on-write branch of base.
	SetInstanceCow(ctx context.Context, databaseID, base ids.DatabaseID) error
	// CountCowBranches counts the live copy-on-write branches that read from the database, those
	// still being made among them.
	CountCowBranches(ctx context.Context, base ids.DatabaseID) (int, error)
	// PromoteBranch makes a branch an ordinary database: it no longer expires or counts as a branch.
	// ErrNotFound if it is not one.
	PromoteBranch(ctx context.Context, orgID ids.OrgID, id ids.DatabaseID, at time.Time) error
	// SetInstanceDead records what a trial vacuum would reclaim.
	SetInstanceDead(ctx context.Context, databaseID ids.DatabaseID, bytes int64, at time.Time) error
	// ListMeasurable lists stopped, unheld instances held by an agent whose store is at most maxBytes
	// and has not been measured since before, the least recently measured first.
	ListMeasurable(ctx context.Context, before time.Time, maxBytes int64, limit int) ([]Instance, error)
	TouchInstance(ctx context.Context, databaseID ids.DatabaseID, at time.Time) error
	// ListIdleInstances returns running instances that have had no request for their idle time:
	// the one in their config, or defaultIdle where it has none. Always-on instances are never listed.
	ListIdleInstances(ctx context.Context, now time.Time, defaultIdle time.Duration, limit int) ([]Instance, error)
	// ListAlwaysOnStopped returns always-on instances that are stopped and so need starting.
	ListAlwaysOnStopped(ctx context.Context, limit int) ([]Instance, error)
	DeleteInstance(ctx context.Context, databaseID ids.DatabaseID) error
	// BeginKeyRotation stages next as an additional accepted key. ErrConflict if a rotation is
	// already under way or the instance is gone.
	BeginKeyRotation(ctx context.Context, databaseID ids.DatabaseID, nextSealed string, revokeOld bool, at time.Time) (Instance, error)
	// PromoteStagedKeys makes the staged key current for every instance whose agent has applied
	// it, and returns the instances it changed.
	PromoteStagedKeys(ctx context.Context, at time.Time) ([]ids.DatabaseID, error)
	// ExpirePreviousKeys drops previous keys that were retired before the given time.
	ExpirePreviousKeys(ctx context.Context, before, at time.Time) ([]ids.DatabaseID, error)

	// PutOp asks for an op, once per (kind, database, backup): asking again returns the existing
	// one, and sets a failed one back to pending.
	PutOp(ctx context.Context, op InstanceOp) (InstanceOp, error)
	GetOp(ctx context.Context, kind InstanceOpKind, databaseID ids.DatabaseID, backupID string) (InstanceOp, error)
	ListPendingOps(ctx context.Context, agentID string) ([]InstanceOp, error)
	// DeleteOp removes one op, so the same (kind, database, backup) can be asked for again.
	DeleteOp(ctx context.Context, kind InstanceOpKind, databaseID ids.DatabaseID, backupID string) error
	// ListOpsBefore returns ops of a kind last updated before t, oldest first.
	ListOpsBefore(ctx context.Context, kind InstanceOpKind, t time.Time, limit int) ([]InstanceOp, error)
	// ReportOp records the result; ErrConflict if the op belongs to another agent.
	ReportOp(ctx context.Context, id, agentID string, state InstanceOpState, bytes int64, message string, at time.Time) error
	// DeleteBackupOps forgets the backup and delete_backup ops of one backup.
	DeleteBackupOps(ctx context.Context, databaseID ids.DatabaseID, backupID string) error

	// Agents. An agent's poll is its heartbeat.
	TouchAgent(ctx context.Context, id string, at time.Time) error
	SetAgentCapacity(ctx context.Context, id string, freeBytes int64, maxDatabases int) error
	ListAgents(ctx context.Context) ([]Agent, error)

	// Statistics for metrics and alerts.
	// OperationStats counts operations by state and returns when the oldest unfinished one was created.
	OperationStats(ctx context.Context) (byState map[OperationState]int, oldestUnfinished *time.Time, err error)
	// ListRunningInstances returns instances that are running and serving.
	ListRunningInstances(ctx context.Context, limit int) ([]Instance, error)

	// AddUsage adds the given amounts to the matching (org, database, day) rows, creating them.
	AddUsage(ctx context.Context, rows []UsageRow) error
	// QueriesByOrg returns each organization's query count for fromDay <= day <= toDay, for
	// those with at least one query.
	QueriesByOrg(ctx context.Context, fromDay, toDay string) ([]OrgQueries, error)
	// ClaimUsageAlert records that the (org, month, threshold) warning is being sent. It returns
	// true only the first time, so the warning is mailed once.
	ClaimUsageAlert(ctx context.Context, orgID ids.OrgID, month string, threshold int, now time.Time) (bool, error)
	// OpenAlert records a problem and returns true, or false if it was open already.
	OpenAlert(ctx context.Context, a Alert) (bool, error)
	// ResolveAlert ends an open problem, and returns whether there was one.
	ResolveAlert(ctx context.Context, orgID ids.OrgID, kind AlertKind, dbID ids.DatabaseID, now time.Time) (bool, error)
	// ListAlerts lists an organization's open problems, the latest first.
	ListAlerts(ctx context.Context, orgID ids.OrgID) ([]Alert, error)
	// ListAllAlerts lists every organization's, resolved ones included until they are deleted.
	ListAllAlerts(ctx context.Context) ([]Alert, error)
	// MarkAlertMailed claims the mail about an open problem: true for one caller only.
	MarkAlertMailed(ctx context.Context, a Alert) (bool, error)
	// DeleteAlert removes the row if it is still as it was read: true for one caller only.
	DeleteAlert(ctx context.Context, a Alert) (bool, error)
	// ListFailedInstances lists those of active databases that should run and could not be started.
	ListFailedInstances(ctx context.Context) ([]Instance, error)
	// ListNotified returns the addresses of the owners and admins who have not muted the topic.
	ListNotified(ctx context.Context, orgID ids.OrgID, topic Topic) ([]string, error)
	ListMutedTopics(ctx context.Context, userID string) ([]Topic, error)
	// SetMutedTopics replaces what the user has muted. Call it inside a transaction.
	SetMutedTopics(ctx context.Context, userID string, topics []Topic) error
	// Overview counts users, organizations, databases, operations and the like.
	Overview(ctx context.Context) (Overview, error)
	// Health reads the signals of a status page; an instance is stale if its agent has not
	// reported since staleBefore.
	Health(ctx context.Context, now, staleBefore time.Time) (Health, error)
	// ListOrgs returns every organization, oldest first. Operators only.
	ListOrgs(ctx context.Context, p Page) ([]Org, *Cursor, error)
	// CountOrgDatabases counts an organization's databases that are not deleted.
	CountOrgDatabases(ctx context.Context, orgID ids.OrgID) (int64, error)
	// SetOrgPlan changes an organization's plan.
	SetOrgPlan(ctx context.Context, orgID ids.OrgID, plan string) error
	// SetOrgLimits replaces the limits set for an organization alone; the zero value removes them.
	SetOrgLimits(ctx context.Context, orgID ids.OrgID, o plan.Override) error
	// SetOrgSuspended suspends an organization, or lifts the suspension.
	SetOrgSuspended(ctx context.Context, orgID ids.OrgID, suspended bool) error
	// ListOperationsByState returns operations of any organization in a state, oldest first.
	ListOperationsByState(ctx context.Context, state OperationState, p Page) ([]Operation, *Cursor, error)
	// IsPlatformAdmin and SetPlatformAdmin (by email) manage who operates the service.
	IsPlatformAdmin(ctx context.Context, userID string) (bool, error)
	SetPlatformAdmin(ctx context.Context, email string, on bool) error
	// ListUsage returns rows with fromDay <= day <= toDay (inclusive, "YYYY-MM-DD").
	ListUsage(ctx context.Context, orgID ids.OrgID, fromDay, toDay string) ([]UsageRow, error)
	// AddInsights adds the given amounts to the matching (database, day, shape) rows, creating
	// them up to MaxShapesPerDay and adding to OtherShape past that, in one transaction.
	AddInsights(ctx context.Context, rows []InsightRow) error
	// ListInsights sums a database's rows over fromDay <= day <= toDay by shape, ordered by sort
	// (largest first), at most limit of them. The row's Day is empty; MaxMS is the largest of the days.
	ListInsights(ctx context.Context, orgID ids.OrgID, dbID ids.DatabaseID, fromDay, toDay string, sort InsightSort, limit int) ([]InsightRow, error)
	// ListMetrics returns a database's readings with from <= time < to, oldest first.
	ListMetrics(ctx context.Context, dbID ids.DatabaseID, from, to time.Time) ([]MetricSample, error)
	// DeleteMetricsBefore removes readings older than t and reports how many.
	DeleteMetricsBefore(ctx context.Context, t time.Time) (int, error)
	// DeleteInsightsBefore removes rows of days before day ("YYYY-MM-DD") and reports how many.
	DeleteInsightsBefore(ctx context.Context, day string) (int, error)
	// AddSearches adds the given amounts to the matching (database, day, words) rows, creating them
	// up to MaxSearchesPerDay, in one transaction. Rows of a database that does not keep its
	// searches (DatabaseConfig.LogsSearches) are dropped.
	AddSearches(ctx context.Context, rows []SearchRow) error
	// ListSearches sums a database's searches over fromDay <= day <= toDay, the most frequent first;
	// with emptyOnly those that found nothing, the most frequent of them first. The row's Day is empty.
	ListSearches(ctx context.Context, orgID ids.OrgID, dbID ids.DatabaseID, fromDay, toDay string, emptyOnly bool, limit int) ([]SearchRow, error)
	DeleteSearches(ctx context.Context, dbID ids.DatabaseID) error
	// DeleteSearchesBefore removes rows of days before day ("YYYY-MM-DD") and reports how many.
	DeleteSearchesBefore(ctx context.Context, day string) (int, error)
	// CountQueries sums queries over the same range.
	CountQueries(ctx context.Context, orgID ids.OrgID, fromDay, toDay string) (int64, error)

	// InstanceStats counts instances by reported phase ("" is reported as "unknown").
	InstanceStats(ctx context.Context) (map[string]int, error)

	// Audit log. AppendAudit assigns Seq, PrevHash and Hash and is safe under concurrency.
	AppendAudit(ctx context.Context, e AuditEvent) (AuditEvent, error)
	// ListAudit returns up to limit entries with Seq greater than after, oldest first.
	ListAudit(ctx context.Context, after int64, limit int) ([]AuditEvent, error)
	// AuditStart is the last entry that was pruned, which the first one kept follows; 0 and "" when
	// nothing was.
	AuditStart(ctx context.Context) (seq int64, hash string, err error)
	// PruneAudit removes the oldest entries, up to the first made at or after before, and returns how
	// many. The log keeps where it now starts, and an entry (AuditLogPrune) that says so.
	PruneAudit(ctx context.Context, before, now time.Time) (int64, error)
	// DeleteStale removes mailed codes and idempotency keys that stopped counting before the time given.
	DeleteStale(ctx context.Context, before time.Time) error
	// ListOrgAudit returns the org's entries, newest first. A non-empty action keeps the entries
	// whose action starts with it ("token." for every token event). The cursor's ID is a Seq.
	ListOrgAudit(ctx context.Context, orgID ids.OrgID, action string, p Page) ([]AuditEvent, *Cursor, error)

	// DeleteUser removes the user, their credentials, memberships, tokens, and invitations sent
	// by or to them. RetireOrg removes everyone from an organization without databases, empties and renames it.
	DeleteUser(ctx context.Context, userID, email string) error
	RetireOrg(ctx context.Context, orgID ids.OrgID) error
	ListOrgBackups(ctx context.Context, orgID ids.OrgID) ([]Backup, error)

	CreateBackup(ctx context.Context, b Backup) error
	GetBackup(ctx context.Context, orgID ids.OrgID, id string) (Backup, error)
	ListBackups(ctx context.Context, orgID ids.OrgID, databaseID ids.DatabaseID, p Page) ([]Backup, *Cursor, error)
	DeleteBackup(ctx context.Context, orgID ids.OrgID, id string) error
	CountBackups(ctx context.Context, orgID ids.OrgID, databaseID ids.DatabaseID) (int, error)

	// GetBackupPolicy returns ErrNotFound when none was set.
	GetBackupPolicy(ctx context.Context, orgID ids.OrgID, databaseID ids.DatabaseID) (BackupPolicy, error)
	SetBackupPolicy(ctx context.Context, p BackupPolicy) error
	// ListBackupPolicies returns enabled policies of databases that still exist.
	ListBackupPolicies(ctx context.Context) ([]BackupPolicy, error)
	// GetMaintenanceWindow returns ErrNotFound when the organization has none (always open).
	GetMaintenanceWindow(ctx context.Context, orgID ids.OrgID) (MaintenanceWindow, error)
	SetMaintenanceWindow(ctx context.Context, w MaintenanceWindow) error
	DeleteMaintenanceWindow(ctx context.Context, orgID ids.OrgID) error

	GetIdempotency(ctx context.Context, orgID ids.OrgID, key string, notBefore time.Time) (Idempotency, error)
	PutIdempotency(ctx context.Context, i Idempotency) error

	// StorageUsed is what an organization keeps on disk: each database's last measured store and
	// every backup. A database that was never measured counts as empty.
	StorageUsed(ctx context.Context, orgID ids.OrgID) (int64, error)
}
