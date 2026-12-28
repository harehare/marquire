package app_test

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"

	"github.com/harehare/marquire/client"
	"github.com/harehare/marquire/internal/app"
)

func TestRealMqdbSearchesJapaneseWords(t *testing.T) {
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

	if err := c.PutDocument(ctx, db.ID, "a.md", "本番環境へのデプロイに失敗した場合はロールバックする。\n\nThe rollback plan.\n"); err != nil {
		t.Fatal(err)
	}

	// Words apart in the text, so that only the full-text index can find them.
	for _, q := range []string{"デプロイ ロールバック", "rollback plan"} {
		hits, err := c.Search(ctx, db.ID, q, 10)
		if err != nil || len(hits) != 1 {
			t.Fatalf("%s: %v %v", q, hits, err)
		}
	}
}
