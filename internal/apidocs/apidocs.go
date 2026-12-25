// Package apidocs renders the OpenAPI document as a reference page the service itself serves.
// It is plain HTML and one stylesheet, complete without script. One script of our own adds search,
// copy buttons and trying the operations that only read. The policy allows nothing from elsewhere.
package apidocs

import (
	"bytes"
	"cmp"
	_ "embed"
	"fmt"
	"html/template"
	"net/http"
	"slices"
	"strings"

	"github.com/getkin/kin-openapi/openapi3"
)

//go:embed style.css
var styleCSS []byte

//go:embed app.js
var appJS []byte

//go:embed page.html
var pageHTML string

// Handler serves the reference at /api, its stylesheet and script, and the document itself at
// /v1/openapi.yaml. spec is the OpenAPI YAML.
func Handler(spec []byte) (http.Handler, error) {
	page, err := Render(spec)
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	headers := func(w http.ResponseWriter, ct string) {
		h := w.Header()
		h.Set("Content-Type", ct)
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'self' https://fonts.googleapis.com; font-src https://fonts.gstatic.com; img-src 'self'; script-src 'self'; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-cache")
	}
	mux.HandleFunc("GET /api", func(w http.ResponseWriter, _ *http.Request) {
		headers(w, "text/html; charset=utf-8")
		_, _ = w.Write(page)
	})
	mux.HandleFunc("GET /api/style.css", func(w http.ResponseWriter, _ *http.Request) {
		headers(w, "text/css; charset=utf-8")
		_, _ = w.Write(styleCSS)
	})
	mux.HandleFunc("GET /api/app.js", func(w http.ResponseWriter, _ *http.Request) {
		headers(w, "text/javascript; charset=utf-8")
		_, _ = w.Write(appJS)
	})
	mux.HandleFunc("GET /v1/openapi.yaml", func(w http.ResponseWriter, _ *http.Request) {
		headers(w, "application/yaml; charset=utf-8")
		w.Header().Set("Access-Control-Allow-Origin", "*") // a public document: tools in a browser may read it
		_, _ = w.Write(spec)
	})

	return mux, nil
}

// Render returns the reference page for an OpenAPI document.
func Render(spec []byte) ([]byte, error) {
	doc, err := openapi3.NewLoader().LoadFromData(spec)
	if err != nil {
		return nil, fmt.Errorf("apidocs: %w", err)
	}
	v := build(doc)

	var buf bytes.Buffer
	if err := template.Must(template.New("page").Funcs(template.FuncMap{"lower": strings.ToLower, "text": inlineCode}).Parse(pageHTML)).Execute(&buf, v); err != nil {
		return nil, err
	}

	return buf.Bytes(), nil
}

// inlineCode escapes a description and shows what is between backticks as code.
func inlineCode(s string) template.HTML {
	parts := strings.Split(template.HTMLEscapeString(s), "`")
	if len(parts)%2 == 0 { // a backtick without its pair
		return template.HTML(strings.Join(parts, "`")) //nolint:gosec // escaped above
	}

	for i := 1; i < len(parts); i += 2 {
		parts[i] = "<code>" + parts[i] + "</code>"
	}

	return template.HTML(strings.Join(parts, "")) //nolint:gosec // escaped above
}

type view struct {
	Title, Version, Description string
	Base                        string
	Groups                      []group
	Schemas                     []schemaView
}

type group struct {
	Tag, Anchor string
	Ops         []opView
}

type opView struct {
	ID, Method, Path, Summary, Description string
	Public                                 bool
	Params                                 []paramView
	Body                                   *bodyView
	Responses                              []respView
	Examples                               []exampleView
	// Try is set for an operation that only reads and answers with JSON.
	Try bool
}

type paramView struct {
	Name, In, Type, Description string
	Required                    bool
	Placeholder                 string
}

type bodyView struct {
	Type   typeRef
	Fields []fieldView
}

type respView struct {
	Status, Description string
	Type                *typeRef
	Headers             []string
}

type typeRef struct {
	Text string
	Ref  string // a schema name to link to
}

type fieldView struct {
	Name        string
	Type        typeRef
	Required    bool
	Description string
}

type schemaView struct {
	Name, Description string
	Type              typeRef
	Fields            []fieldView
	Enum              []string
}

var methodOrder = []string{"get", "post", "put", "patch", "delete"}

func build(doc *openapi3.T) view {
	v := view{Title: doc.Info.Title, Version: doc.Info.Version, Description: doc.Info.Description, Base: "/v1"}
	if len(doc.Servers) > 0 {
		v.Base = doc.Servers[0].URL
	}
	byTag := map[string][]opView{}

	if doc.Paths == nil {
		doc.Paths = openapi3.NewPaths()
	}

	for _, path := range slices.Sorted(mapKeys(doc.Paths.Map())) {
		item := doc.Paths.Value(path)
		for _, m := range methodOrder {
			op := item.GetOperation(strings.ToUpper(m))
			if op == nil {
				continue
			}

			tag := "other"
			if len(op.Tags) > 0 {
				tag = op.Tags[0]
			}
			byTag[tag] = append(byTag[tag], operation(doc, m, path, item, op))
		}
	}
	seen := map[string]bool{}

	add := func(tag string) {
		if ops, ok := byTag[tag]; ok && !seen[tag] {
			seen[tag] = true
			v.Groups = append(v.Groups, group{Tag: tag, Anchor: "tag-" + tag, Ops: ops})
		}
	}
	for _, t := range doc.Tags {
		add(t.Name)
	}

	for _, t := range slices.Sorted(mapKeys(byTag)) {
		add(t)
	}

	if doc.Components == nil {
		return v
	}

	for _, name := range slices.Sorted(mapKeys(doc.Components.Schemas)) {
		s := doc.Components.Schemas[name].Value
		sv := schemaView{Name: name, Description: s.Description, Type: typeOf(doc.Components.Schemas[name], true)}

		sv.Fields = fields(s)
		for _, e := range s.Enum {
			sv.Enum = append(sv.Enum, fmt.Sprint(e))
		}
		v.Schemas = append(v.Schemas, sv)
	}

	return v
}

func operation(doc *openapi3.T, method, path string, item *openapi3.PathItem, op *openapi3.Operation) opView {
	o := opView{ID: op.OperationID, Method: strings.ToUpper(method), Path: path, Summary: op.Summary, Description: op.Description}
	// An operation is public if it says security: [] ; otherwise the document's default applies.
	o.Public = op.Security != nil && len(*op.Security) == 0
	for _, list := range []openapi3.Parameters{item.Parameters, op.Parameters} {
		for _, p := range list {
			o.Params = append(o.Params, paramView{Name: p.Value.Name, In: p.Value.In, Type: typeOf(p.Value.Schema, false).Text, Description: p.Value.Description, Required: p.Value.Required, Placeholder: hint(path, p.Value)})
		}
	}

	if op.RequestBody != nil {
		if mt := op.RequestBody.Value.Content.Get("application/json"); mt != nil && mt.Schema != nil {
			o.Body = &bodyView{Type: typeOf(mt.Schema, true), Fields: fields(mt.Schema.Value)}
		}
	}

	codes := op.Responses.Map()
	for _, code := range slices.SortedFunc(mapKeys(codes), func(a, b string) int { return cmp.Compare(statusKey(a), statusKey(b)) }) {
		r := codes[code].Value

		rv := respView{Status: code, Description: deref(r.Description)}
		for _, h := range slices.Sorted(mapKeys(r.Headers)) {
			rv.Headers = append(rv.Headers, h)
		}

		for _, ct := range slices.Sorted(mapKeys(r.Content)) {
			if s := r.Content[ct].Schema; s != nil {
				t := typeOf(s, true)
				rv.Type = &t
				break
			}
		}
		o.Responses = append(o.Responses, rv)
		o.Try = o.Try || method == "get" && code == "200" && r.Content.Get("application/json") != nil
	}
	o.Examples = examples(method, path, item, op, o.Public)

	return o
}

// hint is what an empty input for the parameter shows.
func hint(path string, p *openapi3.Parameter) string {
	switch t := typeOf(p.Schema, false).Text; {
	case p.In == "path":
		return placeholder(path, p.Name)
	case p.Schema != nil && p.Schema.Value != nil && p.Schema.Value.Default != nil:
		return fmt.Sprint(p.Schema.Value.Default)
	default:
		return strings.TrimPrefix(t, "one of ")
	}
}

func statusKey(c string) string {
	if c == "default" {
		return "999"
	}

	return c
}

func deref(s *string) string {
	if s == nil {
		return ""
	}

	return *s
}

func mapKeys[M ~map[K]V, K cmp.Ordered, V any](m M) func(yield func(K) bool) {
	return func(yield func(K) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// typeOf describes a schema in a few words. A reference becomes a link to its definition.
func typeOf(s *openapi3.SchemaRef, link bool) typeRef {
	if s == nil || s.Value == nil {
		return typeRef{Text: "any"}
	}

	if s.Ref != "" {
		name := s.Ref[strings.LastIndex(s.Ref, "/")+1:]
		if link {
			return typeRef{Text: name, Ref: name}
		}

		return typeRef{Text: typeOf(&openapi3.SchemaRef{Value: s.Value}, false).Text}
	}

	v := s.Value
	if len(v.AllOf) == 1 { // a reference with its own description
		return typeOf(v.AllOf[0], link)
	}

	t := v.Type.Slice()
	switch {
	case len(t) > 0 && t[0] == "array":
		item := typeOf(v.Items, link)
		return typeRef{Text: "array of " + item.Text, Ref: item.Ref}
	case len(v.Enum) > 0:
		var vals []string
		for _, e := range v.Enum {
			vals = append(vals, fmt.Sprint(e))
		}

		return typeRef{Text: "one of " + strings.Join(vals, ", ")}
	case len(t) > 0:
		txt := t[0]
		if v.Format != "" {
			txt += " (" + v.Format + ")"
		}

		return typeRef{Text: txt}
	}

	return typeRef{Text: "any"}
}

// fields lists an object's properties, with the ones in allOf parts merged in.
func fields(s *openapi3.Schema) []fieldView {
	if s == nil {
		return nil
	}
	props := map[string]*openapi3.SchemaRef{}
	required := map[string]bool{}
	var collect func(*openapi3.Schema)
	collect = func(x *openapi3.Schema) {
		for _, a := range x.AllOf {
			if a.Value != nil && a.Ref == "" {
				collect(a.Value)
			}
		}

		for k, p := range x.Properties {
			props[k] = p
		}

		for _, r := range x.Required {
			required[r] = true
		}
	}
	collect(s)
	var out []fieldView

	for _, name := range slices.Sorted(mapKeys(props)) {
		p := props[name]

		desc := ""
		if p.Value != nil {
			desc = p.Value.Description
		}
		out = append(out, fieldView{Name: name, Type: typeOf(p, true), Required: required[name], Description: desc})
	}
	// Required fields first, in a stable order, is what a reader wants.
	slices.SortStableFunc(out, func(a, b fieldView) int {
		switch {
		case a.Required && !b.Required:
			return -1
		case !a.Required && b.Required:
			return 1
		}

		return 0
	})

	return out
}
