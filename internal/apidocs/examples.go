package apidocs

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/getkin/kin-openapi/openapi3"
)

type exampleView struct{ Lang, Code string }

// call is one request, before it is written in a language.
type call struct {
	method, path string // the path has placeholders such as DATABASE_ID
	public       bool
	idempotency  bool
	ifMatch      bool
	body         any    // JSON, if not nil
	file         string // the body is this file
	save         string // the answer is a file
	json         bool   // the answer is JSON
}

const exampleID = "0192f3b0-7c1e-7a4b-9d3e-5f6a7b8c9d0e"

// Values for fields by name, where the type alone says little.
var exampleValues = map[string]any{
	"name": "docs", "email": "you@example.com", "password": "a long enough pass", "query": "SELECT path FROM documents LIMIT 10",
	"path": "notes/hello.md", "content": "# Hello", "url": "https://example.com/hooks", "events": []any{"operation.failed"}, "scopes": []any{"db:read"},
	"repository": "you/docs", "queries": []any{"SELECT count(*) AS n FROM documents"}, "code": "123456", "days": []any{"sun"}, "start": "03:00", "duration_minutes": 120,
}

// Bodies written by hand: what the schema alone gives would be a bad thing to copy.
var exampleBodies = map[string]map[string]any{
	"/databases/{id}/search":            {"query": "rollback", "limit": 20},
	"/databases/{id}/sql/transaction":   {"statements": []any{"UPDATE settings SET value = 'on' WHERE name = 'beta'"}},
	"/databases/{id}/merge":             {},
	"/databases/{id}/reset":             {},
	"/databases/{id}/rotate-key":        {},
	"/databases/{id}/undelete":          {},
	"/databases/{id}/backup-policy":     {"enabled": true, "interval_seconds": 86400, "retain": 7},
	"/databases/{id}/review":            {"title": "Rewrite the setup guide"},
	"/databases/{id}/checks/{check_id}": {"every": "day"},
	"/databases/{id}/access/{user_id}":  {"access": "read"},
	"/orgs/{id}/member-access":          {"access": "read"},
	"/orgs/{id}/invitations":            {"email": "you@example.com", "role": "member"},
	"/orgs/{id}/members/{user_id}":      {"role": "admin"},
	"/orgs/{id}/ip-allowlist":           {"cidrs": []any{"203.0.113.0/24"}},
	"/orgs/{id}/sso":                    {"issuer": "https://id.example.com", "client_id": "CLIENT_ID"},
	"/orgs/{id}/delete":                 {"confirm_name": "docs"},
	"/me/delete":                        {"confirm_email": "you@example.com"},
}

// placeholder names a path parameter: the {id} of /databases/{id} is DATABASE_ID.
func placeholder(path, param string) string {
	before, _, _ := strings.Cut(path, "/{"+param+"}")
	if param != "id" {
		return strings.ToUpper(param)
	}
	of := strings.TrimSuffix(before[strings.LastIndex(before, "/")+1:], "s")

	if of == "org" || of == "sso" {
		return "ORG_ID"
	}

	return strings.ToUpper(strings.ReplaceAll(of, "-", "_")) + "_ID"
}

func examples(method, path string, item *openapi3.PathItem, op *openapi3.Operation, public bool) []exampleView {
	c := call{method: strings.ToUpper(method), path: path, public: public}
	ok := false

	for code, r := range op.Responses.Map() {
		if !strings.HasPrefix(code, "2") {
			continue
		}
		ok = true
		c.json = c.json || r.Value.Content.Get("application/json") != nil

		if r.Value.Content["application/gzip"] != nil {
			c.save = "backup.tar.gz"
		}
	}

	if !ok { // a redirect for a browser
		return nil
	}

	for _, p := range slices.Concat(item.Parameters, op.Parameters) {
		switch v := p.Value; {
		case v.In == "path":
			c.path = strings.ReplaceAll(c.path, "{"+v.Name+"}", placeholder(path, v.Name))
		case v.In == "query" && v.Required:
			c.path += map[bool]string{true: "&", false: "?"}[strings.Contains(c.path, "?")] + v.Name + "=" + strings.ToUpper(v.Name)
		case v.Name == "Idempotency-Key" && v.Required:
			c.idempotency = true
		case v.Name == "If-Match":
			c.ifMatch = true
		}
	}

	if op.RequestBody != nil {
		if mt := op.RequestBody.Value.Content.Get("application/json"); mt != nil && mt.Schema != nil {
			c.body = sample("", mt.Schema, 0)

			if v, ok := exampleBodies[path]; ok {
				c.body = v
			}
		} else {
			c.file = "docs.zip"
		}
	}

	return []exampleView{{"curl", c.curl()}, {"JavaScript", c.javascript()}, {"Python", c.python()}}
}

// sample makes a value of the schema: the required fields, or one field where none is.
func sample(name string, ref *openapi3.SchemaRef, depth int) any {
	if ref == nil || ref.Value == nil || depth > 6 {
		return map[string]any{}
	}
	s := ref.Value

	if len(s.AllOf) == 1 {
		return sample(name, s.AllOf[0], depth+1)
	}

	if s.Example != nil {
		return s.Example
	}

	if len(s.Enum) > 0 {
		return s.Enum[0]
	}

	if v, ok := exampleValues[name]; ok {
		if _, list := v.([]any); list == s.Type.Is("array") {
			return v
		}
	}

	for _, alt := range slices.Concat(s.OneOf, s.AnyOf) {
		return sample(name, alt, depth+1)
	}

	switch {
	case s.Type.Is("array"):
		return []any{sample(strings.TrimSuffix(name, "s"), s.Items, depth+1)}
	case s.Type.Is("integer"), s.Type.Is("number"):
		if s.Min != nil && *s.Min > 1 {
			return *s.Min
		}

		return 1
	case s.Type.Is("boolean"):
		return true
	case s.Type.Is("string"):
		if s.Format == "date-time" {
			return "2026-01-01T00:00:00Z"
		}

		if s.Format == "uuid" || strings.HasSuffix(name, "_id") {
			return exampleID
		}

		if v := strings.ToUpper(name); uint64(len(v)) >= s.MinLength {
			return v
		}

		return "YOUR_" + strings.ToUpper(name)
	}
	out := map[string]any{}
	all := fields(s)

	for _, f := range all {
		if f.Required {
			out[f.Name] = sample(f.Name, property(s, f.Name), depth+1)
		}
	}

	if len(out) == 0 && len(all) > 0 {
		one := all[0].Name
		if i := slices.IndexFunc(all, func(f fieldView) bool { return exampleValues[f.Name] != nil }); i >= 0 {
			one = all[i].Name
		}
		out[one] = sample(one, property(s, one), depth+1)
	}

	return out
}

func property(s *openapi3.Schema, name string) *openapi3.SchemaRef {
	if p := s.Properties[name]; p != nil {
		return p
	}

	for _, a := range s.AllOf {
		if a.Value != nil {
			if p := property(a.Value, name); p != nil {
				return p
			}
		}
	}

	return nil
}

func jsonText(v any) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v) // made of plain values: it cannot fail

	return strings.TrimSpace(b.String())
}

func (c call) curl() string {
	parts := []string{"curl -s"}
	if c.method != http.MethodGet {
		parts[0] += " -X " + c.method
	}

	if c.save != "" {
		parts[0] += " -o " + c.save
	}
	parts[0] += ` "$MARQUIRE_URL/v1` + c.path + `"`

	if !c.public {
		parts = append(parts, `-H "Authorization: Bearer $MARQUIRE_TOKEN"`)
	}

	if c.idempotency {
		parts = append(parts, `-H "Idempotency-Key: $(uuidgen)"`)
	}

	if c.ifMatch {
		parts = append(parts, `-H 'If-Match: "1"'`)
	}

	if c.body != nil {
		parts = append(parts, `-H 'Content-Type: application/json'`, `-d '`+strings.ReplaceAll(jsonText(c.body), "'", `'\''`)+`'`)
	}

	if c.file != "" {
		parts = append(parts, `-H 'Content-Type: application/zip'`, "--data-binary @"+c.file)
	}

	return strings.Join(parts, " \\\n  ")
}

func (c call) javascript() string {
	var b strings.Builder
	if c.file != "" || c.save != "" {
		b.WriteString("import { readFile, writeFile } from \"node:fs/promises\";\n\n")
	}
	fmt.Fprintf(&b, "const res = await fetch(`${process.env.MARQUIRE_URL}/v1%s`, {\n", c.path)

	if c.method != http.MethodGet {
		fmt.Fprintf(&b, "  method: %q,\n", c.method)
	}
	var h []string

	if !c.public {
		h = append(h, "Authorization: `Bearer ${process.env.MARQUIRE_TOKEN}`")
	}

	if c.idempotency {
		h = append(h, `"Idempotency-Key": crypto.randomUUID()`)
	}

	if c.ifMatch {
		h = append(h, `"If-Match": '"1"'`)
	}

	if c.body != nil {
		h = append(h, `"Content-Type": "application/json"`)
	}

	if c.file != "" {
		h = append(h, `"Content-Type": "application/zip"`)
	}

	if len(h) > 0 {
		b.WriteString("  headers: {\n    " + strings.Join(h, ",\n    ") + ",\n  },\n")
	}

	if c.body != nil {
		b.WriteString("  body: JSON.stringify(" + jsonText(c.body) + "),\n")
	}

	if c.file != "" {
		fmt.Fprintf(&b, "  body: await readFile(%q),\n", c.file)
	}
	b.WriteString("});\n")

	switch {
	case c.save != "":
		fmt.Fprintf(&b, "await writeFile(%q, Buffer.from(await res.arrayBuffer()));", c.save)
	case c.json:
		b.WriteString("console.log(await res.json());")
	default:
		b.WriteString("console.log(res.status);")
	}

	return strings.Replace(b.String(), ", {\n});", ");", 1)
}

func (c call) python() string {
	imports := "import os\n"
	if c.idempotency {
		imports += "import uuid\n"
	}
	args := []string{`os.environ["MARQUIRE_URL"] + "/v1` + c.path + `"`}
	var h []string

	if !c.public {
		h = append(h, `"Authorization": "Bearer " + os.environ["MARQUIRE_TOKEN"]`)
	}

	if c.idempotency {
		h = append(h, `"Idempotency-Key": str(uuid.uuid4())`)
	}

	if c.ifMatch {
		h = append(h, `"If-Match": '"1"'`)
	}

	if c.file != "" {
		h = append(h, `"Content-Type": "application/zip"`)
	}

	if len(h) > 0 {
		args = append(args, "headers={\n        "+strings.Join(h, ",\n        ")+",\n    }")
	}

	if c.body != nil {
		args = append(args, "json="+pythonText(c.body))
	}

	if c.file != "" {
		args = append(args, fmt.Sprintf("data=open(%q, \"rb\")", c.file))
	}
	end := "print(res.json())"

	switch {
	case c.save != "":
		end = fmt.Sprintf("open(%q, \"wb\").write(res.content)", c.save)
	case !c.json:
		end = "print(res.status_code)"
	}

	return imports + "\nimport requests\n\nres = requests." + strings.ToLower(c.method) + "(\n    " + strings.Join(args, ",\n    ") + ",\n)\n" + end
}

// pythonText writes a JSON value as a Python literal.
func pythonText(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case bool:
		return map[bool]string{true: "True", false: "False"}[x]
	case string:
		return strconv.Quote(x)
	case []any:
		var out []string
		for _, e := range x {
			out = append(out, pythonText(e))
		}

		return "[" + strings.Join(out, ", ") + "]"
	case map[string]any:
		var out []string
		for _, k := range slices.Sorted(mapKeys(x)) {
			out = append(out, strconv.Quote(k)+": "+pythonText(x[k]))
		}

		return "{" + strings.Join(out, ", ") + "}"
	}

	return jsonText(v)
}
