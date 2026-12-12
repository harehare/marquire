package backupstore_test

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/harehare/marquire/internal/backupstore"
)

// suite is what every destination must do.
func suite(t *testing.T, url string) {
	t.Helper()
	ctx := context.Background()

	s, err := backupstore.Open(url)
	if err != nil {
		t.Fatal(err)
	}
	put := func(k, v string) {
		t.Helper()

		if err := s.Put(ctx, k, strings.NewReader(v+"IGNORED"), int64(len(v))); err != nil {
			t.Fatal(err)
		}
	}
	get := func(k string) (string, error) {
		r, err := s.Get(ctx, k)
		if err != nil {
			return "", err
		}
		defer r.Close()
		b, err := io.ReadAll(r)

		return string(b), err
	}

	if keys, err := s.List(ctx, "db/none/"); err != nil || len(keys) != 0 {
		t.Fatalf("listing nothing: %v %v", keys, err)
	}

	if _, err := get("db/b/missing"); !errors.Is(err, backupstore.ErrNotFound) {
		t.Fatalf("a missing object: %v", err)
	}
	put("db/b/base", "one")
	put("db/b/wal/log", "log")
	put("db/other/base", "x")
	put("db/b/base", "replaced") // only the given number of bytes are stored

	if v, err := get("db/b/base"); err != nil || v != "replaced" {
		t.Fatalf("%q %v", v, err)
	}
	keys, err := s.List(ctx, "db/b/")
	slices.Sort(keys)

	if err != nil || !slices.Equal(keys, []string{"db/b/base", "db/b/wal/log"}) {
		t.Fatalf("%v %v", keys, err)
	}

	for range 2 { // deleting what is gone succeeds
		if err := s.Delete(ctx, "db/b/base"); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := get("db/b/base"); !errors.Is(err, backupstore.ErrNotFound) {
		t.Fatalf("a deleted object: %v", err)
	}
}

func TestDirectory(t *testing.T) { suite(t, "file:"+t.TempDir()) }

// Runs the real rclone against a local directory, when it is installed.
func TestRclone(t *testing.T) {
	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("rclone is not installed")
	}
	t.Setenv("RCLONE_CONFIG", os.DevNull)
	suite(t, "rclone:"+t.TempDir())
}

// MARQUIRE_TEST_S3_URL names a bucket to test against, with credentials in the environment.
func TestS3(t *testing.T) {
	u := os.Getenv("MARQUIRE_TEST_S3_URL")
	if u == "" {
		t.Skip("MARQUIRE_TEST_S3_URL not set")
	}
	suite(t, u)
}

func TestOpenRefusesWhatItCannotUse(t *testing.T) {
	for _, u := range []string{"ftp://host/x", "file:", "s3:///nobucket", "s3://b?endpoint=nonsense", "s3://key:secret@bucket"} {
		if _, err := backupstore.Open(u); err == nil {
			t.Errorf("%s opened", u)
		} else if strings.Contains(err.Error(), "secret") {
			t.Errorf("the error repeats a credential: %v", err)
		}
	}
}
