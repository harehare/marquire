package client

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// DiffLine is one line of a document's diff. Op is "-" (only before), "+" (only after) or " ".
type DiffLine struct {
	Op   string `json:"op"`
	Text string `json:"text"`
}

// DocumentDiff is how one document differs between two databases.
type DocumentDiff struct {
	Path string `json:"path"`
	// Lines compares the two as Markdown, all of them, unchanged ones included.
	Lines []DiffLine `json:"lines"`
	// Links are the links and images that were added or removed. The Markdown a document is read
	// back as does not have their addresses, so Lines cannot show them.
	Links []DiffLine `json:"links"`
}

// DiffDocument compares one document of two databases, before and after. A database that does not
// have it counts as holding an empty one. It reads each with up to three queries.
func (c *Client) DiffDocument(ctx context.Context, before, after, path string) (DocumentDiff, error) {
	type side struct {
		lines, links []string
		found        bool
	}
	read := func(dbID string) (side, error) {
		var s side

		text, found, err := c.ReadDocument(ctx, dbID, path)
		if err != nil || !found {
			return s, err
		}
		s.found, s.lines = true, splitLines(text)
		s.links, err = c.links(ctx, dbID, path)

		return s, err
	}

	a, err := read(before)
	if err != nil {
		return DocumentDiff{}, fmt.Errorf("%s: %w", before, err)
	}

	b, err := read(after)
	if err != nil {
		return DocumentDiff{}, fmt.Errorf("%s: %w", after, err)
	}

	if !a.found && !b.found {
		return DocumentDiff{}, fmt.Errorf("neither has a document at %q", path)
	}

	return DocumentDiff{Path: path, Lines: diffLines(a.lines, b.lines), Links: onlyChanged(diffLines(a.links, b.links))}, nil
}

// DiffText compares two texts line by line.
func DiffText(before, after string) []DiffLine {
	return diffLines(splitLines(before), splitLines(after))
}

// links lists a document's links and images, in order, one description each.
func (c *Client) links(ctx context.Context, dbID, path string) ([]string, error) {
	raw, err := c.SQL(ctx, dbID, "SELECT b.properties AS properties FROM blocks b JOIN documents d ON d.id = b.document_id WHERE d.path = "+sqlString(path)+" ORDER BY b.pre")
	if err != nil {
		return nil, err
	}

	var rows []struct {
		Properties json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, fmt.Errorf("unexpected answer: %w", err)
	}
	var out []string

	for _, r := range rows {
		// Each is [kind, address, text, title].
		var p struct {
			Links [][]string `json:"links"`
		}
		if json.Unmarshal([]byte(canonicalJSON(r.Properties)), &p) != nil {
			continue
		}

		for _, l := range p.Links {
			if len(l) < 4 {
				continue
			}
			s := fmt.Sprintf("%s %q -> %s", l[0], l[2], l[1])
			if l[3] != "" {
				s += fmt.Sprintf(" %q", l[3])
			}
			out = append(out, s)
		}
	}

	return out, nil
}

func splitLines(s string) []string {
	s = strings.TrimSuffix(s, "\n")
	if s == "" {
		return nil
	}

	return strings.Split(s, "\n")
}

func onlyChanged(l []DiffLine) []DiffLine {
	return slices.DeleteFunc(l, func(x DiffLine) bool { return x.Op == " " })
}

// maxAligned bounds the work of aligning what is between the common start and end of two
// documents. Past it, that part is shown as all removed and all added.
const maxAligned = 4_000_000

// diffLines aligns two lists by their longest common subsequence.
func diffLines(a, b []string) []DiffLine {
	out := []DiffLine{}
	add := func(op string, lines []string) {
		for _, l := range lines {
			out = append(out, DiffLine{op, l})
		}
	}

	start := 0
	for start < len(a) && start < len(b) && a[start] == b[start] {
		start++
	}
	end := 0

	for end < len(a)-start && end < len(b)-start && a[len(a)-1-end] == b[len(b)-1-end] {
		end++
	}
	add(" ", a[:start])
	x, y := a[start:len(a)-end], b[start:len(b)-end]

	if len(x)*len(y) > maxAligned {
		add("-", x)
		add("+", y)
	} else {
		// common[i][j] is how long the common subsequence of x[i:] and y[j:] is.
		common := make([][]int32, len(x)+1)
		for i := range common {
			common[i] = make([]int32, len(y)+1)
		}

		for i := len(x) - 1; i >= 0; i-- {
			for j := len(y) - 1; j >= 0; j-- {
				if x[i] == y[j] {
					common[i][j] = common[i+1][j+1] + 1
				} else {
					common[i][j] = max(common[i+1][j], common[i][j+1])
				}
			}
		}
		i, j := 0, 0

		for i < len(x) || j < len(y) {
			switch {
			case i < len(x) && j < len(y) && x[i] == y[j]:
				add(" ", x[i:i+1])
				i++
				j++
			case i < len(x) && (j == len(y) || common[i+1][j] >= common[i][j+1]):
				add("-", x[i:i+1])
				i++
			default:
				add("+", y[j:j+1])
				j++
			}
		}
	}
	add(" ", a[len(a)-end:])

	return out
}
