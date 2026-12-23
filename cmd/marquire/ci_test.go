package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// With no stored secret, a workflow's commands get their token from the runner's word for it.
func TestCommandsInAWorkflowSignInByTrust(t *testing.T) {
	var runner, service *httptest.Server

	runner = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer runner-secret" || r.URL.Query().Get("audience") != service.URL {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"value": "identity"})
	}))
	defer runner.Close()

	service = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)

		if r.URL.Path != "/v1/auth/github-actions" || body["trust_id"] != "t1" || body["id_token"] != "identity" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"secret":"short-lived"}`))
	}))
	defer service.Close()

	t.Setenv("MARQUIRE_CONFIG", t.TempDir()+"/config.json")
	t.Setenv("MARQUIRE_URL", service.URL)
	t.Setenv("MARQUIRE_TOKEN", "")
	t.Setenv("MARQUIRE_CI_TRUST", "t1")
	t.Setenv("ACTIONS_ID_TOKEN_REQUEST_URL", runner.URL+"/token?api-version=2")
	t.Setenv("ACTIONS_ID_TOKEN_REQUEST_TOKEN", "runner-secret")

	c, err := api()
	if err != nil || c.Token != "short-lived" {
		t.Fatalf("%v", err)
	}

	if out := strings.TrimSpace(must(t, ciCmd, "token")); out != "short-lived" {
		t.Fatalf("ci token: %q", out)
	}

	// A fork's pull request gets no identity token: say why, rather than "not signed in".
	t.Setenv("ACTIONS_ID_TOKEN_REQUEST_URL", "")
	_, err = api()
	wantErr(t, err, "id-token: write")
}
