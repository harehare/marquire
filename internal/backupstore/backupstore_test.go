package backupstore_test

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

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
// Without it rclone, when it is installed, serves one.
func TestS3(t *testing.T) {
	u := os.Getenv("MARQUIRE_TEST_S3_URL")
	if u == "" {
		u = serveS3(t, "right-secret")
	}
	suite(t, u)
}

// A destination that refuses us is an error, never a backup that looks missing: a restore would
// otherwise say there is nothing to restore.
func TestS3RefusedIsNotMissing(t *testing.T) {
	u := serveS3(t, "right-secret")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "wrong-secret")

	s, err := backupstore.Open(u)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	if _, err := s.Get(ctx, "a"); err == nil || errors.Is(err, backupstore.ErrNotFound) {
		t.Errorf("get: %v", err)
	}

	if _, err := s.List(ctx, "a/"); err == nil {
		t.Error("list: no error")
	}

	if err := s.Put(ctx, "a", strings.NewReader("x"), 1); err == nil {
		t.Error("put: no error")
	}
}

// serveS3 is a bucket on this machine, with the credentials for it in the environment.
func serveS3(t *testing.T, secret string) string {
	t.Helper()

	bin, err := exec.LookPath("rclone")
	if err != nil {
		t.Skip("rclone is not installed, and MARQUIRE_TEST_S3_URL is not set")
	}
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "backups"), 0o700); err != nil {
		t.Fatal(err)
	}

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()

	cmd := exec.Command(bin, "serve", "s3", "--addr", addr, "--auth-key", "tester,"+secret, dir)
	cmd.Env = append(os.Environ(), "RCLONE_CONFIG="+os.DevNull)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	t.Setenv("AWS_ACCESS_KEY_ID", "tester")
	t.Setenv("AWS_SECRET_ACCESS_KEY", secret)

	for end := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if c, err := net.Dial("tcp", addr); err == nil {
			c.Close()
			break
		}

		if time.Now().After(end) {
			t.Skip("this rclone cannot serve S3")
		}
	}

	return "s3://backups/some/prefix?region=us-east-1&endpoint=http://" + addr
}

// An object that ends early is not stored, and what was there before stays.
func TestAShortReadIsNotStored(t *testing.T) {
	urls := map[string]string{"file": "file:" + t.TempDir()}
	if _, err := exec.LookPath("rclone"); err == nil {
		t.Setenv("RCLONE_CONFIG", os.DevNull)
		urls["rclone"], urls["s3"] = "rclone:"+t.TempDir(), serveS3(t, "right-secret")
	}

	for name, u := range urls {
		t.Run(name, func(t *testing.T) {
			s, err := backupstore.Open(u)
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()

			if err := s.Put(ctx, "db/base", strings.NewReader("whole"), 5); err != nil {
				t.Fatal(err)
			}

			if err := s.Put(ctx, "db/base", strings.NewReader("part"), 400); err == nil {
				t.Error("a short read was taken for the whole")
			}

			r, err := s.Get(ctx, "db/base")
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()

			if b, err := io.ReadAll(r); err != nil || string(b) != "whole" {
				t.Errorf("%q %v", b, err)
			}
		})
	}
}

// A key from elsewhere must not lead out of the directory.
func TestDirectoryRefusesKeysThatLeaveIt(t *testing.T) {
	s, err := backupstore.Open("file:" + t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	for _, k := range []string{"../x", "/etc/passwd", "a/../../x"} {
		if err := s.Put(ctx, k, strings.NewReader("x"), 1); err == nil {
			t.Errorf("put %s", k)
		}

		if _, err := s.Get(ctx, k); err == nil || errors.Is(err, backupstore.ErrNotFound) {
			t.Errorf("get %s: %v", k, err)
		}

		if err := s.Delete(ctx, k); err == nil {
			t.Errorf("delete %s", k)
		}
	}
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
