# ADR-0003: OpenAPI first, with oapi-codegen (strict server)

- Decision: `api/openapi.yaml` is the source of truth. `oapi-codegen` generates the types and the server interface into `internal/api/gen/`. Hand-written code lives in `internal/api/handler/`.
- Reason: one Go binary is enough, the strict server gives typed requests and responses, and contract tests need only the `kin-openapi` validation middleware.
- Alternatives: ogen (fast, but large output and many custom types), goa (DSL first, which goes against a spec-first approach), hand-written code.
- Dependencies: oapi-codegen, kin-openapi. Give the reason again when adding one.

## Update (stage 2)

- The server uses the standard `net/http` instead of `chi` (`oapi-codegen`'s `std-http-server` plus `strict-server`). Go 1.22 routing is enough, so one dependency fewer.
- Requests are also validated at run time (`kin-openapi`'s `openapi3filter`). Drift between spec and implementation is caught by contract tests that validate every response against the spec.
- `oapi-codegen` is pinned with a `tool` directive in `go.mod` (`go generate ./...` regenerates).
- No `:verb` in paths (the standard router cannot handle `{id}:verb`). Actions are sub-resources, such as `POST /operations/{id}/cancel`.
