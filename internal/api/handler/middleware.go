package handler

import (
	"errors"
	"github.com/harehare/marquire/internal/ids"
	"net/http"
	"strings"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/mcpserver"
	"github.com/harehare/marquire/internal/problem"
)

const maxBodyBytes = 1 << 20

// secure authenticates the caller, then validates the request against the OpenAPI spec.
func (s *Server) secure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		route, params, err := s.router.FindRoute(r)
		if err != nil {
			next.ServeHTTP(w, r) // unknown path or method: let the mux answer
			return
		}

		ctx := s.withClientIP(r)
		if sec := route.Operation.Security; sec == nil || len(*sec) > 0 {
			p, e := s.authenticate(r)
			if e != nil {
				writeProblem(w, r, e)
				return
			}

			// The exceptions are for the console; the MCP server's calls get none.
			method := r.Method
			if mcpserver.InProcess(r.Context()) {
				method = ""
			}

			if e := p.refused(method, route.Path); e != nil {
				writeProblem(w, r, e)
				return
			}

			if e := limitedTokenRoute(p, r.Method, route.Path, params["id"]); e != nil {
				writeProblem(w, r, e)
				return
			}

			if strings.HasPrefix(route.Path, "/databases/{id}") {
				if p = p.onDatabase(ids.DatabaseID(params["id"])); p == nil {
					writeProblem(w, r, errNotFound("database"))
					return
				}
			}
			ctx = withPrincipal(ctx, p)
		}
		// A client may name a type for a body it does not send; where the body is optional, that
		// is not sending one.
		if r.ContentLength == 0 {
			r.Header.Del("Content-Type")
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)

		in := &openapi3filter.RequestValidationInput{
			Request: r.WithContext(ctx), PathParams: params, Route: route,
			// Error details must never echo the submitted value (it may be a password).
			Options: &openapi3filter.Options{
				AuthenticationFunc:      openapi3filter.NoopAuthenticationFunc,
				SchemaValidationOptions: []openapi3.SchemaValidationOption{openapi3.DisableSchemaErrorDetails()},
			},
		}
		if err := openapi3filter.ValidateRequest(ctx, in); err != nil {
			writeProblem(w, r, validationError(err))
			return
		}
		next.ServeHTTP(w, in.Request)
	})
}

// limitedTokenRoute keeps a token limited to some databases inside them. It may read its own
// identity, list databases and alerts (the handlers narrow the lists), use the routes of its databases and
// their branches, and follow an operation on one (the handler checks which); everything else, which could reach other databases or the organization, is refused.
func limitedTokenRoute(p *principal, method, path, id string) *Error {
	if p.dbs == nil {
		return nil
	}

	switch {
	case method == http.MethodGet && (path == "/me" || path == "/databases" || path == "/alerts" || path == "/operations/{id}"):
		return nil
	case strings.HasPrefix(path, "/databases/{id}") && path != "/databases/{id}/restore" && path != "/databases/{id}/detach":
		if p.mayUse(ids.DatabaseID(id)) {
			return nil
		}

		return errNotFound("database")
	}

	return errForbidden("this token is limited to specific databases and cannot do that")
}

func validationError(err error) *Error {
	e := newError(http.StatusBadRequest, problem.BadRequest, "Bad Request", "request does not match the API schema")
	var walk func(error)
	walk = func(err error) {
		var multi openapi3.MultiError

		var se *openapi3.SchemaError
		switch {
		case errors.As(err, &multi):
			for _, inner := range multi {
				walk(inner)
			}
		case errors.As(err, &se):
			e.Fields = append(e.Fields, gen.FieldError{Field: "/" + strings.Join(se.JSONPointer(), "/"), Message: se.Reason})
		}
	}
	walk(err)

	var re *openapi3filter.RequestError
	if len(e.Fields) == 0 && errors.As(err, &re) && re.Parameter != nil {
		e.Fields = append(e.Fields, gen.FieldError{Field: re.Parameter.Name, Message: re.Reason})
	}

	return e
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (w *statusRecorder) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

// accessLog logs one line per request. It never logs headers or bodies, which carry secrets.
func (s *Server) accessLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		s.cfg.Logger.InfoContext(r.Context(), "request", "method", r.Method, "path", r.URL.Path, "status", rec.status, "duration_ms", time.Since(start).Milliseconds())
	})
}
