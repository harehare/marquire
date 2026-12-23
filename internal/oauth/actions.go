package oauth

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

// GitHubActionsIssuer signs the identity tokens of GitHub Actions workflows.
const GitHubActionsIssuer = "https://token.actions.githubusercontent.com"

// ActionsClaims is what a workflow's identity token says about it.
type ActionsClaims struct {
	Repository   string `json:"repository"`
	RepositoryID string `json:"repository_id"`
	Ref          string `json:"ref"`
	Environment  string `json:"environment"`
	RunID        string `json:"run_id"`
}

// ErrKeys says the issuer's keys could not be fetched: the token was not judged.
var ErrKeys = errors.New("oauth: cannot fetch the issuer's signing keys")

// ActionsVerifier checks the identity tokens of GitHub Actions. The zero value of Issuer and HTTP
// mean GitHub and a client with a timeout.
type ActionsVerifier struct {
	Issuer string
	HTTP   *http.Client
	Now    func() time.Time

	mu      sync.Mutex
	keys    map[string]*rsa.PublicKey
	fetched time.Time
}

// keyRefetch is how often an unknown key ID may send for the keys again.
const keyRefetch = time.Minute

// clockSkew is how far the issuer's clock may differ from ours.
const clockSkew = time.Minute

func (v *ActionsVerifier) issuer() string {
	if v.Issuer != "" {
		return strings.TrimRight(v.Issuer, "/")
	}

	return GitHubActionsIssuer
}

// Verify returns the claims of a token that the issuer signed for audience and that is valid now.
// Only RS256 is accepted, whatever the token says of itself.
func (v *ActionsVerifier) Verify(ctx context.Context, token, audience string) (ActionsClaims, error) {
	var c ActionsClaims
	parts := strings.Split(token, ".")

	if len(parts) != 3 {
		return c, errors.New("not a signed token")
	}

	var header struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if err := decodePart(parts[0], &header); err != nil || header.Alg != "RS256" {
		return c, errors.New("not a token signed with RS256")
	}

	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return c, errors.New("the signature is not base64")
	}

	key, err := v.key(ctx, header.Kid)
	if err != nil {
		return c, err
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))

	if rsa.VerifyPKCS1v15(key, crypto.SHA256, sum[:], sig) != nil {
		return c, errors.New("the signature does not match")
	}

	var std struct {
		Iss string          `json:"iss"`
		Aud json.RawMessage `json:"aud"`
		Exp int64           `json:"exp"`
		Nbf int64           `json:"nbf"`
	}
	if err := decodePart(parts[1], &std); err != nil {
		return c, err
	}
	now := v.Now()

	switch {
	case std.Iss != v.issuer():
		return c, errors.New("issued by someone else")
	case !hasAudience(std.Aud, audience):
		return c, fmt.Errorf("the audience is not %s", audience)
	case std.Exp == 0 || now.After(time.Unix(std.Exp, 0).Add(clockSkew)):
		return c, errors.New("expired")
	case now.Add(clockSkew).Before(time.Unix(std.Nbf, 0)):
		return c, errors.New("not valid yet")
	}

	if err := decodePart(parts[1], &c); err != nil {
		return c, err
	}

	if c.Repository == "" || c.RepositoryID == "" {
		return c, errors.New("it names no repository")
	}

	return c, nil
}

func hasAudience(raw json.RawMessage, want string) bool {
	var one string
	if json.Unmarshal(raw, &one) == nil {
		return one == want
	}
	var many []string

	return json.Unmarshal(raw, &many) == nil && slices.Contains(many, want)
}

func decodePart(s string, into any) error {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err == nil {
		err = json.Unmarshal(b, into)
	}

	if err != nil {
		return errors.New("the token cannot be read")
	}

	return nil
}

// key returns the issuer's key of that ID, fetching the keys when it is not among those held.
func (v *ActionsVerifier) key(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	v.mu.Lock()
	defer v.mu.Unlock()

	if k := v.keys[kid]; k != nil {
		return k, nil
	}

	if v.keys != nil && v.Now().Sub(v.fetched) < keyRefetch {
		return nil, errors.New("signed with a key the issuer does not publish")
	}

	hc := v.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 10 * time.Second}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, v.issuer()+"/.well-known/jwks", nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrKeys, err)
	}

	var set struct {
		Keys []struct {
			Kty, Kid, N, E string
		} `json:"keys"`
	}
	if err := getJSON(hc, req, &set); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrKeys, err)
	}
	keys := map[string]*rsa.PublicKey{}

	for _, k := range set.Keys {
		n, errN := base64.RawURLEncoding.DecodeString(k.N)
		e, errE := base64.RawURLEncoding.DecodeString(k.E)

		if k.Kty != "RSA" || errN != nil || errE != nil || len(n) < 256 || len(e) > 4 {
			continue
		}
		keys[k.Kid] = &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
	}
	v.keys, v.fetched = keys, v.Now()

	if k := keys[kid]; k != nil {
		return k, nil
	}

	return nil, errors.New("signed with a key the issuer does not publish")
}
