package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPrintedTextCannotDriveTheTerminal(t *testing.T) {
	var b bytes.Buffer
	type name string
	fprintf(&b, "%s|%s|%d|%s", "a\x1b[2J\r\nb", name("x\u202ey\u009b"), 3, time.Second)

	if got, want := b.String(), "a [2J  b|xy |3|1s"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	if got := cleanLines("é\x07\n日本"); got != "é \n日本" {
		t.Fatalf("got %q", got)
	}
}

func TestSavedTokenStaysWithItsService(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(p, []byte(`{"url":"https://a.example","token":"saved"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MARQUIRE_CONFIG", p)
	t.Setenv("MARQUIRE_TOKEN", "")

	for url, token := range map[string]string{"": "saved", "https://a.example/": "saved", "https://b.example": ""} {
		t.Setenv("MARQUIRE_URL", url)
		if got := loadConfig().Token; got != token {
			t.Errorf("MARQUIRE_URL=%q: token %q, want %q", url, got, token)
		}
	}
	t.Setenv("MARQUIRE_URL", "https://b.example")
	t.Setenv("MARQUIRE_TOKEN", "given")

	if got := loadConfig().Token; got != "given" {
		t.Errorf("token = %q", got)
	}
}
