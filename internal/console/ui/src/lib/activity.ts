const TEXT: Record<string, string> = {
  "database.create": "Created a database", "database.update": "Changed database settings", "database.delete": "Deleted a database",
  "database.undelete": "Brought back a database", "database.purge": "Removed a database for good", "database.restore": "Restored a backup",
  "database.branch": "Made a branch", "database.branch_expire": "A branch expired", "database.merge": "Merged a branch",
  "database.merge_revert": "Undid a merge", "database.reset": "Reset a branch", "database.compact": "Compacted a database",
  "database.detach": "Made a branch standalone", "database.access": "Changed a member's access to a database", "database.upgrade": "Upgraded mq-db", "database.rotate_key": "Rotated a key",
  "backup.create": "Backed up a database", "backup.schedule": "Scheduled backup", "backup.delete": "Deleted a backup", "backup.expire": "A backup expired",
  "backup.export": "Prepared a backup download", "backup.download": "Downloaded a backup", "backup_policy.set": "Changed the backup schedule",
  "review.request": "Asked for a review", "review.approve": "Approved a branch", "review.close": "Closed a review",
  "check.set": "Set up a check", "check.delete": "Removed a check", "saved_query.share": "Shared a query", "saved_query.update": "Changed a shared query", "saved_query.unshare": "Stopped sharing a query", "saved_query.delete": "Deleted a shared query",
  "token.create": "Created a token", "token.revoke": "Revoked a token", "token.rotate": "Replaced a token", "grant.create": "Connected an application", "grant.revoke": "Disconnected an application",
  "invitation.create": "Invited someone", "invitation.accept": "Joined the organization", "invitation.revoke": "Revoked an invitation", "member.remove": "Removed a member", "member.role": "Changed a role",
  "webhook.create": "Added a webhook", "webhook.update": "Changed a webhook", "webhook.delete": "Deleted a webhook",
  "maintenance_window.set": "Set the maintenance window", "maintenance_window.delete": "Removed the maintenance window",
  "user.signup": "Signed up", "mfa.enable": "Turned on MFA", "mfa.disable": "Turned off MFA", "org.create": "Created the organization",
  "org.ip_allowlist": "Changed the allowed addresses", "org.require_mfa": "Changed whether MFA is required", "org.require_sso": "Changed whether single sign-on is required",
  "org.member_access": "Changed what members may do by default", "org.rename": "Renamed the organization", "org.delete": "Deleted the organization", "org.plan_change": "Changed the plan", "org.limits_change": "Changed the limits", "org.suspend": "Suspended the organization", "org.resume": "Lifted the suspension",
  "session.create": "Signed in", "session.revoke": "Ended a session", "session.revoke_others": "Ended the other sessions",
  "auth.sso_login": "Signed in with a provider", "auth.login_failed": "Failed to sign in", "identity.link": "Linked a sign-in provider", "identity.unlink": "Unlinked a sign-in provider",
  "user.email_verify": "Confirmed an email address", "user.password_change": "Changed the password", "user.password_reset": "Reset the password", "user.delete": "Deleted an account",
  "user.suspend": "Suspended a user", "user.resume": "Lifted a user's suspension", "admin.user_lookup": "An administrator looked up a user", "mfa.recovery_codes.regenerate": "Made new recovery codes",
  "database.move": "Moved a database to another server", "database.takeover": "Took over a database from a lost server",
  "ci_trust.create": "Trusted a repository", "ci_trust.delete": "Stopped trusting a repository", "ci_trust.token": "A workflow signed in",
  "org.sso_set": "Set up single sign-on", "org.sso_delete": "Removed single sign-on",
};

// An action without words of its own reads as it is recorded.
export const activityText = (action: string) => TEXT[action] ?? action;
