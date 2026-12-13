package handler

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"time"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/problem"
	"github.com/harehare/marquire/internal/store"
	"github.com/harehare/marquire/internal/telemetry"
)

const idempotencyTTL = 24 * time.Hour

var errRetry = newError(http.StatusConflict, problem.Conflict, "Conflict", "a request with this Idempotency-Key is in progress; retry")

// operationResult is what a mutating handler returns: the Operation it recorded.
type operationResult = store.Operation

// idempotent runs fn once per (account, key). A repeat with the same request returns the first
// Operation; a repeat with a different request is rejected. fn and the key are saved atomically,
// so a crash never leaves a created resource without its key, or the reverse.
func (s *Server) idempotent(ctx context.Context, orgID ids.OrgID, key, route string, request any, fn func(tx store.Store) (operationResult, error)) (gen.Operation, error) {
	body, err := json.Marshal(request)
	if err != nil {
		return gen.Operation{}, err
	}
	sum := sha256.Sum256(append([]byte(route+"\n"), body...))
	hash := hex.EncodeToString(sum[:])

	for attempt := 0; ; attempt++ {
		var out gen.Operation

		err := s.cfg.Store.Tx(ctx, func(tx store.Store) error {
			now := s.cfg.Now()

			prev, err := tx.GetIdempotency(ctx, orgID, key, now.Add(-idempotencyTTL))
			if err == nil {
				if prev.RequestHash != hash {
					return newError(http.StatusUnprocessableEntity, problem.IdempotencyKeyReused, "Unprocessable Content",
						"this Idempotency-Key was already used with a different request")
				}

				return json.Unmarshal(prev.Response, &out)
			}

			if err != store.ErrNotFound {
				return err
			}

			op, err := fn(tx)
			if err != nil {
				return err
			}
			out = toOperation(op)

			resp, err := json.Marshal(out)
			if err != nil {
				return err
			}

			if err := tx.PutIdempotency(ctx, store.Idempotency{OrgID: orgID, Key: key, RequestHash: hash, Response: resp, CreatedAt: now}); err != nil {
				if err == store.ErrAlreadyExists {
					return errRetry
				}

				return err
			}

			return nil
		})
		if err == errRetry && attempt == 0 {
			continue // a concurrent request with the same key committed first; replay it
		}

		return out, err
	}
}

// newOperation records the request's trace context so the job that runs later joins its trace.
func newOperation(ctx context.Context, orgID ids.OrgID, typ store.OperationType, target, resource string, now time.Time) store.Operation {
	return store.Operation{ID: ids.New(), OrgID: orgID, Type: typ, Target: target, Resource: resource,
		State: store.OperationPending, Step: "queued", Traceparent: telemetry.Traceparent(ctx), CreatedAt: now, UpdatedAt: now}
}

func toOperation(o store.Operation) gen.Operation {
	out := gen.Operation{Id: o.ID, Type: gen.OperationType(o.Type), Target: o.Target, State: gen.OperationState(o.State),
		Attempt: o.Attempt, CreateTime: o.CreatedAt, UpdateTime: &o.UpdatedAt, FinishTime: o.FinishedAt}
	if o.Resource != "" {
		out.Resource = &o.Resource
	}

	if o.Step != "" {
		out.Step = &o.Step
	}
	p := float32(o.Progress)
	out.Progress = &p

	if len(o.Error) > 0 {
		var pr gen.Problem
		if json.Unmarshal(o.Error, &pr) == nil {
			out.Error = &pr
		}
	}

	return out
}

func accepted(op gen.Operation) gen.OperationAcceptedJSONResponse {
	loc := "/v1/operations/" + op.Id
	return gen.OperationAcceptedJSONResponse{Body: op, Headers: gen.OperationAcceptedResponseHeaders{Location: &loc}}
}
