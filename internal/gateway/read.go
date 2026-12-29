package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/checks"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/problem"
)

type insideKey struct{}

// Read runs a statement for the service itself. It is a request like any other of the organization: it
// passes the same limits, is counted, starts the database, and has the reader's key.
func (g *Gateway) Read(ctx context.Context, org ids.OrgID, id ids.DatabaseID, sql string) ([]byte, error) {
	var (
		answer []byte
		err    error
		asked  bool
	)
	rt := route{path: "/sql", scope: gen.DbRead, reads: true, handle: func(g *Gateway, w http.ResponseWriter, r *http.Request, _ ids.OrgID, t target) bool {
		var status int
		asked = true

		if status, _, answer, err = g.ask(r.Context(), t, sql); errors.Is(err, errLargeAnswer) {
			err = &checks.SQLError{Detail: "the answer is too large"}
			return false
		} else if err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return true
		}
		w.WriteHeader(status)

		switch {
		case status >= 500:
			err = &checks.Unavailable{Status: status, Code: problem.UpstreamUnavailable, Detail: "the database failed to answer"}
		case status >= 300:
			var p struct{ Error string }

			if json.Unmarshal(answer, &p) != nil || p.Error == "" {
				p.Error = "the database refused the statement"
			}
			err = &checks.SQLError{Detail: p.Error}
		}

		return status >= 500
	}}
	caller := &Caller{OrgID: org, Can: func(s gen.Scope) bool { return s == gen.DbRead }}

	r, reqErr := http.NewRequestWithContext(context.WithValue(ctx, insideKey{}, caller), http.MethodPost, "/v1/databases/"+string(id)+"/sql", http.NoBody)
	if reqErr != nil {
		return nil, reqErr
	}
	r.SetPathValue("id", string(id))
	ans := &answerBuffer{header: http.Header{}}
	g.serve(ans, r, rt)

	if asked {
		return answer, err
	}

	if ctx.Err() != nil {
		return nil, &checks.Unavailable{Status: http.StatusServiceUnavailable, Code: problem.ColdStartTimeout, Detail: "the database did not start in time"}
	}
	var p struct{ Type, Detail string }
	_ = json.Unmarshal(ans.body.Bytes(), &p)

	return nil, &checks.Unavailable{Status: ans.status, Code: problem.Code(strings.TrimPrefix(p.Type, "urn:marquire:problem:")), Detail: p.Detail}
}
