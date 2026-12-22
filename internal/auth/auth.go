// Package auth hashes passwords and issues and verifies access tokens.
package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"runtime"
	"strings"

	"github.com/harehare/marquire/internal/ids"
	"golang.org/x/crypto/argon2"
)

const (
	argonTime    = 2
	argonMemory  = 19 * 1024
	argonThreads = 1
	argonKeyLen  = 32
)

// hashing bounds how many passwords are hashed at once: each takes argonMemory and a core, so a
// flood of sign-ins waits its turn instead of taking the host's memory.
var hashing = make(chan struct{}, max(2, runtime.NumCPU()))

func derive(password string, salt []byte, time, memory uint32, threads uint8, keyLen uint32) []byte {
	hashing <- struct{}{}
	defer func() { <-hashing }()

	return argon2.IDKey([]byte(password), salt, time, memory, threads, keyLen)
}

// HashPassword returns an argon2id hash in PHC string format.
func HashPassword(password string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key := derive(password, salt, argonTime, argonMemory, argonThreads, argonKeyLen)

	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, argonMemory, argonTime, argonThreads,
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(key)), nil
}

// VerifyPassword reports whether password matches the PHC hash.
func VerifyPassword(password, encoded string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false
	}
	var m, t uint32

	var p uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &m, &t, &p); err != nil {
		return false
	}
	salt, err1 := base64.RawStdEncoding.DecodeString(parts[4])

	want, err2 := base64.RawStdEncoding.DecodeString(parts[5])
	if err1 != nil || err2 != nil {
		return false
	}
	got := derive(password, salt, t, m, p, uint32(len(want)))

	return subtle.ConstantTimeCompare(got, want) == 1
}

// DummyHash is verified against when an email is unknown, so timing does not reveal which emails exist.
var DummyHash, _ = HashPassword("marquire-dummy-password")

// Hasher turns token secrets into stored hashes using a server-side pepper. To rotate the pepper,
// start with the new one as current and the old ones as previous: values hashed with a previous
// pepper still verify, and callers re-hash them with the current one (see Match).
type Hasher struct {
	pepper   []byte
	previous [][]byte
}

// NewHasher returns a Hasher that writes with pepper and also accepts the previous peppers.
func NewHasher(pepper []byte, previous ...[]byte) *Hasher {
	return &Hasher{pepper: pepper, previous: previous}
}

func hashWith(pepper []byte, token string) string {
	m := hmac.New(sha256.New, pepper)
	m.Write([]byte(token))

	return hex.EncodeToString(m.Sum(nil))
}

// Hash is the value to store: keyed with the current pepper.
func (h *Hasher) Hash(token string) string { return hashWith(h.pepper, token) }

// Candidates returns every hash token could have been stored as, the current pepper's first.
// Use it to look up a value by hash while a rotation is in progress.
func (h *Hasher) Candidates(token string) []string {
	out := []string{h.Hash(token)}
	for _, p := range h.previous {
		out = append(out, hashWith(p, token))
	}

	return out
}

// Equal compares a presented token against a stored hash in constant time.
func (h *Hasher) Equal(token, stored string) bool {
	ok, _ := h.Match(token, stored)
	return ok
}

// Match is like Equal, and also reports whether stored is keyed with the current pepper. When
// it matched with a previous pepper, current is false and the caller should store Hash(token).
func (h *Hasher) Match(token, stored string) (ok, current bool) {
	if subtle.ConstantTimeCompare([]byte(h.Hash(token)), []byte(stored)) == 1 {
		return true, true
	}

	for _, p := range h.previous {
		if subtle.ConstantTimeCompare([]byte(hashWith(p, token)), []byte(stored)) == 1 {
			return true, false
		}
	}

	return false, false
}

const tokenPrefix = "mqr_"

// NewToken returns a token "mqr_<prefix>_<secret>" and its lookup prefix.
func NewToken() (token, prefix string) {
	prefix = ids.Random(5)
	return tokenPrefix + prefix + "_" + ids.Random(20), prefix
}

var ErrBadToken = errors.New("malformed token")

// ParseToken extracts the lookup prefix from a presented token.
func ParseToken(token string) (prefix string, err error) {
	rest, ok := strings.CutPrefix(token, tokenPrefix)
	if !ok {
		return "", ErrBadToken
	}

	prefix, secret, ok := strings.Cut(rest, "_")
	if !ok || len(prefix) != 8 || len(secret) != 32 {
		return "", ErrBadToken
	}

	return prefix, nil
}
