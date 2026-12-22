package main

import (
	"errors"
	"fmt"
	"os"
	"text/tabwriter"
	"time"
)

func backupCmd(args []string) error {
	if len(args) < 2 {
		return errors.New("usage: marquire backup ls <db> | create <db> | restore <db> <backup-id> <new-name> | download <db> <backup-id> [-o file.tar.gz]")
	}

	c, err := api()
	if err != nil {
		return err
	}

	ctx, cancel := ctxTimeout(30 * time.Minute)
	defer cancel()

	d, err := c.FindDatabase(ctx, args[1])
	if err != nil {
		return err
	}

	switch args[0] {
	case "ls":
		bs, err := c.ListBackups(ctx, d.ID)
		if err != nil {
			return err
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "ID\tKIND\tSTATE\tBYTES\tCREATED")

		for _, b := range bs {
			fprintf(w, "%s\t%s\t%s\t%d\t%s\n", b.ID, b.Kind, b.State, b.Bytes, b.CreateTime)
		}

		return w.Flush()
	case "create":
		return c.CreateBackup(ctx, d.ID)
	case "download":
		fs := newFlags("backup download")

		outPath := fs.String("o", "", "write to this file (default: backup-<id>.tar.gz)")
		if err := fs.Parse(reorder(args[2:], "o")); err != nil || fs.NArg() != 1 {
			return errors.New("usage: marquire backup download <db> <backup-id> [-o file.tar.gz]")
		}
		id := fs.Arg(0)

		name := *outPath
		if name == "" {
			name = "backup-" + id + ".tar.gz"
		}
		fmt.Fprintln(os.Stderr, "asking the agent for a copy...")

		if _, err := c.ExportBackup(ctx, id); err != nil {
			return err
		}

		f, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}

		n, err := c.DownloadBackup(ctx, id, f)
		if cerr := f.Close(); err == nil {
			err = cerr
		}

		if err != nil {
			_ = os.Remove(name)
			return err
		}
		fprintf(os.Stderr, "wrote %s (%d bytes). Restore with: mq-db restore --from <unpacked dir> --output store.mq-db\n", name, n)

		return nil
	case "restore":
		if len(args) != 4 {
			return errors.New("usage: marquire backup restore <db> <backup-id> <new-name>")
		}

		nd, err := c.Restore(ctx, d.ID, args[2], args[3])
		if err != nil {
			return err
		}
		say(nd.ID)

		return nil
	}

	return fmt.Errorf("unknown backup command %q", args[0])
}
