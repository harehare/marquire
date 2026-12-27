// Package problem names the error codes of the API's RFC 9457 responses, so the handlers and the
// gateway answer with the same ones and a typo does not compile.
package problem

// Code identifies a kind of error in the "code" member of a problem response.
type Code string

const (
	BadRequest           Code = "bad-request"
	Unauthorized         Code = "unauthorized"
	Forbidden            Code = "forbidden"
	IPNotAllowed         Code = "ip-not-allowed"
	OrgMFARequired       Code = "org-mfa-required"
	OrgSSORequired       Code = "org-sso-required"
	OrgSuspended         Code = "org-suspended"
	UserSuspended        Code = "user-suspended"
	NotFound             Code = "not-found"
	Conflict             Code = "conflict"
	InvalidRequest       Code = "invalid-request"
	TooManyRequests      Code = "too-many-requests"
	QuotaExceeded        Code = "quota-exceeded"
	Internal             Code = "internal"
	ServiceUnavailable   Code = "service-unavailable"
	PreconditionRequired Code = "precondition-required"
	PreconditionFailed   Code = "precondition-failed"
	IdempotencyKeyReused Code = "idempotency-key-reused"

	InvalidCredentials   Code = "invalid-credentials"
	InvalidToken         Code = "invalid-token"
	InvalidMFACode       Code = "invalid-mfa-code"
	MFARequired          Code = "mfa-required"
	ConfirmationRequired Code = "confirmation-required"
	SignInRequired       Code = "sign-in-required"
	EmailNotVerified     Code = "email-not-verified"
	EmailUnverified      Code = "email-unverified"
	MailFailed           Code = "mail-failed"

	// The gateway's own.
	DatabaseNotActive   Code = "database-not-active"
	DocumentNotFound    Code = "document-not-found"
	DatabaseProtected   Code = "database-protected"
	ColdStartTimeout    Code = "cold-start-timeout"
	CircuitOpen         Code = "circuit-open"
	UpstreamUnavailable Code = "upstream-unavailable"
	UnsupportedArchive  Code = "unsupported-archive"
	PayloadTooLarge     Code = "payload-too-large"
	BadArchive          Code = "bad-archive"
)
