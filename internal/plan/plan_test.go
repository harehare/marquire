package plan

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func use(t *testing.T, file string) error {
	t.Helper()
	t.Cleanup(func() { _ = Load("") })

	path := ""
	if file != "" {
		path = filepath.Join(t.TempDir(), "plans.json")
		if err := os.WriteFile(path, []byte(file), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	return Load(path)
}

func TestBuiltInPlans(t *testing.T) {
	if err := use(t, ""); err != nil {
		t.Fatal(err)
	}

	if l := For("pro", Override{}); l.MaxDatabases != 50 || l.DBMemoryBytes != 2<<30 || l.DBCPUs != 2 {
		t.Errorf("pro: %+v", l)
	}

	if For("nope", Override{}) != For("free", Override{}) {
		t.Error("an unknown plan is not free")
	}
}

func TestFileAddsAndChangesPlans(t *testing.T) {
	err := use(t, `{"plans": {
		"team": {"max_databases": 200, "max_storage_bytes": "100GiB", "db_memory_bytes": "4GiB", "db_cpus": 4},
		"free": {"max_databases": 1}
	}}`)
	if err != nil {
		t.Fatal(err)
	}

	team := For("team", Override{})
	// What a plan leaves out is the free plan's (the built-in one: the file changed only one field of it).
	if team.MaxDatabases != 200 || team.MaxStorageBytes != 100*(1<<30) || team.DBMemoryBytes != 4<<30 || team.DBCPUs != 4 || team.MaxMembers != 3 {
		t.Errorf("team: %+v", team)
	}

	if free := For("free", Override{}); free.MaxDatabases != 1 || free.MaxMembers != 3 {
		t.Errorf("free: %+v", free)
	}

	if !Exists("team") || Exists("gold") {
		t.Error("Exists")
	}
}

func TestFileErrors(t *testing.T) {
	for name, file := range map[string]string{
		"unknown field":  `{"plans": {"x": {"max_database": 3}}}`,
		"negative":       `{"plans": {"x": {"max_tokens": -1}}}`,
		"too little ram": `{"plans": {"x": {"db_memory_bytes": "1MiB"}}}`,
		"bad size":       `{"plans": {"x": {"max_storage_bytes": "lots"}}}`,
		"not json":       `plans:`,
		"cpus too many":  `{"plans": {"x": {"db_cpus": 1000}}}`,
	} {
		if err := use(t, file); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}

	if err := use(t, `{"plans": {"x": {"db_cpus": 1000}}}`); err != nil && !strings.Contains(err.Error(), "x") {
		t.Errorf("the plan is not named: %v", err)
	}
}

func TestOverrideWinsAndZeroKeeps(t *testing.T) {
	if err := use(t, ""); err != nil {
		t.Fatal(err)
	}

	n, mem := 7, int64(512<<20)
	l := For("free", Override{MaxDatabases: &n, DBMemoryBytes: &mem})

	if l.MaxDatabases != 7 || l.DBMemoryBytes != 512<<20 || l.MaxMembers != 3 || l.DBCPUs != 0.5 {
		t.Errorf("%+v", l)
	}

	if (Override{}).IsZero() != true || (Override{MaxDatabases: &n}).IsZero() {
		t.Error("IsZero")
	}

	bad := int64(1)
	if (Override{DBMemoryBytes: &bad}).Validate() == nil {
		t.Error("1 byte of memory accepted")
	}
}
