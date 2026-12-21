package store_test

import (
	"encoding/json"
	"testing"

	"github.com/harehare/marquire/internal/store"
)

func TestADatabaseIsProtectedOnlyWhenSaidSo(t *testing.T) {
	on, off := true, false

	for _, c := range []struct {
		cfg  store.DatabaseConfig
		want bool
	}{
		{store.DatabaseConfig{}, false},
		{store.DatabaseConfig{Protected: &off}, false},
		{store.DatabaseConfig{Protected: &on}, true},
	} {
		if got := c.cfg.IsProtected(); got != c.want {
			t.Errorf("%+v: %v, want %v", c.cfg, got, c.want)
		}
	}
}

// The setting is kept in the config's JSON: it survives, an old config without it reads as not
// protected, and not being protected leaves the field out.
func TestProtectionSurvivesTheConfigsJSON(t *testing.T) {
	on := true
	b, err := json.Marshal(store.DatabaseConfig{Protected: &on})

	if err != nil || string(b) != `{"protected":true}` {
		t.Fatalf("%s %v", b, err)
	}

	var back store.DatabaseConfig
	if err := json.Unmarshal(b, &back); err != nil || !back.IsProtected() {
		t.Fatalf("%+v %v", back, err)
	}

	var old store.DatabaseConfig
	if err := json.Unmarshal([]byte(`{"timeout_s":5,"replicated":true}`), &old); err != nil || old.IsProtected() {
		t.Fatalf("%+v %v", old, err)
	}

	if b, _ := json.Marshal(store.DatabaseConfig{}); string(b) != `{}` {
		t.Fatalf("%s", b)
	}
}
