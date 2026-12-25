package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/harehare/marquire/client"
)

func backupCmd(args []string) error {
	if len(args) < 2 {
		return errors.New("usage: marquire backup ls <db> | create <db> | restore <db> <backup-id> <new-name> | download <db> <backup-id> [-o file.tar.gz] | rm <db> <backup-id> | policy <db> [-every 24h -keep 7 | -off]")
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
		if asJSON {
			return writeJSON(bs)
		}
		w := newTable("no backups yet: marquire backup create <db>")
		fmt.Fprintln(w, "ID\tKIND\tSTATE\tSIZE\tCREATED")

		for _, b := range bs {
			fprintf(w, "%s\t%s\t%s\t%s\t%s\n", b.ID, b.Kind, b.State, humanBytes(b.Bytes), when(b.CreateTime))
		}

		return w.Flush()
	case "create":
		return done(c.CreateBackup(ctx, d.ID), "backed up %s", d.Name)
	case "rm":
		if len(args) != 3 {
			return errors.New("usage: marquire backup rm <db> <backup-id>")
		}

		return done(c.DeleteBackup(ctx, args[2]), "deleted the backup")
	case "policy":
		return backupPolicy(ctx, c, d.ID, args[2:])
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
		fprintf(os.Stderr, "wrote %s (%s). Restore with: mq-db restore --from <unpacked dir> --output store.mq-db\n", name, humanBytes(n))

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

// backupPolicy shows when a database is backed up by itself, or changes it.
func backupPolicy(ctx context.Context, c *client.Client, dbID string, args []string) error {
	fs := newFlags("backup policy")
	every := fs.Duration("every", 0, "back up this often (1h to 720h)")
	keep := fs.Int("keep", 0, "how many scheduled backups to keep")
	off := fs.Bool("off", false, "stop backing up by itself")

	if err := fs.Parse(args); err != nil || fs.NArg() != 0 || (*every > 0) != (*keep > 0) || (*off && *every > 0) {
		return errors.New("usage: marquire backup policy <db> [-every 24h -keep 7 | -off]")
	}

	p, err := c.GetBackupPolicy(ctx, dbID)
	if err != nil {
		return err
	}

	switch {
	case *off:
		p.Enabled = false
		// A policy never set has no interval or count, which the service does not take.
		p.IntervalSeconds, p.Retain = max(p.IntervalSeconds, 3600), max(p.Retain, 1)

		return done(c.SetBackupPolicy(ctx, dbID, p), "it is no longer backed up by itself")
	case *every > 0:
		return done(c.SetBackupPolicy(ctx, dbID, client.BackupPolicy{Enabled: true, IntervalSeconds: int64(every.Seconds()), Retain: *keep}), "it is backed up every %s, keeping %d", *every, *keep)
	}

	if !p.Enabled {
		say("off")
		return nil
	}
	printf("every %s, keeping %d\n", time.Duration(p.IntervalSeconds)*time.Second, p.Retain)

	return nil
}
