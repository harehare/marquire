package gateway

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/problem"
)

const (
	historyTable = "marquire_history" // in the database itself

	keepVersions = 20
	keepSlack    = 5 // deleting costs a commit, so not at every write
	keepReplaced = 30 * 24 * time.Hour
	expireEvery  = time.Hour // for paths that are not written to any more

	versionPart  = 64 << 10 // of a version's text in one row, so that a row always fits a statement
	metaPage     = 10_000
	maxDeleted   = 1000
	importRecord = 100 // documents recorded in one go
)

// What made a version.
const (
	madeByWrite   = "write"
	madeByRestore = "restore"
	madeByDelete  = "delete"
	// foundThere is what the document was when its first change was recorded: rebuilt from its
	// blocks, so without links and emphasis.
	foundThere = "found"
)

// version is one state a document was in. IDs sort by time.
type version struct {
	ID   string `json:"version"`
	Path string `json:"path"`
	Kind string `json:"kind"`
	Hash string `json:"hash"`
	Size count  `json:"size"`
}

// count is an integer of a table, which mq-db gives as text.
type count int64

func (c *count) UnmarshalJSON(b []byte) error {
	n, err := strconv.ParseInt(strings.Trim(string(b), `"`), 10, 64)
	*c = count(n)

	return err
}

func newVersionID(micros int64) string {
	var b [4]byte
	_, _ = rand.Read(b[:])

	return fmt.Sprintf("%016x-%s", micros, hex.EncodeToString(b[:]))
}

func (v version) made() time.Time {
	at, _, _ := strings.Cut(v.ID, "-")
	n, _ := strconv.ParseInt(at, 16, 64)

	return time.UnixMicro(n).UTC()
}

// kept splits the versions of one path, newest first, into those to keep and those that are past it.
// How long counts from when a version was replaced: one that stood for a year and was overwritten
// today can be had back for as long as any other.
func kept(vs []version, most int, now time.Time) (keep, past []version) {
	cutoff := now.Add(-keepReplaced)

	for i, v := range vs {
		gone := i >= most || (i > 0 && vs[i-1].made().Before(cutoff)) || (i == 0 && v.Kind == madeByDelete && v.made().Before(cutoff))
		if gone {
			return vs[:i], vs[i:]
		}
	}

	return vs, nil
}

// expiries is when each database was last looked through for versions past keeping.
type expiries struct {
	mu   sync.Mutex
	last map[ids.DatabaseID]time.Time
}

func (e *expiries) due(id ids.DatabaseID, now time.Time) bool {
	e.mu.Lock()
	defer e.mu.Unlock()

	if at, ok := e.last[id]; ok && now.Sub(at) < expireEvery {
		return false
	}

	if e.last == nil || len(e.last) >= maxWriters {
		e.last = map[ids.DatabaseID]time.Time{}
	}
	e.last[id] = now

	return true
}

// refusedSQL is the database's own refusal of a statement.
type refusedSQL struct {
	status int
	answer string
}

func (e *refusedSQL) Error() string {
	return fmt.Sprintf("the database answered %d: %s", e.status, cutRunes(e.answer, 200))
}

func noHistoryYet(err error) bool {
	var e *refusedSQL
	return errors.As(err, &e) && e.status < 500 && strings.Contains(e.answer, "unknown table")
}

// asOwner is the instance with the key that may make tables, whatever the caller may do.
func (t target) asOwner() target {
	t.key = t.owner
	return t
}

// versions are those of the paths, or of every path if there are none, each path's newest first.
func (g *Gateway) versions(ctx context.Context, t target, paths ...string) (map[string][]version, error) {
	where := "part = 0"
	if len(paths) > 0 {
		where += " AND path IN (" + sqlList(paths) + ")"
	}

	out := map[string][]version{}
	before := ""

	for {
		var page []version

		sql := "SELECT version, path, kind, hash, size FROM " + historyTable + " WHERE " + where + before + " ORDER BY version DESC LIMIT " + strconv.Itoa(metaPage)
		if err := g.run(ctx, t, sql, &page); noHistoryYet(err) {
			return out, nil
		} else if err != nil {
			return nil, err
		}

		for _, v := range page {
			out[v.Path] = append(out[v.Path], v)
		}

		if len(page) < metaPage {
			return out, nil
		}
		before = " AND version < " + sqlText(page[len(page)-1].ID)
	}
}

func sqlList(l []string) string {
	q := make([]string, len(l))
	for i, s := range l {
		q[i] = sqlText(s)
	}

	return strings.Join(q, ", ")
}

func (g *Gateway) versionText(ctx context.Context, t target, id string) (string, error) {
	type row struct {
		Part    count
		Content string
	}

	var parts []row
	if err := g.run(ctx, t, "SELECT part, content FROM "+historyTable+" WHERE version = "+sqlText(id), &parts); err != nil {
		return "", err
	}

	slices.SortFunc(parts, func(a, b row) int { return cmp.Compare(a.Part, b.Part) })

	var b strings.Builder
	for _, p := range parts {
		b.WriteString(p.Content)
	}

	return b.String(), nil
}

// docChange is a change to one document, on its way to the database.
type docChange struct {
	path, kind, content string
	recorded            string // the version it is recorded as, "" if there was nothing to record
}

// recordChanges writes down what the documents are about to become, and what they are if that is
// not known yet. It comes before the change: what is recorded and then fails is a version too
// many, the other way round one would be missing.
func (g *Gateway) recordChanges(ctx context.Context, t target, changes []docChange) error {
	t = t.asOwner()

	paths := make([]string, len(changes))
	for i, c := range changes {
		paths[i] = c.path
	}

	all := g.expiries.due(t.id, g.Now())
	if all {
		paths = nil
	}

	known, err := g.versions(ctx, t, paths...)
	if err != nil {
		return err
	}

	var unknown []string
	for _, c := range changes {
		if unseen(known[c.path]) {
			unknown = append(unknown, c.path)
		}
	}

	there, err := g.rebuilt(ctx, t, unknown)
	if err != nil {
		return err
	}

	var (
		rows []string
		at   = g.Now().UnixMicro()
	)

	add := func(path, kind, content string) string {
		at++
		sum := sha256.Sum256([]byte(content))
		v := version{ID: newVersionID(at), Path: path, Kind: kind, Hash: hex.EncodeToString(sum[:]), Size: count(len(content))}

		for i, part := range splitText(content, versionPart) {
			rows = append(rows, fmt.Sprintf("(%s, %s, %s, %s, %d, %d, %s)", sqlText(v.ID), sqlText(path), sqlText(kind), sqlText(v.Hash), v.Size, i, sqlText(part)))
		}
		known[path] = append([]version{v}, known[path]...)

		return v.ID
	}

	for i, c := range changes {
		if text, ok := there[c.path]; ok && unseen(known[c.path]) {
			add(c.path, foundThere, text)
		}

		// Sending the same files again, as a CI job does, makes no versions.
		sum := sha256.Sum256([]byte(c.content))
		if l := known[c.path]; len(l) > 0 && (l[0].Kind == madeByDelete) == (c.kind == madeByDelete) && l[0].Hash == hex.EncodeToString(sum[:]) {
			continue
		}

		if c.kind == madeByDelete && len(known[c.path]) == 0 {
			continue // no such document
		}
		changes[i].recorded = add(c.path, c.kind, c.content)
	}

	if err := g.insertVersions(ctx, t, rows); err != nil {
		return err
	}

	var past []string

	for _, vs := range known {
		_, old := kept(vs, keepVersions+keepSlack, g.Now())
		if len(old) > 0 {
			_, old = kept(vs, keepVersions, g.Now())
		}

		for _, v := range old {
			past = append(past, v.ID)
		}
	}

	if err := g.dropVersions(ctx, t, past); err != nil {
		g.Log.WarnContext(ctx, "gateway: history: drop old versions", "database", t.id, "error", err)
	}

	return nil
}

// unseen says that a document, if there is one, came about without being recorded.
func unseen(vs []version) bool { return len(vs) == 0 || vs[0].Kind == madeByDelete }

// rebuilt is the text of those of the documents that exist.
func (g *Gateway) rebuilt(ctx context.Context, t target, paths []string) (map[string]string, error) {
	out := map[string]string{}
	if len(paths) == 0 {
		return out, nil
	}

	var docs []struct {
		ID   int64
		Path string
	}
	if err := g.run(ctx, t, "SELECT id, path FROM documents WHERE path IN ("+sqlList(paths)+")", &docs); err != nil {
		return nil, err
	}

	for _, d := range docs {
		var text []struct{ Markdown string }
		if err := g.run(ctx, t, "SELECT markdown FROM export_markdown("+strconv.FormatInt(d.ID, 10)+") WHERE path = "+sqlText(d.Path), &text); err != nil {
			return nil, err
		}

		if len(text) > 0 {
			out[d.Path] = text[0].Markdown
		}
	}

	return out, nil
}

func (g *Gateway) insertVersions(ctx context.Context, t target, rows []string) error {
	insert := func(rows []string) error {
		sql := "INSERT INTO " + historyTable + " (version, path, kind, hash, size, part, content) VALUES " + strings.Join(rows, ", ")

		err := g.run(ctx, t, sql, nil)
		if !noHistoryYet(err) {
			return err
		}

		if err := g.run(ctx, t, "CREATE TABLE IF NOT EXISTS "+historyTable+" (version TEXT, path TEXT, kind TEXT, hash TEXT, size INTEGER, part INTEGER, content TEXT)", nil); err != nil {
			return err
		}

		return g.run(ctx, t, sql, nil)
	}

	from, size := 0, 0

	for i, r := range rows {
		enc, _ := json.Marshal(r) // escaping can make it several times as long
		if i > from && size+len(enc) > maxInsertBytes {
			if err := insert(rows[from:i]); err != nil {
				return err
			}
			from, size = i, 0
		}
		size += len(enc)
	}

	if from == len(rows) {
		return nil
	}

	return insert(rows[from:])
}

func (g *Gateway) dropVersions(ctx context.Context, t target, versionIDs []string) error {
	for len(versionIDs) > 0 {
		n := min(len(versionIDs), 1000)
		if err := g.run(ctx, t, "DELETE FROM "+historyTable+" WHERE version IN ("+sqlList(versionIDs[:n])+")", nil); err != nil {
			return err
		}
		versionIDs = versionIDs[n:]
	}

	return nil
}

// unrecord takes back what was recorded of changes the database refused.
func (g *Gateway) unrecord(ctx context.Context, t target, changes ...docChange) {
	var made []string

	for _, c := range changes {
		if c.recorded != "" {
			made = append(made, c.recorded)
		}
	}

	if err := g.dropVersions(ctx, t.asOwner(), made); err != nil {
		g.Log.WarnContext(ctx, "gateway: history: take back a version", "database", t.id, "error", err)
	}
}

// splitText cuts s into parts of at most n bytes, at least one, none within a character.
func splitText(s string, n int) []string {
	var out []string

	for len(s) > n {
		cut := n
		for cut > n-utf8.UTFMax && !utf8.RuneStart(s[cut]) {
			cut--
		}
		out, s = append(out, s[:cut]), s[cut:]
	}

	return append(out, s)
}

// putRecorded is PUT .../documents where versions are kept.
func (g *Gateway) putRecorded(w http.ResponseWriter, r *http.Request, _ ids.OrgID, t target) (failed bool) {
	body, err := io.ReadAll(r.Body)

	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		g.problem(w, r, http.StatusRequestEntityTooLarge, problem.PayloadTooLarge, "Payload Too Large", fmt.Sprintf("the request is over %d MiB", maxBody>>20))
		return false
	}

	if err != nil {
		g.problem(w, r, http.StatusBadRequest, problem.BadRequest, "Bad Request", "the request could not be read")
		return false
	}

	var doc struct {
		Path    *string `json:"path"`
		Content *string `json:"content"`
	}
	if json.Unmarshal(body, &doc) != nil || doc.Path == nil || doc.Content == nil {
		return g.changeDocument(w, r, t, nil, http.MethodPut, "", body) // the database says what is wrong
	}

	return g.changeDocument(w, r, t, &docChange{path: *doc.Path, kind: madeByWrite, content: *doc.Content}, http.MethodPut, "", body)
}

// deleteRecorded is DELETE .../documents where versions are kept.
func (g *Gateway) deleteRecorded(w http.ResponseWriter, r *http.Request, _ ids.OrgID, t target) (failed bool) {
	path := r.URL.Query().Get("path")

	return g.changeDocument(w, r, t, &docChange{path: path, kind: madeByDelete}, http.MethodDelete, url.Values{"path": {path}}.Encode(), nil)
}

// changeDocument records c, if there is one, sends the change to the instance and relays the answer.
func (g *Gateway) changeDocument(w http.ResponseWriter, r *http.Request, t target, c *docChange, method, query string, body []byte) (failed bool) {
	unreachable := func(err error) bool {
		g.Log.WarnContext(r.Context(), "gateway: documents: database stopped answering", "error", err)
		g.Auth.Problem(w, r, http.StatusServiceUnavailable, problem.UpstreamUnavailable, "Service Unavailable", "the database is not reachable right now; retry", time.Second)

		return true
	}

	changes := []docChange{}
	if c != nil {
		changes = append(changes, *c)
		if err := g.recordChanges(r.Context(), t, changes); err != nil {
			return g.historyFailed(w, r, err, "the version could not be kept, so the document was not changed")
		}
	}

	status, contentType, answer, err := g.sendDocument(r.Context(), t, method, query, body)
	if err != nil {
		return unreachable(err)
	}

	if status >= 400 && status < 500 {
		g.unrecord(r.Context(), t, changes...)
	}
	w.Header().Set("Content-Type", contentType)
	w.WriteHeader(status)
	_, _ = w.Write(answer)

	return false
}

// historyFailed answers for an error of a statement made here.
func (g *Gateway) historyFailed(w http.ResponseWriter, r *http.Request, err error, detail string) (failed bool) {
	g.Log.WarnContext(r.Context(), "gateway: history", "database", r.PathValue("id"), "error", err)

	var refused *refusedSQL
	if errors.As(err, &refused) && refused.status < 500 {
		g.problem(w, r, http.StatusBadGateway, problem.UpstreamUnavailable, "Bad Gateway", detail+": "+refused.Error())
		return false
	}
	g.Auth.Problem(w, r, http.StatusServiceUnavailable, problem.UpstreamUnavailable, "Service Unavailable", detail+"; retry", time.Second)

	return refused == nil
}

func (g *Gateway) sendDocument(ctx context.Context, t target, method, query string, body []byte) (status int, contentType string, answer []byte, err error) {
	u := upstreamURL(t.addr, "/documents")
	u.RawQuery = query

	req, err := http.NewRequestWithContext(ctx, method, u.String(), bytes.NewReader(body))
	if err != nil {
		return 0, "", nil, err
	}
	req.Header.Set("Authorization", "Bearer "+t.key)
	req.Header.Set("Content-Type", "application/json")

	res, err := g.proxy.Transport.RoundTrip(req)
	if err != nil {
		return 0, "", nil, err
	}
	defer res.Body.Close()

	answer, err = io.ReadAll(io.LimitReader(res.Body, maxBody))

	return res.StatusCode, res.Header.Get("Content-Type"), answer, err
}

func (g *Gateway) historyPath(w http.ResponseWriter, r *http.Request, path string) bool {
	if path == "" || !pathParam(path) {
		g.problem(w, r, http.StatusBadRequest, problem.BadRequest, "Bad Request", fmt.Sprintf("path must have from 1 to %d characters", maxPathRunes))
		return false
	}

	return true
}

// keptVersions are the versions of a document that can be had back.
func (g *Gateway) keptVersions(ctx context.Context, t target, path string) ([]version, error) {
	vs, err := g.versions(ctx, t, path)
	if err != nil {
		return nil, err
	}
	keep, _ := kept(vs[path], keepVersions, g.Now())

	return keep, nil
}

type versionInfo struct {
	Version string    `json:"version"`
	Time    time.Time `json:"time"`
	Kind    string    `json:"kind"`
	Size    int64     `json:"size"`
}

// documentHistory lists the versions of a document, newest first.
func (g *Gateway) documentHistory(w http.ResponseWriter, r *http.Request, _ ids.OrgID, t target) (failed bool) {
	path := r.URL.Query().Get("path")
	if !g.historyPath(w, r, path) {
		return false
	}

	vs, err := g.keptVersions(r.Context(), t, path)
	if err != nil {
		return g.historyFailed(w, r, err, "the history could not be read")
	}

	items := []versionInfo{}
	for _, v := range vs {
		items = append(items, versionInfo{v.ID, v.made(), v.Kind, int64(v.Size)})
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"path": path, "items": items})

	return false
}

// readVersion answers the text of a document as it was.
func (g *Gateway) readVersion(w http.ResponseWriter, r *http.Request, t target, path, id string) (failed bool) {
	vs, err := g.keptVersions(r.Context(), t, path)
	if err != nil {
		return g.historyFailed(w, r, err, "the history could not be read")
	}

	v, ok := pickVersion(vs, id)
	if !ok || v.Kind == madeByDelete {
		g.problem(w, r, http.StatusNotFound, problem.DocumentNotFound, "Not Found", "no such version of the document is kept")
		return false
	}

	text, err := g.versionText(r.Context(), t, v.ID)
	if err != nil {
		return g.historyFailed(w, r, err, "the version could not be read")
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"path": path, "content": text})

	return false
}

func pickVersion(vs []version, id string) (version, bool) {
	for _, v := range vs {
		if v.ID == id {
			return v, true
		}
	}

	return version{}, false
}

// deletedDocuments lists the documents that were deleted and can be had back, the last one first.
func (g *Gateway) deletedDocuments(w http.ResponseWriter, r *http.Request, _ ids.OrgID, t target) (failed bool) {
	var gone []version

	err := g.run(r.Context(), t, "SELECT path, MAX(version) AS version FROM "+historyTable+" WHERE kind = '"+madeByDelete+"' AND path NOT IN (SELECT path FROM documents) "+
		"GROUP BY path ORDER BY version DESC LIMIT "+strconv.Itoa(maxDeleted), &gone)
	if err != nil && !noHistoryYet(err) {
		return g.historyFailed(w, r, err, "the history could not be read")
	}

	type item struct {
		Path string    `json:"path"`
		Time time.Time `json:"delete_time"`
	}

	items := []item{}

	for _, v := range gone {
		if v.made().After(g.Now().Add(-keepReplaced)) {
			items = append(items, item{v.Path, v.made()})
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"items": items})

	return false
}

// restoreDocument puts a version back, as a change like any other.
func (g *Gateway) restoreDocument(w http.ResponseWriter, r *http.Request, _ ids.OrgID, t target) (failed bool) {
	var req struct {
		Path    string `json:"path"`
		Version string `json:"version"`
	}

	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()

	if err := dec.Decode(&req); err != nil {
		g.problem(w, r, http.StatusBadRequest, problem.BadRequest, "Bad Request", `send {"path": "a.md", "version": "..."}; a deleted document needs no version`)
		return false
	}

	if !g.historyPath(w, r, req.Path) {
		return false
	}

	vs, err := g.keptVersions(r.Context(), t, req.Path)
	if err != nil {
		return g.historyFailed(w, r, err, "the history could not be read")
	}

	if req.Version == "" && len(vs) > 0 {
		if vs[0].Kind != madeByDelete {
			g.problem(w, r, http.StatusBadRequest, problem.BadRequest, "Bad Request", "the document was not deleted: say which version")
			return false
		}

		if len(vs) > 1 {
			req.Version = vs[1].ID
		}
	}

	v, ok := pickVersion(vs, req.Version)
	if !ok || v.Kind == madeByDelete {
		g.problem(w, r, http.StatusNotFound, problem.DocumentNotFound, "Not Found", "no such version of the document is kept")
		return false
	}

	text, err := g.versionText(r.Context(), t, v.ID)
	if err != nil {
		return g.historyFailed(w, r, err, "the version could not be read")
	}

	body, err := json.Marshal(map[string]string{"path": req.Path, "content": text})
	if err != nil {
		return g.historyFailed(w, r, err, "the version could not be read")
	}

	var c *docChange
	if t.history {
		c = &docChange{path: req.Path, kind: madeByRestore, content: text}
	}

	return g.changeDocument(w, r, t, c, http.MethodPut, "", body)
}

// clearHistory forgets the versions of one document, or of all of them.
func (g *Gateway) clearHistory(w http.ResponseWriter, r *http.Request, _ ids.OrgID, t target) (failed bool) {
	q := r.URL.Query()
	path, all := q.Get("path"), q.Get("all") == "true"

	if all == (path != "") {
		g.problem(w, r, http.StatusBadRequest, problem.BadRequest, "Bad Request", "give a path, or all=true")
		return false
	}

	sql := "DROP TABLE IF EXISTS " + historyTable
	if !all {
		if !g.historyPath(w, r, path) {
			return false
		}
		sql = "DELETE FROM " + historyTable + " WHERE path = " + sqlText(path)
	}

	if err := g.run(r.Context(), t.asOwner(), sql, nil); err != nil && !noHistoryYet(err) {
		return g.historyFailed(w, r, err, "the history could not be deleted")
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"deleted":true}`+"\n")

	return false
}
