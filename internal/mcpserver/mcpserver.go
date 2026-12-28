// Package mcpserver exposes a Marquire account to MCP clients (Claude Code, ...) over Streamable
// HTTP (see Handler). It speaks to the control plane through the public client, so it can do
// nothing the caller's token cannot.
//
// By default it is read-only. Writing documents, deleting them, SQL that changes data and making a
// branch need Options.Write. Nothing here merges a branch: that is left to a person, who can see what differs.
// What a tool returns is text from the user's documents, which a model reads as context: it is
// untrusted input, which is one more reason writing is opt-in.
package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/harehare/marquire/client"
)

const protocolVersion = "2025-06-18"

// maxResult caps a tool result so one query cannot flood the model's context.
const maxResult = 100_000

// Options configure what one request may do.
type Options struct {
	// Database pins every tool to one database (name or id). Empty lets tools name one.
	Database string
	// Write enables put_document, delete_document and create_branch, and lets query_sql change data.
	Write   bool
	Version string
}

type Server struct {
	c   *client.Client
	opt Options
	mu  sync.Mutex
	dbs map[string]string // name or id -> id
}

func New(c *client.Client, o Options) *Server { return &Server{c: c, opt: o, dbs: map[string]string{}} }

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

func response(id json.RawMessage, result any, e *rpcError) map[string]any {
	msg := map[string]any{"jsonrpc": "2.0"}
	if id == nil {
		msg["id"] = nil
	} else {
		msg["id"] = id
	}

	if e != nil {
		msg["error"] = e
	} else {
		msg["result"] = result
	}

	return msg
}

// dispatch answers one request.
func (s *Server) dispatch(ctx context.Context, req request) (any, *rpcError) {
	switch req.Method {
	case "initialize":
		return map[string]any{
			"protocolVersion": protocolVersion,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "marquire", "version": s.opt.Version},
			"instructions":    instructions,
		}, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		return map[string]any{"tools": s.tools()}, nil
	case "tools/call":
		var p struct {
			Name string          `json:"name"`
			Args json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return nil, &rpcError{Code: codeInvalidParams, Message: "invalid params"}
		}

		text, err := s.call(ctx, p.Name, p.Args)
		if err != nil {
			return map[string]any{"isError": true, "content": []any{map[string]any{"type": "text", "text": err.Error()}}}, nil
		}

		return map[string]any{"content": []any{map[string]any{"type": "text", "text": clip(text)}}}, nil
	default:
		return nil, &rpcError{Code: codeMethodNotFound, Message: "method not found: " + req.Method}
	}
}

func clip(s string) string {
	if len(s) <= maxResult {
		return s
	}

	end := maxResult
	for end > 0 && !utf8.RuneStart(s[end]) { // not in the middle of a character
		end--
	}

	return s[:end] + "\n…[truncated]"
}

type tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	Annotations hints          `json:"annotations"`
}

// hints let a client treat a tool that only reads differently, such as not asking before each call.
type hints struct {
	ReadOnly    bool `json:"readOnlyHint"`
	Destructive bool `json:"destructiveHint"` // it may change or remove what is there
	OpenWorld   bool `json:"openWorldHint"`   // never: a tool reaches this service only
}

func (s *Server) hints(tool string) hints {
	switch tool {
	case "create_branch":
		return hints{}
	case "put_document", "delete_document", "restore_document":
		return hints{Destructive: true}
	case "query_sql":
		return hints{ReadOnly: !s.opt.Write, Destructive: s.opt.Write}
	}

	return hints{ReadOnly: true}
}

func (s *Server) tools() []tool {
	str := func(d string) map[string]any { return map[string]any{"type": "string", "description": d} }
	num := func(d string) map[string]any { return map[string]any{"type": "integer", "description": d} }
	obj := func(req []string, props map[string]any) map[string]any {
		if s.opt.Database == "" {
			props["database"] = str("Database name or id")
			req = append([]string{"database"}, req...)
		}

		if req == nil {
			req = []string{} // JSON Schema wants an array; clients reject null
		}

		return map[string]any{"type": "object", "properties": props, "required": req}
	}

	// on adds the argument that points a tool at a branch of the database instead of at it.
	on := func(props map[string]any) map[string]any {
		props["branch"] = str("Act on this branch of the database (name or id) instead of on the database itself")
		return props
	}

	args := on(map[string]any{"query": str("Words to match"), "limit": num("Default 20")})
	search, all := obj([]string{"query"}, args), ""

	if s.opt.Database == "" { // the database is a choice, and leaving it out means all of them
		search["required"] = []string{"query"}
		args["database"] = str("Database name or id. Leave it out to search every database you can use")
		args["limit"] = num("Default 20 in one database, 5 from each of several (at most 50)")
		args["include_sleeping"] = map[string]any{"type": "boolean", "description": "Without a database: also start and search those that are not running, which is slower"}
		all = " Without a database it searches all of them and lists the matches by database; those in skipped were not running and may hold a match too."
	}

	ts := []tool{
		{Name: "list_databases", Description: "List the databases you can use.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{}}},
		{Name: "list_documents", Description: "List documents (path, title, tags), optionally under a path prefix.", InputSchema: obj(nil, on(map[string]any{"prefix": str("Only paths starting with this"), "after": str("Return paths after this one (paging)"), "limit": num("Default 100, max 1000")}))},
		{Name: "search", Description: "Search document blocks by word and, where the database has it on, by meaning. Returns matching blocks with their document path and section, best match first. To read around a match, pass both to read_document." + all, InputSchema: search},
		{Name: "read_document", Description: "Read one document by path as Markdown. It is rebuilt from blocks, so not byte for byte; a database on an older mq-db (0.5.1) also loses emphasis and links. With version it is the text as it was then.", InputSchema: obj([]string{"path"}, on(map[string]any{"path": str("Document path, e.g. notes/a.md"), "section": str("Read only this section and those below it: the section of a search result, e.g. deploy/rollback. Default: the whole document"), "version": str("An earlier version, from document_history. Always the whole document")}))},
		{Name: "document_history", Description: "List the earlier versions kept of a document, newest first; the first is what it is now. Without path, list the deleted documents that can be restored. Versions are kept only where the database has document history on.", InputSchema: obj(nil, on(map[string]any{"path": str("Document path")}))},
		{Name: "list_branches", Description: "List the branches of a database: copies to try changes on, which expire.", InputSchema: obj(nil, map[string]any{})},
		{Name: "diff_branch", Description: "Say which documents a branch adds, removes and changes compared with its database. With path, show what changed in that document.", InputSchema: obj([]string{"branch"}, map[string]any{"branch": str("Branch name or id"), "path": str("Show this document's changes, line by line")})},
	}

	sql := "Run a SQL statement against the database (tables: documents, blocks; SHOW TABLES lists the others)."
	if s.opt.Write {
		sql += " It may modify data."
	} else {
		sql += " It can only read: a statement that changes anything is refused."
	}
	ts = append(ts, tool{Name: "query_sql", Description: sql, InputSchema: obj([]string{"query"}, on(map[string]any{"query": str("SQL")}))})

	if s.opt.Write {
		ts = append(ts,
			tool{Name: "create_branch", Description: "Make a branch of the database: it starts as the database is now, and writes to it do not reach the database. Use it to propose changes for a person to review and merge.", InputSchema: obj([]string{"name"}, map[string]any{"name": str("Name of the new branch, unique in the organization"), "ttl_hours": num("Hours until it is deleted. Default 168, at most 720")})},
			tool{Name: "put_document", Description: "Create or replace a Markdown document.", InputSchema: obj([]string{"path", "content"}, on(map[string]any{"path": str("Document path ending in .md"), "content": str("Markdown text")}))},
			tool{Name: "delete_document", Description: "Delete a document by path. It can be put back with restore_document only if the database keeps document history.", InputSchema: obj([]string{"path"}, on(map[string]any{"path": str("Document path")}))},
			tool{Name: "restore_document", Description: "Put back an earlier version of a document, or a deleted document, replacing what is there now. That can be undone the same way while document history is on.", InputSchema: obj([]string{"path"}, on(map[string]any{"path": str("Document path"), "version": str("Which version, from document_history. Leave it out for a deleted document: it comes back as it last was")}))},
		)
	}

	for i := range ts {
		ts[i].Annotations = s.hints(ts[i].Name)
	}

	return ts
}

func (s *Server) database(ctx context.Context, name string) (string, error) {
	if s.opt.Database != "" {
		name = s.opt.Database
	}

	if name == "" {
		return "", errors.New("the database argument is required (see list_databases)")
	}
	s.mu.Lock()
	id, ok := s.dbs[name]
	s.mu.Unlock()

	if ok {
		return id, nil
	}

	d, err := s.c.FindDatabase(ctx, name)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	s.dbs[name] = d.ID
	s.mu.Unlock()

	return d.ID, nil
}

func branchRow(d client.Database) any {
	row := struct{ ID, Name, State, Expires string }{ID: d.ID, Name: d.Name, State: d.State}
	if d.Branch != nil {
		row.Expires = d.Branch.ExpireTime
	}

	return row
}

// branch resolves a branch of the database source. Anything else is refused, so that a server
// pinned to one database reaches no other through the argument.
func (s *Server) branch(ctx context.Context, source, name string) (string, error) {
	d, err := s.c.FindDatabase(ctx, name)
	if err != nil {
		return "", err
	}

	if d.Branch == nil || d.Branch.DatabaseID != source {
		return "", fmt.Errorf("%q is not a branch of this database (see list_branches)", name)
	}

	return d.ID, nil
}

const keptOnlyIfOn = "They are kept only while document history is on, which an administrator of the database turns on in its settings, and for 30 days."

func asJSON(v any) (string, error) {
	b, err := json.MarshalIndent(v, "", "  ")
	return string(b), err
}

func (s *Server) call(ctx context.Context, name string, raw json.RawMessage) (string, error) {
	var a struct {
		Database, Prefix, After, Query, Path, Section, Content, Branch, Name, Version string
		Limit                                                                         int
		TTLHours                                                                      int  `json:"ttl_hours"`
		IncludeSleeping                                                               bool `json:"include_sleeping"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &a); err != nil {
			return "", errors.New("invalid arguments")
		}
	}

	if name == "list_databases" {
		ds, err := s.c.ListDatabases(ctx)
		if err != nil {
			return "", err
		}
		type row struct{ ID, Name, State string }
		var out []row

		for _, d := range ds {
			if s.opt.Database == "" || d.Name == s.opt.Database || d.ID == s.opt.Database {
				out = append(out, row{d.ID, d.Name, d.State})
			}
		}

		return asJSON(out)
	}

	write := map[string]bool{"put_document": true, "delete_document": true, "restore_document": true, "create_branch": true}
	if write[name] && !s.opt.Write {
		return "", fmt.Errorf("%s is disabled: add ?write=true to the server URL", name)
	}

	switch name {
	case "list_documents", "search", "read_document", "put_document", "delete_document", "query_sql", "list_branches", "diff_branch", "create_branch", "document_history", "restore_document":
	default:
		return "", fmt.Errorf("unknown tool %q", name)
	}

	if name == "search" && s.opt.Database == "" && a.Database == "" && a.Branch == "" {
		if strings.TrimSpace(a.Query) == "" {
			return "", errors.New("query is required")
		}

		found, err := s.c.SearchAll(ctx, a.Query, a.Limit, a.IncludeSleeping)
		if err != nil {
			return "", err
		}
		found.Databases = slices.DeleteFunc(found.Databases, func(d client.SearchedDatabase) bool { return len(d.Items) == 0 })

		return asJSON(found)
	}

	id, err := s.database(ctx, a.Database)
	if err != nil {
		return "", err
	}

	switch name {
	case "create_branch":
		if a.Name == "" {
			return "", errors.New("name is required")
		}

		d, err := s.c.Branch(ctx, id, a.Name, time.Duration(a.TTLHours)*time.Hour)
		if err != nil {
			return "", err
		}

		return asJSON(branchRow(d))
	case "list_branches":
		ds, err := s.c.ListDatabases(ctx)
		if err != nil {
			return "", err
		}
		out := []any{}

		for _, d := range ds {
			if d.Branch != nil && d.Branch.DatabaseID == id {
				out = append(out, branchRow(d))
			}
		}

		return asJSON(out)
	case "diff_branch":
		if a.Branch == "" {
			return "", errors.New("branch is required")
		}

		br, err := s.branch(ctx, id, a.Branch)
		if err != nil {
			return "", err
		}

		if a.Path != "" {
			doc, err := s.c.DiffDocument(ctx, id, br, a.Path)
			if err != nil {
				return "", err
			}

			return asJSON(doc)
		}

		d, err := s.c.DiffDatabases(ctx, id, br)
		if err != nil {
			return "", err
		}

		return asJSON(d)
	}

	if a.Branch != "" {
		if id, err = s.branch(ctx, id, a.Branch); err != nil {
			return "", err
		}
	}

	switch name {
	case "list_documents":
		d, err := s.c.ListDocuments(ctx, id, a.Prefix, a.After, a.Limit)
		if err != nil {
			return "", err
		}

		return asJSON(d)
	case "search":
		if strings.TrimSpace(a.Query) == "" {
			return "", errors.New("query is required")
		}

		h, err := s.c.Search(ctx, id, a.Query, a.Limit)
		if err != nil {
			return "", err
		}

		return asJSON(h)
	case "document_history":
		if a.Path == "" {
			gone, err := s.c.DeletedDocuments(ctx, id)
			if err != nil {
				return "", err
			}

			if len(gone) == 0 {
				return "No deleted documents can be restored. " + keptOnlyIfOn, nil
			}

			return asJSON(gone)
		}

		vs, err := s.c.DocumentVersions(ctx, id, a.Path)
		if err != nil {
			return "", err
		}

		if len(vs) == 0 {
			return fmt.Sprintf("No versions of %q are kept. %s", a.Path, keptOnlyIfOn), nil
		}

		return asJSON(vs)
	case "restore_document":
		if a.Path == "" {
			return "", errors.New("path is required")
		}

		if err := s.c.RestoreDocument(ctx, id, a.Path, a.Version); err != nil {
			return "", err
		}

		return "restored " + a.Path, nil
	case "read_document":
		if a.Version != "" {
			if a.Section != "" {
				return "", errors.New("give a section or a version, not both")
			}

			return s.c.ReadDocumentVersion(ctx, id, a.Path, a.Version)
		}

		if a.Section != "" {
			t, found, err := s.c.ReadSection(ctx, id, a.Path, a.Section)
			if err != nil {
				return "", err
			}

			if !found {
				return "", fmt.Errorf("no section %q in a document at %q: use the section of a search result, or leave it out to read the whole document", a.Section, a.Path)
			}

			return t, nil
		}

		t, found, err := s.c.ReadDocument(ctx, id, a.Path)
		if err != nil {
			return "", err
		}

		if !found {
			return "", fmt.Errorf("no document at %q", a.Path)
		}

		return t, nil
	case "put_document":
		if a.Path == "" {
			return "", errors.New("path is required")
		}

		if err := s.c.PutDocument(ctx, id, a.Path, a.Content); err != nil {
			return "", err
		}

		return "saved " + a.Path, nil
	case "delete_document":
		if err := s.c.DeleteDocument(ctx, id, a.Path); err != nil {
			return "", err
		}

		return "deleted " + a.Path, nil
	default: // query_sql
		if strings.TrimSpace(a.Query) == "" {
			return "", errors.New("query is required")
		}

		var out json.RawMessage
		if s.opt.Write {
			out, err = s.c.SQL(ctx, id, a.Query)
		} else {
			out, err = s.c.SQLReadOnly(ctx, id, a.Query)
		}

		return string(out), err
	}
}
