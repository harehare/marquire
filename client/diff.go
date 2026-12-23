package client

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
)

// blockHashes lists each document's path with what each of its blocks is, in document order. The
// hash alone is not enough: it covers a block's text, not its properties, where a link's address,
// a heading's level, a code block's language and a task's checkbox are.
const blockHashes = `SELECT d.path AS path, b.block_type AS type, b.content_hash AS hash, b.properties AS properties FROM blocks b JOIN documents d ON d.id = b.document_id ORDER BY d.path, b.pre`

// DocChange is one document that differs between two databases.
type DocChange struct {
	Path string `json:"path"`
	// BlocksBefore and BlocksAfter are the document's block counts (0 where it is absent).
	BlocksBefore int `json:"blocks_before"`
	BlocksAfter  int `json:"blocks_after"`
	// BlocksChanged is how many blocks differ: a rewritten one counts once, as does an added or a
	// removed one, so it is never more than the larger of the two counts.
	BlocksChanged int `json:"blocks_changed"`
}

// Diff is what differs between two databases' documents.
type Diff struct {
	Added     []DocChange `json:"added"`
	Removed   []DocChange `json:"removed"`
	Changed   []DocChange `json:"changed"`
	Unchanged int         `json:"unchanged"`
}

// Empty says whether the two databases hold the same documents.
func (d Diff) Empty() bool { return len(d.Added)+len(d.Removed)+len(d.Changed) == 0 }

// DiffDatabases compares the documents of two databases by their blocks: what a
// branch (after) has changed from the database it was made from (before). It reads both with a
// query each, so it counts as two queries, and wakes both. It sees documents, not other tables.
func (c *Client) DiffDatabases(ctx context.Context, before, after string) (Diff, error) {
	a, err := c.hashes(ctx, before)
	if err != nil {
		return Diff{}, fmt.Errorf("%s: %w", before, err)
	}

	b, err := c.hashes(ctx, after)
	if err != nil {
		return Diff{}, fmt.Errorf("%s: %w", after, err)
	}

	return diffDocs(a, b), nil
}

func (c *Client) hashes(ctx context.Context, dbID string) (map[string][]string, error) {
	raw, err := c.SQL(ctx, dbID, blockHashes)
	if err != nil {
		return nil, err
	}

	var rows []struct {
		Path       string          `json:"path"`
		Type       string          `json:"type"`
		Hash       string          `json:"hash"`
		Properties json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, fmt.Errorf("unexpected answer: %w", err)
	}
	out := map[string][]string{}
	for _, r := range rows {
		out[r.Path] = append(out[r.Path], r.Type+" "+r.Hash+" "+canonicalJSON(r.Properties))
	}

	return out, nil
}

// canonicalJSON writes a block's properties the same way however the database ordered their
// keys. They may come as JSON or as text holding JSON.
func canonicalJSON(raw json.RawMessage) string {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return string(raw)
	}

	if s, ok := v.(string); ok {
		var inner any
		if json.Unmarshal([]byte(s), &inner) == nil {
			v = inner
		}
	}

	b, err := json.Marshal(v)
	if err != nil {
		return string(raw)
	}

	return string(b)
}

func diffDocs(before, after map[string][]string) Diff {
	d := Diff{Added: []DocChange{}, Removed: []DocChange{}, Changed: []DocChange{}}

	for path, hb := range before {
		ha, ok := after[path]
		if !ok {
			d.Removed = append(d.Removed, DocChange{Path: path, BlocksBefore: len(hb), BlocksChanged: len(hb)})
			continue
		}

		if !slices.Equal(hb, ha) {
			// Blocks that only changed places are a change too: a merge publishes the new order.
			n := max(differing(hb, ha), 1)
			d.Changed = append(d.Changed, DocChange{Path: path, BlocksBefore: len(hb), BlocksAfter: len(ha), BlocksChanged: n})
		} else {
			d.Unchanged++
		}
	}

	for path, ha := range after {
		if _, ok := before[path]; !ok {
			d.Added = append(d.Added, DocChange{Path: path, BlocksAfter: len(ha), BlocksChanged: len(ha)})
		}
	}

	for _, l := range [][]DocChange{d.Added, d.Removed, d.Changed} {
		sort.Slice(l, func(i, j int) bool { return l[i].Path < l[j].Path })
	}

	return d
}

// differing counts the blocks that differ between two lists, taken as multisets so that a moved
// block is not counted. A block turned into another is one: the larger of what only a has and
// what only b has.
func differing(a, b []string) int {
	count := map[string]int{}
	for _, h := range a {
		count[h]++
	}

	added, removed := 0, 0

	for _, h := range b {
		if count[h] > 0 {
			count[h]--
		} else {
			added++
		}
	}

	for _, left := range count {
		removed += left
	}

	return max(added, removed)
}
