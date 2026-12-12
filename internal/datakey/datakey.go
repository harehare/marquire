// Package datakey derives the keys an mq-db instance accepts from the one secret the control
// plane stores for it. The agent (which starts mq-db) and the gateway (which calls it) compute
// them independently, so no second secret has to be stored or sent.
package datakey

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
)

// Tier is how much a derived key may do. The instance's own key (admin) may do everything.
type Tier string

const (
	// Reader may query.
	Reader Tier = "reader"
	// Writer may also insert, update and delete rows and write documents, but not change schema.
	Writer Tier = "writer"
	// Monitor may read /metrics and /version and nothing else.
	Monitor Tier = "monitor"
	// Admin is the instance's own key, not derived; it may do everything.
	Admin Tier = "admin"
)

// Tiers are the derived tiers, in the order they are listed in a keys file.
var Tiers = []Tier{Reader, Writer, Monitor}

// Scopes is what mq-db is told each tier may do (its --keys-file scopes).
func (t Tier) Scopes() []string {
	switch t {
	case Admin:
		return []string{"read", "write", "schema", "documents", "metrics"}
	case Writer:
		return []string{"read", "write", "documents"}
	case Monitor:
		return []string{"metrics"}
	}

	return []string{"read"}
}

// Derive is the tier's key: a one-way function of the full key, so holding it does not give the
// full key or another tier.
func Derive(full string, t Tier) string {
	if t == Admin {
		return full
	}
	m := hmac.New(sha256.New, []byte(full))
	m.Write([]byte("marquire/mq-db/key/v2/" + string(t)))

	return hex.EncodeToString(m.Sum(nil))
}

// Hash is what goes in a keys file in place of the secret.
func Hash(secret string) string {
	h := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(h[:])
}
