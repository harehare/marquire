package datakey_test

import (
	"strings"
	"testing"

	"github.com/harehare/marquire/internal/datakey"
)

func TestDerivedKeysAreStableDistinctAndHideTheFullKey(t *testing.T) {
	r, w := datakey.Derive("full-key-1", datakey.Reader), datakey.Derive("full-key-1", datakey.Writer)
	if r != datakey.Derive("full-key-1", datakey.Reader) || w != datakey.Derive("full-key-1", datakey.Writer) {
		t.Fatal("not stable: the agent and the gateway would disagree")
	}

	if r == w {
		t.Fatal("the tiers share a key")
	}

	for _, k := range []string{r, w} {
		if k == "full-key-1" || strings.Contains(k, "full-key-1") || len(k) != 64 {
			t.Fatalf("bad derived key %q", k)
		}
	}

	if r == datakey.Derive("full-key-2", datakey.Reader) {
		t.Fatal("two instances share a key")
	}
}

func TestTiersGrantOnlyWhatTheyShould(t *testing.T) {
	has := func(tier datakey.Tier, s string) bool {
		for _, x := range tier.Scopes() {
			if x == s {
				return true
			}
		}

		return false
	}
	if !has(datakey.Reader, "read") || has(datakey.Reader, "write") || has(datakey.Reader, "documents") {
		t.Fatal("reader")
	}

	if !has(datakey.Writer, "write") || !has(datakey.Writer, "documents") || has(datakey.Writer, "schema") {
		t.Fatal("writer must not get schema")
	}
}

func TestHashIsSHA256Hex(t *testing.T) {
	// echo -n abc | sha256sum
	if got := datakey.Hash("abc"); got != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatal(got)
	}
}
