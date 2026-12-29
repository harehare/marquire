package store

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/harehare/marquire/internal/ids"
	"time"
)

// AuditAction names what an audit entry records, as "<noun>.<verb>"; clients filter on the prefix.
type AuditAction string

const (
	AuditUserSignup                 AuditAction = "user.signup"
	AuditUserDelete                 AuditAction = "user.delete"
	AuditUserEmailVerify            AuditAction = "user.email_verify"
	AuditUserPasswordChange         AuditAction = "user.password_change"
	AuditUserPasswordReset          AuditAction = "user.password_reset"
	AuditAuthLoginFailed            AuditAction = "auth.login_failed"
	AuditAuthSSOLogin               AuditAction = "auth.sso_login"
	AuditIdentityLink               AuditAction = "identity.link"
	AuditIdentityUnlink             AuditAction = "identity.unlink"
	AuditOrgCreate                  AuditAction = "org.create"
	AuditOrgRename                  AuditAction = "org.rename"
	AuditOrgDelete                  AuditAction = "org.delete"
	AuditOrgPlanChange              AuditAction = "org.plan_change"
	AuditOrgLimitsChange            AuditAction = "org.limits_change"
	AuditAdminUserLookup            AuditAction = "admin.user_lookup"
	AuditUserSuspend                AuditAction = "user.suspend"
	AuditUserResume                 AuditAction = "user.resume"
	AuditOrgSuspend                 AuditAction = "org.suspend"
	AuditOrgResume                  AuditAction = "org.resume"
	AuditMemberRemove               AuditAction = "member.remove"
	AuditMemberRole                 AuditAction = "member.role"
	AuditInvitationCreate           AuditAction = "invitation.create"
	AuditInvitationRevoke           AuditAction = "invitation.revoke"
	AuditInvitationAccept           AuditAction = "invitation.accept"
	AuditMFAEnable                  AuditAction = "mfa.enable"
	AuditMFADisable                 AuditAction = "mfa.disable"
	AuditMFARecoveryCodesRegenerate AuditAction = "mfa.recovery_codes.regenerate"
	AuditTokenCreate                AuditAction = "token.create"
	AuditTokenRevoke                AuditAction = "token.revoke"
	AuditTokenRotate                AuditAction = "token.rotate"
	AuditLogPrune                   AuditAction = "audit.prune"
	AuditGrantCreate                AuditAction = "grant.create"
	AuditGrantRevoke                AuditAction = "grant.revoke"
	AuditOrgIPAllowlist             AuditAction = "org.ip_allowlist"
	AuditOrgSSOSet                  AuditAction = "org.sso_set"
	AuditOrgSSODelete               AuditAction = "org.sso_delete"
	AuditOrgRequireSSO              AuditAction = "org.require_sso"
	AuditOrgRequireMFA                          = "org.require_mfa"
	AuditSessionCreate              AuditAction = "session.create"
	AuditSessionRevoke              AuditAction = "session.revoke"
	AuditSessionRevokeOthers        AuditAction = "session.revoke_others"
	AuditOrgMemberAccess            AuditAction = "org.member_access"
	AuditDatabaseAccess             AuditAction = "database.access"
	AuditDatabaseCreate             AuditAction = "database.create"
	AuditDatabaseUpdate             AuditAction = "database.update"
	AuditDatabaseTakeover           AuditAction = "database.takeover"
	AuditDatabaseMove               AuditAction = "database.move"
	AuditDatabaseUndelete           AuditAction = "database.undelete"
	AuditDatabasePurge              AuditAction = "database.purge"
	AuditDatabaseDelete             AuditAction = "database.delete"
	AuditDatabaseRestore            AuditAction = "database.restore"
	AuditDatabaseBranch             AuditAction = "database.branch"
	AuditDatabaseCompact            AuditAction = "database.compact"
	AuditDatabaseDetach             AuditAction = "database.detach"
	AuditDatabaseMerge              AuditAction = "database.merge"
	AuditDatabaseReset              AuditAction = "database.reset"
	AuditDatabaseMergeRevert        AuditAction = "database.merge_revert"
	AuditCITrustCreate              AuditAction = "ci_trust.create"
	AuditCITrustDelete              AuditAction = "ci_trust.delete"
	AuditCITokenIssue               AuditAction = "ci_trust.token"
	AuditSavedQueryShare            AuditAction = "saved_query.share"
	AuditSavedQueryUpdate           AuditAction = "saved_query.update"
	AuditSavedQueryUnshare          AuditAction = "saved_query.unshare"
	AuditSavedQueryDelete           AuditAction = "saved_query.delete"
	AuditCheckSet                   AuditAction = "check.set"
	AuditCheckDelete                AuditAction = "check.delete"
	AuditReviewRequest              AuditAction = "review.request"
	AuditReviewApprove              AuditAction = "review.approve"
	AuditReviewClose                AuditAction = "review.close"
	AuditDatabaseBranchExpire       AuditAction = "database.branch_expire"
	AuditDatabaseUpgrade            AuditAction = "database.upgrade"
	AuditDatabaseRotateKey          AuditAction = "database.rotate_key"
	AuditBackupCreate               AuditAction = "backup.create"
	AuditBackupDelete               AuditAction = "backup.delete"
	AuditBackupDownload             AuditAction = "backup.download"
	AuditBackupExport               AuditAction = "backup.export"
	AuditBackupSchedule             AuditAction = "backup.schedule"
	AuditBackupExpire               AuditAction = "backup.expire"
	AuditBackupPolicySet            AuditAction = "backup_policy.set"
	AuditMaintenanceWindowSet       AuditAction = "maintenance_window.set"
	AuditMaintenanceWindowDelete    AuditAction = "maintenance_window.delete"
	AuditWebhookCreate              AuditAction = "webhook.create"
	AuditWebhookUpdate              AuditAction = "webhook.update"
	AuditWebhookDelete              AuditAction = "webhook.delete"
)

// AuditEvent is one entry of the tamper-evident audit log. Hash covers the entry and the
// previous entry's hash, so changing or removing any entry breaks every hash after it.
type AuditEvent struct {
	Seq      int64
	At       time.Time
	OrgID    ids.OrgID
	Actor    string      // user id, or "system"
	Action   AuditAction // e.g. AuditTokenCreate
	Target   string      // e.g. "tokens/<id>"
	Detail   string      // short, never a secret
	PrevHash string
	Hash     string
}

// AuditHash computes the hash an entry must carry.
func AuditHash(e AuditEvent) string {
	b, _ := json.Marshal([]any{e.PrevHash, e.Seq, e.At.UTC().UnixMicro(), e.OrgID, e.Actor, e.Action, e.Target, e.Detail})
	sum := sha256.Sum256(b)

	return hex.EncodeToString(sum[:])
}

// PruneNote is the detail of the entry that records a prune: the last entry that was removed.
func PruneNote(seq int64, hash string) string { return fmt.Sprintf("through %d %s", seq, hash) }

// VerifyAudit checks consecutive entries starting after prevHash (empty at the start of the
// log). It returns the hash of the last entry.
func VerifyAudit(prevHash string, wantSeq int64, events []AuditEvent) (string, error) {
	for _, e := range events {
		wantSeq++
		if e.Seq != wantSeq {
			return "", fmt.Errorf("audit log: entry %d follows %d: an entry is missing or reordered", e.Seq, wantSeq-1)
		}

		if e.PrevHash != prevHash {
			return "", fmt.Errorf("audit log: entry %d does not continue the chain", e.Seq)
		}

		if AuditHash(e) != e.Hash {
			return "", fmt.Errorf("audit log: entry %d was modified", e.Seq)
		}
		prevHash = e.Hash
	}

	return prevHash, nil
}

// AgentLostAfter is how long an agent may go without polling before it counts as lost: they ask
// again every half minute or so.
const AgentLostAfter = 90 * time.Second

// Agent is a host agent that has polled the control plane.
type Agent struct {
	ID        string
	FirstSeen time.Time
	LastSeen  time.Time
	// FreeBytes is the room left where the agent keeps instances; -1 if it has not said.
	FreeBytes int64
	// MaxDatabases is the most it takes, 0 for no limit. Databases is how many are its own.
	MaxDatabases, Databases int
}
