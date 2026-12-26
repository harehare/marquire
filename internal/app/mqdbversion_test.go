package app_test

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/harehare/marquire/internal/app"
)

func TestMqdbVersionCheck(t *testing.T) {
	for v, ok := range map[string]bool{"0.4.2": true, "0.5.0": true, "v0.5.1": true, "0.6.0-rc1": true, "1.0.0": true, "": false, "latest": false, "0.5": false} {
		err := app.CheckMqdbVersion(v)
		if (err == nil) != ok {
			t.Errorf("%q: err = %v, want ok = %v", v, err, ok)
		}
	}
}

func TestBinariesAcceptsAnOlderMqdb(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "mq-db")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho 'mq-db 0.4.2'\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	if m, err := app.Binaries(bin); err != nil || m["0.4.2"] != bin {
		t.Fatalf("%v %v", m, err)
	}
}

func TestAnOlderMqdbIsWarnedAbout(t *testing.T) {
	for v, want := range map[string]bool{"0.4.2": true, "0.5.0": false, "0.10.0": false, "1.0.0": false} {
		var out bytes.Buffer
		app.WarnOldMqdb(slog.New(slog.NewTextHandler(&out, nil)), map[string]string{v: "mq-db"})

		if got := out.Len() > 0; got != want {
			t.Errorf("%s: warned = %v, want %v", v, got, want)
		}
	}
}
