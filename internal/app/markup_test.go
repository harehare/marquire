package app_test

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/harehare/marquire/client"
	"github.com/harehare/marquire/internal/app"
)

func TestRealMqdbReadsInlineMarkup(t *testing.T) {
	bin := mqdbBin(t)
	dir := filepath.Join(t.TempDir(), "data")

	a := open(t, app.Settings{DataDir: dir, ProvisionerURL: "agent:", MqdbBin: bin})
	defer a.Close()

	srv := httptest.NewServer(a.Handler)
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup

	wg.Add(2)
	go func() { defer wg.Done(); a.RunJobs(ctx) }()
	go func() { defer wg.Done(); _ = a.RunAgent(ctx, srv.URL) }()

	defer func() { cancel(); wg.Wait() }()

	c := client.New(srv.URL, signupVerified(t, a, dir))

	db, err := c.CreateDatabaseWith(ctx, client.DatabaseSpec{Name: "docs"})
	if err != nil {
		t.Fatal(err)
	}

	const section = "## The **rollback** `plan`\n\nsee [steps](b.md)\n"
	if err := c.PutDocument(ctx, db.ID, "a.md", "# A\n\n"+section+"\n## Next\n\nlast\n"); err != nil {
		t.Fatal(err)
	}

	whole, _, err := c.ReadDocument(ctx, db.ID, "a.md")
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(whole, "[steps](b.md)") {
		t.Skip("this mq-db does not keep inline markup")
	}

	got, found, err := c.ReadSection(ctx, db.ID, "a.md", "a/the-rollback-plan")
	if err != nil || !found || got != section {
		t.Fatalf("%q %v %v", got, found, err)
	}
}
