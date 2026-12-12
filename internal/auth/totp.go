package auth

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // RFC 6238 default; authenticator apps expect SHA-1
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

const (
	totpPeriod = 30
	totpDigits = 6
)

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

// NewTOTPSecret returns a random 160-bit secret in base32.
func NewTOTPSecret() string {
	b := make([]byte, 20)
	if _, err := rand.Read(b); err != nil {
		panic("auth: crypto/rand failed: " + err.Error())
	}

	return b32.EncodeToString(b)
}

// TOTPStep returns the RFC 6238 time step for t.
func TOTPStep(t time.Time) int64 { return t.Unix() / totpPeriod }

// TOTPCode computes the code for a base32 secret at a time step.
func TOTPCode(secret string, step int64) (string, error) {
	key, err := b32.DecodeString(strings.ToUpper(secret))
	if err != nil {
		return "", err
	}
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(step))
	m := hmac.New(sha1.New, key)
	m.Write(msg[:])
	sum := m.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	n := binary.BigEndian.Uint32(sum[off:off+4]) & 0x7fffffff

	return fmt.Sprintf("%0*d", totpDigits, n%1_000_000), nil
}

// MatchTOTP returns the step whose code equals code, checking one step either side of now to
// tolerate clock drift. ok is false if none matches.
func MatchTOTP(secret, code string, now time.Time) (step int64, ok bool) {
	code = strings.TrimSpace(code)
	if len(code) != totpDigits {
		return 0, false
	}

	cur := TOTPStep(now)
	for _, s := range []int64{cur, cur - 1, cur + 1} {
		want, err := TOTPCode(secret, s)
		if err == nil && subtle.ConstantTimeCompare([]byte(want), []byte(code)) == 1 {
			return s, true
		}
	}

	return 0, false
}

// OTPAuthURI is the URI an authenticator app reads from a QR code.
func OTPAuthURI(issuer, account, secret string) string {
	label := url.PathEscape(issuer + ":" + account)
	q := url.Values{"secret": {secret}, "issuer": {issuer}, "algorithm": {"SHA1"}, "digits": {"6"}, "period": {"30"}}

	return "otpauth://totp/" + label + "?" + q.Encode()
}

// NewRecoveryCodes returns n one-time codes like "k3f9a-x7p2m".
func NewRecoveryCodes(n int) []string {
	out := make([]string, n)
	for i := range out {
		b := make([]byte, 7)
		if _, err := rand.Read(b); err != nil {
			panic("auth: crypto/rand failed: " + err.Error())
		}
		s := strings.ToLower(b32.EncodeToString(b))[:10]
		out[i] = s[:5] + "-" + s[5:]
	}

	return out
}

// NormalizeRecoveryCode lowercases and strips spaces and dashes so users can type it loosely.
func NormalizeRecoveryCode(c string) string {
	return strings.NewReplacer(" ", "", "-", "").Replace(strings.ToLower(strings.TrimSpace(c)))
}

// Sealer encrypts small secrets (TOTP secrets, webhook secrets, instance keys) at rest with
// AES-256-GCM, keyed from the pepper. During a pepper rotation it also opens values sealed under
// the previous peppers; it always seals under the current one.
type Sealer struct {
	current  cipher.AEAD
	previous []cipher.AEAD
}

func sealerAEAD(pepper []byte) cipher.AEAD {
	m := hmac.New(sha256.New, pepper)
	m.Write([]byte("marquire/seal/v1"))
	block, _ := aes.NewCipher(m.Sum(nil))
	aead, _ := cipher.NewGCM(block)

	return aead
}

func NewSealer(pepper []byte, previous ...[]byte) *Sealer {
	s := &Sealer{current: sealerAEAD(pepper)}
	for _, p := range previous {
		s.previous = append(s.previous, sealerAEAD(p))
	}

	return s
}

func (s *Sealer) Seal(plain string) (string, error) {
	nonce := make([]byte, s.current.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}

	return base64.RawStdEncoding.EncodeToString(s.current.Seal(nonce, nonce, []byte(plain), nil)), nil
}

func (s *Sealer) Open(sealed string) (string, error) {
	plain, _, err := s.open(sealed)
	return plain, err
}

// open decrypts sealed and reports whether it was sealed under the current pepper.
func (s *Sealer) open(sealed string) (plain string, current bool, err error) {
	raw, err := base64.RawStdEncoding.DecodeString(sealed)
	if err != nil || len(raw) < s.current.NonceSize() {
		return "", false, errors.New("auth: malformed sealed value")
	}

	n := s.current.NonceSize()
	for i, a := range append([]cipher.AEAD{s.current}, s.previous...) {
		if b, err := a.Open(nil, raw[:n], raw[n:], nil); err == nil {
			return string(b), i == 0, nil
		}
	}

	return "", false, errors.New("auth: cannot open sealed value with any known pepper")
}

// Reseal returns sealed re-encrypted under the current pepper. changed is false when it
// already was, so a rewrap can skip the write.
func (s *Sealer) Reseal(sealed string) (out string, changed bool, err error) {
	plain, current, err := s.open(sealed)
	if err != nil {
		return "", false, err
	}

	if current {
		return sealed, false, nil
	}
	out, err = s.Seal(plain)

	return out, true, err
}
