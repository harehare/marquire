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

// Random returns n random bytes encoded as lowercase base32.
func Random(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic("ids: crypto/rand failed: " + err.Error())
	}

	return strings.ToLower(enc.EncodeToString(b))
}
