package client

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
)

// ReadSection returns one section of a document as ReadDocument would: its heading and all below it,
// smaller sections included. section is a SearchHit's Section, such as "deploy/rollback". found is
// false if the document or the section does not exist.
func (c *Client) ReadSection(ctx context.Context, dbID, path, section string) (text string, found bool, err error) {
	id, found, err := c.documentID(ctx, dbID, path)
	if err != nil || !found {
		return "", false, err
	}

	// Besides the headings, whatever may hold a line that looks like one, such as a shell comment.
	raw, err := c.SQL(ctx, dbID, "SELECT block_type, coalesce(properties->>'markdown', content) AS content, depth, pre, post, anchor FROM blocks WHERE document_id = "+strconv.FormatInt(id, 10)+" AND (block_type = 'heading' OR content LIKE '%# %') ORDER BY pre")
	if err != nil {
		return "", false, err
	}

	var blocks []sectionBlock
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return "", false, err
	}

	md, found, err := c.exportMarkdown(ctx, dbID, id, path)
	if err != nil || !found {
		return "", false, err
	}

	text, found = cutSection(md, blocks, section)

	return text, found, nil
}

type sectionBlock struct {
	BlockType string `json:"block_type"`
	Content   string `json:"content"`
	Depth     int    `json:"depth"`
	Pre       int    `json:"pre"`
	Post      int    `json:"post"`
	Anchor    string `json:"anchor"`
}

// cutSection takes a section out of md. It walks the blocks in reading order and finds each after
// the one before it, so that text that only looks like a heading is not taken for one.
func cutSection(md string, blocks []sectionBlock, section string) (string, bool) {
	md = "\n" + md
	at, start, post := 0, -1, 0

	for _, b := range blocks {
		switch b.BlockType {
		case "blockquote", "list", "table_cell", "definition", "footnote":
			continue // written behind a mark, so its text cannot look like a heading
		}
		heading := b.BlockType == "heading"

		line := b.Content
		if heading {
			line = strings.Repeat("#", b.Depth) + " " + b.Content
		}

		i := strings.Index(md[at:], "\n"+line+"\n")
		if i < 0 {
			if heading {
				return "", false // the document changed between the two queries
			}

			continue
		}

		switch {
		case heading && start >= 0 && b.Pre > post:
			return strings.TrimSpace(md[start:at+i]) + "\n", true
		case heading && start < 0 && b.Anchor == section:
			start, post = at+i, b.Post
		}
		at += i + len(line) + 1 // the newline after it may begin the next
	}

	if start < 0 {
		return "", false
	}

	return strings.TrimSpace(md[start:]) + "\n", true
}
