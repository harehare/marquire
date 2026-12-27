package app

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"

	"github.com/harehare/marquire/internal/api/handler"
	"github.com/harehare/marquire/internal/problem"
	"github.com/harehare/marquire/internal/telemetry"
)

// Roles split the service into processes that share its store, so that one can stop without the
// other: gateways serve queries and wake databases, the control plane does everything else.
const (
	RoleAll     = "all" // one process, the default
	RoleGateway = "gateway"
	RoleControl = "control"
)

// checkRole refuses a role there is not, and a gateway that would make up secrets of its own: it
// could then verify no token, open no database's key and let in no agent.
func (s Settings) checkRole() error {
	switch s.Role {
	case RoleAll, RoleControl:
		return nil
	case RoleGateway:
	default:
		return fmt.Errorf("MARQUIRE_ROLE: %q is not a role: use %s, %s or %s", s.Role, RoleAll, RoleGateway, RoleControl)
	}

	for _, f := range []struct{ value, file, env string }{
		{s.Pepper, "pepper", "MARQUIRE_TOKEN_PEPPER"}, {s.AgentToken, "agent-token", "MARQUIRE_AGENT_TOKEN"},
	} {
		if f.value != "" {
			continue
		}

		if _, err := os.Stat(filepath.Join(s.DataDir, f.file)); errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("a gateway needs the control plane's secrets: set %s to the same value, or share its data directory and start the control plane first", f.env)
		} else if err != nil {
			return err
		}
	}

	return nil
}

// dataPaths are the routes that lead to a database.
var dataPaths = []string{
	"/v1/databases/{id}/sql", "/v1/databases/{id}/sql/batch", "/v1/databases/{id}/sql/transaction",
	"/v1/search", "/v1/databases/{id}/search", "/v1/databases/{id}/documents", "/v1/databases/{id}/documents/content",
	"/v1/databases/{id}/documents/history", "/v1/databases/{id}/documents/deleted", "/v1/databases/{id}/documents/restore", "/v1/databases/{id}/import",
}

func healthz(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte("ok\n"))
}

// forRole narrows what the whole service answers to what this process is for. A request for the
// other one is told so, rather than served: that would hide a proxy sending it the wrong way until
// the day the other process is what is left.
func (s Settings) forRole(all http.Handler, data, agents http.Handler, a *handler.Authenticator, tel *telemetry.Telemetry, metricsToken string) http.Handler {
	misdirected := func(detail string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			a.Problem(w, r, http.StatusMisdirectedRequest, problem.BadRequest, "Misdirected Request", detail, 0)
		}
	}
	mux := http.NewServeMux()

	switch s.Role {
	case RoleControl:
		mux.Handle("/", all)

		for _, p := range dataPaths {
			mux.HandleFunc(p, misdirected("this process is the control plane; a gateway serves queries and documents"))
		}
	case RoleGateway:
		for _, p := range dataPaths {
			mux.Handle(p, data)
		}
		mux.Handle("/agent/v1/", agents)
		mux.Handle("/metrics", tel.MetricsHandler(metricsToken))
		mux.HandleFunc("GET /healthz", healthz)
		mux.HandleFunc("/", misdirected("this process is a gateway, for queries and documents; the control plane serves the rest"))
	default:
		return all
	}

	return mux
}

func (s Settings) logRole(log *slog.Logger) {
	if s.Role != RoleAll {
		log.Info("running as one part of the service", "role", s.Role, "agent", "none in this process: run `marquire agent` with every gateway and the control plane in -cp")
	}
}
