package client

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// PutDocument creates or replaces a document.
func (c *Client) PutDocument(ctx context.Context, dbID, path, content string) error {
	return c.retried(ctx, "PUT", "/v1/databases/"+dbID+"/documents", map[string]string{"path": path, "content": content})
}

// retried sends a request that may be sent twice, again while the service says to come back.
func (c *Client) retried(ctx context.Context, method, target string, body any) error {
	return c.retriedInto(ctx, method, target, body, nil)
}

func (c *Client) retriedInto(ctx context.Context, method, target string, body, out any) error {
	var err error
	for i := 0; i < 6; i++ {
		_, err = c.do(ctx, method, target, body, nil, out)

		var e *Error
		if !errors.As(err, &e) || !retryable(e.Status) {
			return err
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(max(e.RetryAfter, 1)) * time.Second):
		}
	}

	return err
}

// ImportOptions shape an import. Strip drops that many leading directories from every path (the
// folder a repository archive wraps everything in); Prefix is put in front of every path.
type ImportOptions struct {
	Strip  int
	Prefix string
}

// ImportIssue is a file that was not imported, and why.
type ImportIssue struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// ImportResult says what an import did. Skipped files were refused before upload (unsafe path,
// too large, not UTF-8); failed files were refused by the database. The lists are cut at 100
// entries, the counts are complete.
type ImportResult struct {
	Imported     int           `json:"imported"`
	Ignored      int           `json:"ignored"`
	Skipped      []ImportIssue `json:"skipped"`
	Failed       []ImportIssue `json:"failed"`
	SkippedCount int           `json:"skipped_count"`
	FailedCount  int           `json:"failed_count"`
	// Truncated means the import stopped at the service's limit (5000 files or 128 MiB unpacked).
	Truncated bool `json:"truncated"`
}

// Import uploads a zip or tar.gz archive (up to 32 MiB) and puts every Markdown file in it into
// the database as a document, keeping its path. One bad file does not stop the others.
func (c *Client) Import(ctx context.Context, dbID string, archive io.Reader, opt ImportOptions) (ImportResult, error) {
	q := url.Values{}
	if opt.Strip > 0 {
		q.Set("strip", strconv.Itoa(opt.Strip))
	}

	if opt.Prefix != "" {
		q.Set("prefix", opt.Prefix)
	}

	path := "/v1/databases/" + dbID + "/import"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	var res ImportResult
	_, err := c.do(ctx, "POST", path, archive, map[string]string{"Content-Type": "application/gzip"}, &res)

	return res, err
}

// File is a document to import.
type File struct {
	Path    string
	Content []byte
}

// ImportFiles packs files into a tar.gz and imports them with one request. Keep a batch under
// about 4000 files and 24 MiB; ImportFilesBatched does that for you.
func (c *Client) ImportFiles(ctx context.Context, dbID string, files []File) (ImportResult, error) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)

	tw := tar.NewWriter(gz)
	for _, f := range files {
		if err := tw.WriteHeader(&tar.Header{Name: f.Path, Typeflag: tar.TypeReg, Size: int64(len(f.Content)), Mode: 0o644}); err != nil {
			return ImportResult{}, err
		}

		if _, err := tw.Write(f.Content); err != nil {
			return ImportResult{}, err
		}
	}

	if err := tw.Close(); err != nil {
		return ImportResult{}, err
	}

	if err := gz.Close(); err != nil {
		return ImportResult{}, err
	}

	return c.Import(ctx, dbID, &buf, ImportOptions{})
}

// ImportFilesBatched imports any number of files in as many requests as needed and adds the
// results up. progress, if not nil, is called after each batch with the files done so far.
func (c *Client) ImportFilesBatched(ctx context.Context, dbID string, next func() (File, bool, error), progress func(done int)) (ImportResult, error) {
	const maxFiles, maxBytes = 1000, 16 << 20
	var total ImportResult
	var batch []File
	size, done := 0, 0
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}

		r, err := c.ImportFiles(ctx, dbID, batch)
		if err != nil {
			return err
		}
		total.Imported += r.Imported
		total.Ignored += r.Ignored
		total.SkippedCount += r.SkippedCount
		total.FailedCount += r.FailedCount
		total.Skipped = append(total.Skipped, r.Skipped...)
		total.Failed = append(total.Failed, r.Failed...)
		total.Truncated = total.Truncated || r.Truncated
		done += len(batch)
		batch, size = nil, 0

		if progress != nil {
			progress(done)
		}

		return nil
	}

	for {
		f, ok, err := next()
		if err != nil {
			return total, err
		}

		if !ok {
			return total, flush()
		}

		if len(batch) >= maxFiles || size+len(f.Content) > maxBytes {
			if err := flush(); err != nil {
				return total, err
			}
		}
		batch, size = append(batch, f), size+len(f.Content)
	}
}

// sqlString quotes s as a SQL string literal.
func sqlString(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// likePrefix is a LIKE pattern that matches paths starting with prefix, whatever characters it holds.
func likePrefix(prefix string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return sqlString(r.Replace(prefix) + "%")
}

// DocumentInfo describes one document.
type DocumentInfo struct {
	Path  string `json:"path"`
	Title string `json:"title"`
	Tags  string `json:"tags"`
}

// ListDocuments returns documents whose path starts with prefix (empty for all), ordered by path.
// limit is capped at 1000 and defaults to 100; after, if not empty, returns only paths after it,
// which is how to page through more.
func (c *Client) ListDocuments(ctx context.Context, dbID, prefix, after string, limit int) ([]DocumentInfo, error) {
	if limit <= 0 {
		limit = 100
	}
	limit = min(limit, 1000)

	q := "SELECT path, title, tags FROM documents WHERE path LIKE " + likePrefix(prefix) + ` ESCAPE '\'`
	if after != "" {
		q += " AND path > " + sqlString(after)
	}
	q += " ORDER BY path LIMIT " + strconv.Itoa(limit)

	raw, err := c.SQL(ctx, dbID, q)
	if err != nil {
		return nil, err
	}
	var out []DocumentInfo

	return out, json.Unmarshal(raw, &out)
}

// SearchHit is a block that matched a full-text search.
type SearchHit struct {
	Path string `json:"path"`
	// Section is where in the document the block is: the slugs of the headings above it, such as
	// "deploy/rollback", which ReadSection takes. It is empty above the first heading.
	Section   string `json:"section"`
	BlockType string `json:"block_type"`
	Content   string `json:"content"`
}

// SearchedDatabase is what one database of several had.
type SearchedDatabase struct {
	ID    string      `json:"database_id"`
	Name  string      `json:"name"`
	Items []SearchHit `json:"items"`
}

// UnsearchedDatabase is one that was not searched: Reason says why it was skipped, Detail how it failed.
type UnsearchedDatabase struct {
	ID     string `json:"database_id"`
	Name   string `json:"name"`
	Reason string `json:"reason,omitempty"`
	Detail string `json:"detail,omitempty"`
}

// SearchAllResult lists matches by database: scores of different ones do not compare.
type SearchAllResult struct {
	Databases []SearchedDatabase   `json:"databases"`
	Skipped   []UnsearchedDatabase `json:"skipped"`
	Failed    []UnsearchedDatabase `json:"failed"`
}

// SearchAll searches every database the token can use, except branches. One that is not running is
// skipped unless wake is set. Each database searched counts as a query. limit is for each database,
// at most 50, and defaults to 5.
func (c *Client) SearchAll(ctx context.Context, query string, limit int, wake bool) (SearchAllResult, error) {
	if limit <= 0 {
		limit = 5
	}

	var out SearchAllResult
	_, err := c.do(ctx, "POST", "/v1/search", map[string]any{"query": query, "limit": min(limit, 50), "wake": wake}, nil, &out)

	return out, err
}

// Search finds blocks that match a full-text query, best match first. A block that holds the query as
// it is written matches too, which finds the words inside a run of Japanese or Chinese. limit is
// capped at 1000 and defaults to 20.
func (c *Client) Search(ctx context.Context, dbID, query string, limit int) ([]SearchHit, error) {
	if limit <= 0 {
		limit = 20
	}

	raw, err := c.data(ctx, dbID, "search", map[string]any{"query": query, "limit": min(limit, 1000)}, nil)
	if err != nil {
		return nil, err
	}

	var out struct {
		Items []SearchHit `json:"items"`
	}

	err = json.Unmarshal(raw, &out)

	return out.Items, err
}

// ReadDocument returns a document as Markdown, rebuilt by mq-db from its blocks, so not byte for
// byte; emphasis and links are kept by an mq-db newer than 0.5.1. found is false if the path does
// not exist.
func (c *Client) ReadDocument(ctx context.Context, dbID, path string) (text string, found bool, err error) {
	id, found, err := c.documentID(ctx, dbID, path)
	if err != nil || !found {
		return "", false, err
	}

	return c.exportMarkdown(ctx, dbID, id, path)
}

func (c *Client) documentID(ctx context.Context, dbID, path string) (id int64, found bool, err error) {
	raw, err := c.SQL(ctx, dbID, "SELECT id FROM documents WHERE path = "+sqlString(path))
	if err != nil {
		return 0, false, err
	}

	var docs []struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(raw, &docs); err != nil || len(docs) == 0 {
		return 0, false, err
	}

	return docs[0].ID, true, nil
}

// exportMarkdown rebuilds the document id. The path check covers a change since the id was looked up.
func (c *Client) exportMarkdown(ctx context.Context, dbID string, id int64, path string) (text string, found bool, err error) {
	raw, err := c.SQL(ctx, dbID, "SELECT markdown FROM export_markdown("+strconv.FormatInt(id, 10)+") WHERE path = "+sqlString(path))
	if err != nil {
		return "", false, err
	}

	var rows []struct {
		Markdown string `json:"markdown"`
	}
	if err := json.Unmarshal(raw, &rows); err != nil || len(rows) == 0 {
		return "", false, err
	}

	return rows[0].Markdown, true, nil
}

func (c *Client) DeleteDocument(ctx context.Context, dbID, path string) error {
	return c.retried(ctx, "DELETE", "/v1/databases/"+dbID+"/documents?path="+url.QueryEscape(path), nil)
}
