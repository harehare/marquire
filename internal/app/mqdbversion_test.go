package app_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/harehare/marquire/internal/app"
)

func TestMqdbVersionCheck(t *testing.T) {
	for v, ok := range map[string]bool{"0.5.0": true, "0.5.1": true, "0.10.0": true, "1.0.0": true, "v0.5.1": true, "0.6.0-rc1": true, "0.4.2": false, "0.4.99": false, "0.0.1": false, "": false, "latest": false, "0.5": false} {
		err := app.CheckMqdbVersion(v)
		if (err == nil) != ok {
			t.Errorf("%q: err = %v, want ok = %v", v, err, ok)
		}
	}

	if err := app.CheckMqdbVersion("0.4.2"); !strings.Contains(err.Error(), "0.4.2") || !strings.Contains(err.Error(), app.MinMqdbVersion) || !strings.Contains(err.Error(), "MARQUIRE_MQDB_BIN") {
		t.Errorf("the message should name both versions and the fix: %v", err)
	}
}

func TestBinariesRefusesAnOldMqdb(t *testing.T) {
	old := filepath.Join(t.TempDir(), "mq-db")
	if err := os.WriteFile(old, []byte("#!/bin/sh\necho 'mq-db 0.4.2'\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	if _, err := app.Binaries(old); err == nil || !strings.Contains(err.Error(), "too old") {
		t.Fatalf("%v", err)
	}
	cur := filepath.Join(t.TempDir(), "mq-db")

	_ = os.WriteFile(cur, []byte("#!/bin/sh\necho 'mq-db 0.5.0'\n"), 0o755)
	if m, err := app.Binaries(cur); err != nil || m["0.5.0"] != cur {
		t.Fatalf("%v %v", m, err)
	}
}
