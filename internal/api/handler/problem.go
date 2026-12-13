package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/problem"
)

// Error is an API error rendered as RFC 9457 problem+json.
type Error struct {
	Status int
	Code   problem.Code
	Title  string
	Detail string
	Fields []gen.FieldError
	Header http.Header
	// RetryAfter, when set, is sent as Retry-After and retry_after_seconds.
	RetryAfter time.Duration
}

func (e *Error) Error() string { return string(e.Code) + ": " + e.Detail }

func newError(status int, code problem.Code, title, detail string) *Error {
	return &Error{Status: status, Code: code, Title: title, Detail: detail}
}

func errNotFound(what string) *Error {
	return newError(http.StatusNotFound, problem.NotFound, "Not Found", what+" not found")
}

func errForbidden(detail string) *Error {
	return newError(http.StatusForbidden, problem.Forbidden, "Forbidden", detail)
}

func errConflict(detail string) *Error {
	return newError(http.StatusConflict, problem.Conflict, "Conflict", detail)
}

func errInvalid(field, msg string) *Error {
	e := newError(http.StatusUnprocessableEntity, problem.InvalidRequest, "Invalid Request", msg)
	e.Fields = []gen.FieldError{{Field: field, Message: msg}}

	return e
}

func errTooMany(wait time.Duration) *Error {
	e := newError(http.StatusTooManyRequests, problem.TooManyRequests, "Too Many Requests", "too many attempts; try again later")
	e.RetryAfter = wait

	return e
}

func errQuota(what string, limit int) *Error {
	return newError(http.StatusForbidden, problem.QuotaExceeded, "Quota Exceeded",
		fmt.Sprintf("the plan allows at most %d %s", limit, what))
}

func errStorageFull(limit int64) *Error {
	return newError(http.StatusForbidden, problem.QuotaExceeded, "Quota Exceeded",
		fmt.Sprintf("the plan allows at most %d bytes of databases and backups; delete a database or a backup", limit))
}

func errUnauthorized() *Error {
	e := newError(http.StatusUnauthorized, problem.Unauthorized, "Unauthorized", "a valid bearer token is required")
	e.Header = http.Header{"Www-Authenticate": {`Bearer realm="marquire"`}}

	return e
}

// errUnavailable is for a failure of something we depend on (the store). It is not the
// caller's fault, so it must not look like a rejected credential: clients retry a 503 and drop a 401.
func errUnavailable() *Error {
	e := newError(http.StatusServiceUnavailable, problem.ServiceUnavailable, "Service Unavailable", "the service cannot reach its database right now; retry shortly")
	e.RetryAfter = 2 * time.Second

	return e
}

func (e *Error) problem(instance string) gen.Problem {
	p := gen.Problem{Type: "urn:marquire:problem:" + string(e.Code), Title: e.Title, Status: e.Status, Instance: &instance}
	if e.Detail != "" {
		p.Detail = &e.Detail
	}

	if len(e.Fields) > 0 {
		p.Errors = &e.Fields
	}

	if e.RetryAfter > 0 {
		secs := int((e.RetryAfter + time.Second - 1) / time.Second)
		p.RetryAfterSeconds = &secs
	}

	return p
}

func writeProblem(w http.ResponseWriter, r *http.Request, e *Error) {
	for k, v := range e.Header {
		w.Header()[k] = v
	}

	if e.RetryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int((e.RetryAfter+time.Second-1)/time.Second)))
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(e.Status)
	_ = json.NewEncoder(w).Encode(e.problem(r.URL.Path))
}

// responseError renders a handler error. Unknown errors become a generic 500 so internals never leak.
func responseError(log *slog.Logger) func(http.ResponseWriter, *http.Request, error) {
	return func(w http.ResponseWriter, r *http.Request, err error) {
		var e *Error
		if !errors.As(err, &e) {
			log.Error("internal error", "method", r.Method, "path", r.URL.Path, "err", err)
			e = newError(http.StatusInternalServerError, problem.Internal, "Internal Server Error", "")
		}
		writeProblem(w, r, e)
	}
}

// requestError renders a malformed request (bad JSON, bad parameter) as 400.
func requestError(w http.ResponseWriter, r *http.Request, err error) {
	writeProblem(w, r, newError(http.StatusBadRequest, problem.BadRequest, "Bad Request", "malformed request"))
}
