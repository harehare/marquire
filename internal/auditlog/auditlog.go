// Package auditlog verifies the hash-chained audit log and anchors its head elsewhere.
//
// The chain proves that no entry in the middle was changed, removed or reordered. It cannot
// prove that the newest entries were not cut off: for that, record the head somewhere the
// database administrator cannot write (Anchor appends it to a file you ship off the machine)
// and check against it (Verify with the same file).
package auditlog

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/harehare/marquire/internal/store"
)

// Result is what Verify found.
type Result struct {
	Entries  int64
	HeadSeq  int64
	HeadHash string
	Anchors  int // anchors from the file that were checked
	// Pruned is the last entry that retention removed, 0 if none. The log is checked from there on.
	Pruned int64
}

const page = 500

// Verify walks the whole chain. With anchorFile, every anchor in it must match the entry at its
// sequence number, and no anchor may point past the end of the log.
func Verify(ctx context.Context, st store.Store, anchorFile string) (Result, error) {
	var res Result
	var prev string
	seen := map[int64]string{}

	anchors, err := readAnchors(anchorFile)
	if err != nil {
		return res, err
	}

	startSeq, startHash, err := st.AuditStart(ctx)
	if err != nil {
		return res, err
	}
	res.Pruned, res.HeadSeq, prev = startSeq, startSeq, startHash
	recorded := "" // what the newest record of a prune says

	if startSeq > 0 {
		seen[startSeq] = startHash
	}

	for {
		batch, err := st.ListAudit(ctx, res.HeadSeq, page)
		if err != nil {
			return res, err
		}

		if len(batch) == 0 {
			break
		}

		if prev, err = store.VerifyAudit(prev, res.HeadSeq, batch); err != nil {
			return res, err
		}

		for _, e := range batch {
			if e.Action == store.AuditLogPrune {
				recorded = e.Detail
			}

			if _, ok := anchors[e.Seq]; ok {
				seen[e.Seq] = e.Hash
			}
		}
		res.Entries += int64(len(batch))
		res.HeadSeq, res.HeadHash = batch[len(batch)-1].Seq, prev
	}

	// Whoever cuts the start off by hand can move it too, but not without a record in the chain,
	// which the next anchor would show to be forged.
	if startSeq > 0 && recorded != store.PruneNote(startSeq, startHash) {
		return res, fmt.Errorf("audit log: it starts after entry %d, and no record of a prune says so", startSeq)
	}

	for seq, want := range anchors {
		if seq < startSeq {
			continue // its entry is past retention
		}

		got, ok := seen[seq]
		switch {
		case !ok:
			return res, fmt.Errorf("audit log: anchored entry %d is missing: the log was truncated", seq)
		case got != want:
			return res, fmt.Errorf("audit log: entry %d differs from its anchor: the log was rewritten", seq)
		}
		res.Anchors++
	}

	return res, nil
}

// Anchor appends "<time> <seq> <hash>" for the current head to file.
func Anchor(ctx context.Context, st store.Store, file string, now time.Time) (Result, error) {
	check := file
	if _, err := os.Stat(file); os.IsNotExist(err) {
		check = "" // the first anchor
	}

	res, err := Verify(ctx, st, check)
	if err != nil {
		return res, fmt.Errorf("refusing to anchor a log that does not verify: %w", err)
	}

	if res.Entries == 0 {
		return res, fmt.Errorf("the audit log is empty")
	}

	f, err := os.OpenFile(file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return res, err
	}
	defer f.Close()
	_, err = fmt.Fprintf(f, "%s %d %s\n", now.UTC().Format(time.RFC3339), res.HeadSeq, res.HeadHash)

	return res, err
}

func readAnchors(file string) (map[int64]string, error) {
	out := map[int64]string{}
	if file == "" {
		return out, nil
	}

	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) != 3 {
			continue
		}

		seq, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("anchor file: bad line %q", sc.Text())
		}
		out[seq] = fields[2]
	}

	return out, sc.Err()
}
