package main

import (
	"bytes"
	"encoding/json"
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

func TestJSONOutput(t *testing.T) {
	args := []string{"ls", "--json"}
	if got := takeJSONFlag("db", args); !asJSON || len(got) != 1 || got[0] != "ls" {
		t.Fatalf("args = %v, asJSON = %v", got, asJSON)
	}
	asJSON = false

	if got := takeJSONFlag("upload", args); asJSON || len(got) != 2 {
		t.Fatalf("upload: %v", got)
	}

	if got := escapeControls("\"a\u009b\u202e\"\n"); got != "\"a\\u009b\\u202e\"\n" {
		t.Fatalf("got %q", got)
	}
}

func TestParamValue(t *testing.T) {
	for in, want := range map[string]any{"1": json.Number("1"), "12345678901234567890": json.Number("12345678901234567890"),
		"true": true, "null": nil, "a b": "a b", "1 2": "1 2", `"x"`: `"x"`, "[1]": "[1]", "": "", "007": "007"} {
		if got := paramValue(in); got != want {
			t.Errorf("paramValue(%q) = %#v, want %#v", in, got, want)
		}
	}
}
