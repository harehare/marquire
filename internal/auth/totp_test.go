package auth

import (
	"strings"
	"testing"
	"time"
)

// RFC 6238 Appendix B test vectors (SHA-1, 8 digits there; the last 6 digits match ours).
func TestTOTPRFCVectors(t *testing.T) {
	secret := b32.EncodeToString([]byte("12345678901234567890"))
	for unix, want := range map[int64]string{59: "287082", 1111111109: "081804", 1234567890: "005924", 2000000000: "279037"} {
		got, err := TOTPCode(secret, unix/30)
		if err != nil || got != want {
			t.Errorf("t=%d: got %q (%v), want %q", unix, got, err, want)
		}
	}
}

func TestMatchTOTPWindowAndReplay(t *testing.T) {
	secret := NewTOTPSecret()
	now := time.Unix(1_700_000_000, 0)

	cur := TOTPStep(now)
	for _, d := range []int64{-1, 0, 1} {
		code, _ := TOTPCode(secret, cur+d)
		if step, ok := MatchTOTP(secret, code, now); !ok || step != cur+d {
			t.Errorf("offset %d: step=%d ok=%v", d, step, ok)
		}
	}

	far, _ := TOTPCode(secret, cur+2)
	if _, ok := MatchTOTP(secret, far, now); ok {
		t.Error("accepted a code two steps ahead")
	}

	if _, ok := MatchTOTP(secret, "12345", now); ok {
		t.Error("accepted a short code")
	}
}

func TestSealerRoundTripAndTamper(t *testing.T) {
	s := NewSealer([]byte("pepper"))

	sealed, _ := s.Seal("JBSWY3DPEHPK3PXP")
	if strings.Contains(sealed, "JBSWY3DP") {
		t.Fatal("secret visible in sealed value")
	}

	if got, err := s.Open(sealed); err != nil || got != "JBSWY3DPEHPK3PXP" {
		t.Fatalf("open: %q %v", got, err)
	}

	if _, err := NewSealer([]byte("other")).Open(sealed); err == nil {
		t.Fatal("opened with a different key")
	}

	if _, err := s.Open(sealed[:len(sealed)-2] + "AA"); err == nil {
		t.Fatal("opened a tampered value")
	}
}

func TestRecoveryCodes(t *testing.T) {
	codes := NewRecoveryCodes(10)

	seen := map[string]bool{}
	for _, c := range codes {
		if len(c) != 11 || c[5] != '-' || seen[c] {
			t.Fatalf("bad or duplicate code %q", c)
		}

		seen[c] = true
		if NormalizeRecoveryCode(strings.ToUpper(c)) != strings.ReplaceAll(c, "-", "") {
			t.Fatalf("normalize %q", c)
		}
	}
}
