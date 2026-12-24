package backupstore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"time"
)

// rclone reaches whatever rclone can (Azure Blob, SFTP, Google Drive and many more) by running
// the rclone on this host. The URL is rclone:remote:path, with remotes set up by `rclone config`
// or RCLONE_CONFIG_* variables.
type rclone struct{ bin, root string }

func (r rclone) path(key string) string {
	if strings.HasSuffix(r.root, ":") || strings.HasSuffix(r.root, "/") {
		return r.root + key
	}

	return r.root + "/" + key
}

func (r rclone) run(ctx context.Context, stdin io.Reader, stdout io.Writer, args ...string) error {
	cmd := exec.CommandContext(ctx, r.bin, args...)
	var errs bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, &errs
	err := cmd.Run()

	var exit *exec.ExitError
	if errors.As(err, &exit) && (exit.ExitCode() == 3 || exit.ExitCode() == 4) { // directory or file not found
		return ErrNotFound
	}

	if err != nil {
		msg := strings.TrimSpace(errs.String())
		if len(msg) > 500 {
			msg = msg[len(msg)-500:]
		}

		return fmt.Errorf("rclone %s: %w: %s", args[0], err, msg)
	}

	return nil
}

// incoming marks an object that is still being sent in place of one that is there.
const incoming = ".marquire-incoming"

func (r rclone) Put(ctx context.Context, key string, src io.Reader, size int64) error {
	// --size tells rclone what to expect, so a short read fails and is not stored.
	send := func(key string) error {
		return r.run(ctx, io.LimitReader(src, size), nil, "rcat", "--size", fmt.Sprint(size), "--", r.path(key))
	}

	err := r.run(ctx, nil, io.Discard, "lsjson", "--stat", "--", r.path(key))
	if errors.Is(err, ErrNotFound) {
		return send(key)
	} else if err != nil {
		return err
	}

	// On some remotes (a disk, SFTP) a send that fails takes the object it was replacing with it: a
	// backup's log is replaced as it grows, so the copy must stay until the new one is whole.
	if err := send(key + incoming); err != nil {
		// Even when it was ctx that ended the send.
		clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		_ = r.run(clean, nil, nil, "deletefile", "--", r.path(key+incoming))

		return err
	}

	return r.run(ctx, nil, nil, "moveto", "--ignore-times", "--", r.path(key+incoming), r.path(key))
}

// Get downloads to a temporary file first: rclone reports a missing object only when it ends.
func (r rclone) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	f, err := os.CreateTemp("", "marquire-get-*")
	if err != nil {
		return nil, err
	}

	_ = os.Remove(f.Name()) // the open file is all that is needed
	if err := r.run(ctx, nil, f, "cat", "--", r.path(key)); err != nil {
		f.Close()
		return nil, err
	}

	if _, err := f.Seek(0, io.SeekStart); err != nil {
		f.Close()
		return nil, err
	}

	return f, nil
}

func (r rclone) List(ctx context.Context, prefix string) ([]string, error) {
	var out bytes.Buffer

	err := r.run(ctx, nil, &out, "lsjson", "--recursive", "--files-only", "--", r.path(prefix))
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}

	if err != nil {
		return nil, err
	}

	var files []struct{ Path string }
	if err := json.Unmarshal(out.Bytes(), &files); err != nil {
		return nil, fmt.Errorf("rclone lsjson: %w", err)
	}

	keys := make([]string, 0, len(files))
	for _, f := range files {
		if !strings.HasSuffix(f.Path, incoming) {
			keys = append(keys, prefix+f.Path)
		}
	}

	return keys, nil
}

func (r rclone) Delete(ctx context.Context, key string) error {
	for _, k := range []string{key + incoming, key} { // the first is there only if a Put was cut off
		if err := r.run(ctx, nil, nil, "deletefile", "--", r.path(k)); err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
	}

	return nil
}

func init() {
	Register("rclone", func(u *url.URL) (Store, error) {
		root := opaqueOrPath(u)
		if root == "" {
			return nil, errors.New("rclone: needs a remote and a path, as in rclone:azure:backups/marquire")
		}

		bin, err := exec.LookPath("rclone")
		if err != nil {
			return nil, errors.New("rclone: the rclone command is not on PATH")
		}

		return rclone{bin: bin, root: root}, nil
	})
}
