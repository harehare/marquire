package store

import (
	"context"
	"github.com/harehare/marquire/internal/ids"
	"time"
)

// TokenOAuth is an access token of an OAuth grant. It works at the MCP server only.
const TokenOAuth = "oauth"

// OAuthClient is a dynamically registered application (RFC 7591). Applications that publish a
// metadata document are not stored: their id is its address.
type OAuthClient struct {
	ID, Name     string
	RedirectURIs []string
	CreatedAt    time.Time
}

// OAuthGrant is what a person allowed an application to do in an organization.
type OAuthGrant struct {
	ID, UserID           string
	OrgID                ids.OrgID
	ClientID, ClientName string
	Scopes               []string
	// DatabaseIDs limits the grant to these databases; empty means every database of the org.
	DatabaseIDs []ids.DatabaseID
	CreatedAt   time.Time
	// LastUsedAt is when tokens were last issued; nil until the authorization code is redeemed.
	LastUsedAt, RevokedAt *time.Time
}

// Kinds of OAuthSecret.
const (
	OAuthCode    = "code"
	OAuthRefresh = "refresh"
)

// OAuthSecret is a single-use credential of a grant: an authorization code or a refresh token.
// Used ones are kept until they expire, so that using one twice is noticed.
type OAuthSecret struct {
	ID, Kind, GrantID, Hash string
	// RedirectURI and Challenge (PKCE, S256) belong to a code.
	RedirectURI, Challenge string
	ExpiresAt              time.Time
	UsedAt                 *time.Time
}

// OAuthStore persists the authorization server's state.
type OAuthStore interface {
	CreateOAuthClient(ctx context.Context, c OAuthClient) error
	GetOAuthClient(ctx context.Context, id string) (OAuthClient, error)
	CreateOAuthGrant(ctx context.Context, g OAuthGrant) error
	GetOAuthGrant(ctx context.Context, id string) (OAuthGrant, error)
	// ListOAuthGrants lists the user's live grants in every organization, newest first.
	ListOAuthGrants(ctx context.Context, userID string) ([]OAuthGrant, error)
	TouchOAuthGrant(ctx context.Context, id string, at time.Time) error
	// RevokeOAuthGrant ends a grant and its access tokens. Ending it twice is not an error.
	RevokeOAuthGrant(ctx context.Context, id string, at time.Time) error
	CreateOAuthSecret(ctx context.Context, s OAuthSecret) error
	GetOAuthSecret(ctx context.Context, id string) (OAuthSecret, error)
	// ConsumeOAuthSecret marks a secret used; ErrNotFound if it already is.
	ConsumeOAuthSecret(ctx context.Context, id string, at time.Time) error
	// DeleteExpiredGrantTokens removes the grant's access tokens that have run out.
	DeleteExpiredGrantTokens(ctx context.Context, grantID string, now time.Time) error
	// CleanOAuth removes expired secrets, grants that were never redeemed, and registrations
	// older than a month that no grant uses.
	CleanOAuth(ctx context.Context, now time.Time) error
}
