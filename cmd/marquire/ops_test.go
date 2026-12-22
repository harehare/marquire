package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestListingsAndPolicies(t *testing.T) {
	startService(t)
	mustDB(t, "create", "docs")

	asJSON = true
	var dbs []map[string]any
	if err := json.Unmarshal([]byte(mustDB(t, "ls")), &dbs); err != nil || len(dbs) != 1 || dbs[0]["name"] != "docs" {
		t.Fatalf("db ls --json: %v %v", dbs, err)
	}

	if got := mustDB(t, "deleted"); got != "[]" {
		t.Fatalf("db deleted --json = %q", got)
	}
	asJSON = false

	if out := must(t, opCmd, "ls", "docs"); !strings.Contains(out, "create_database") {
		t.Fatalf("op ls: %s", out)
	}

	if out := must(t, backupCmd, "policy", "docs"); strings.TrimSpace(out) != "off" {
		t.Fatalf("policy: %q", out)
	}
	must(t, backupCmd, "policy", "docs", "-every", "24h", "-keep", "3")

	if out := must(t, backupCmd, "policy", "docs"); !strings.Contains(out, "every 24h0m0s, keeping 3") {
		t.Fatalf("policy: %q", out)
	}
	must(t, backupCmd, "policy", "docs", "-off")

	if out := must(t, allowlistCmd, "show"); !strings.Contains(out, "any address") {
		t.Fatalf("allowlist: %q", out)
	}

	if out := must(t, allowlistCmd, "set", "127.0.0.0/8"); !strings.Contains(out, "127.0.0.0/8") {
		t.Fatalf("allowlist: %q", out)
	}
	must(t, allowlistCmd, "clear")

	// A list that would shut its own author out is refused.
	if _, _, err := run(t, allowlistCmd, "set", "10.0.0.0/8"); err == nil {
		t.Fatal("locked itself out")
	}
}
