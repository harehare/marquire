// Package ids generates resource identifiers.
package ids

import (
	"crypto/rand"
	"encoding/base32"
	"strings"

	"github.com/google/uuid"
)

var enc = base32.StdEncoding.WithPadding(base32.NoPadding)

// New returns a UUIDv7 in canonical lowercase form. UUIDv7 sorts by creation time.
func New() string {
	return uuid.Must(uuid.NewV7()).String()
}

// NewOrgID is New for an organization.
func NewOrgID() OrgID { return OrgID(New()) }

// NewDatabaseID is New for a database.
func NewDatabaseID() DatabaseID { return DatabaseID(New()) }

// Resource is the organization's name as a resource, "orgs/<id>".
func (id OrgID) Resource() string { return "orgs/" + string(id) }

// Resource is the database's name as a resource, "databases/<id>".
func (id DatabaseID) Resource() string { return "databases/" + string(id) }

// Random returns n random bytes encoded as lowercase base32.
func Random(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic("ids: crypto/rand failed: " + err.Error())
	}

	return strings.ToLower(enc.EncodeToString(b))
}

type OrgID string

type DatabaseID string

// DatabaseIDs types a list read from outside; nil stays nil.
func DatabaseIDs(s []string) []DatabaseID {
	if s == nil {
		return nil
	}
	out := make([]DatabaseID, len(s))

	for i, v := range s {
		out[i] = DatabaseID(v)
	}

	return out
}

// Strings is the reverse, for what leaves the control plane; nil stays nil.
func Strings[T ~string](v []T) []string {
	if v == nil {
		return nil
	}
	out := make([]string, len(v))

	for i, x := range v {
		out[i] = string(x)
	}

	return out
}
