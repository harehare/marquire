package agentapi_test

import (
	"context"
	"testing"
)

// What an agent says of its host arrives with its poll; an agent that says nothing is unknown.
func TestPollCarriesCapacity(t *testing.T) {
	st, _, c := setup(t, "secret")
	ctx := context.Background()

	if _, _, _, err := c.Work(ctx, "a1", "", 0); err != nil {
		t.Fatal(err)
	}

	if got, err := st.ListAgents(ctx); err != nil || len(got) != 1 || got[0].FreeBytes != -1 {
		t.Fatalf("%+v %v", got, err)
	}

	c.Capacity = func() (int64, int) { return 7 << 30, 12 }
	if _, _, _, err := c.Work(ctx, "a1", "", 0); err != nil {
		t.Fatal(err)
	}

	if got, err := st.ListAgents(ctx); err != nil || got[0].FreeBytes != 7<<30 || got[0].MaxDatabases != 12 {
		t.Fatalf("%+v %v", got, err)
	}
}
