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

func TestOrgsAndMaintenance(t *testing.T) {
	startService(t)

	if out := must(t, maintenanceCmd, "show"); !strings.Contains(out, "any time") {
		t.Fatalf("show: %q", out)
	}
	must(t, maintenanceCmd, "set", "sat,sun", "03:00", "-for", "90m")

	if out := must(t, maintenanceCmd, "show"); !strings.Contains(out, "03:00 UTC for 1h30m0s") {
		t.Fatalf("show: %q", out)
	}
	must(t, maintenanceCmd, "clear")

	must(t, orgCmd, "create", "second-org")

	if out := must(t, orgCmd, "rename", "first-org"); !strings.Contains(out, "renamed to first-org") {
		t.Fatalf("org rename: %q", out)
	}

	_, _, err := run(t, orgCmd, "delete", "first-org")
	wantErr(t, err, "only an owner who signed in")

	if out := must(t, orgCmd, "ls"); !strings.Contains(out, "second-org") {
		t.Fatalf("org ls: %q", out)
	}
}
