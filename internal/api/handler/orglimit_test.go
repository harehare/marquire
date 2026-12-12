package handler_test

import (
	"fmt"
	"testing"
)

// The limits are per organization, so how many free ones a person can own is limited too.
func TestFreeOrganizationsPerUser(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com") // signing up made the first

	for i := 2; i <= 3; i++ {
		if r := e.do("POST", "/orgs", u.Token, map[string]string{"name": fmt.Sprintf("org-%d", i)}); r.Status != 201 {
			t.Fatalf("organization %d: %d %s", i, r.Status, r.Body)
		}
	}
	problem(t, e.do("POST", "/orgs", u.Token, map[string]string{"name": "one-too-many"}), 403, "quota-exceeded")

	other := e.verifiedUser("b@example.com")
	if r := e.do("POST", "/orgs", other.Token, map[string]string{"name": "their-own"}); r.Status != 201 {
		t.Fatalf("another person: %d %s", r.Status, r.Body)
	}
}
