package provider_test

import (
	"context"
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/harehare/marquire/client"
	"github.com/harehare/marquire/internal/app"
	"github.com/harehare/marquire/terraform/internal/provider"
)

var factories = map[string]func() (tfprotov6.ProviderServer, error){
	"marquire": providerserver.NewProtocol6WithError(provider.New("test")()),
}

// start runs the real service (fake provisioner, SQLite), points the provider at it with a
// verified account and returns a client for the same account.
func start(t *testing.T) *client.Client {
	t.Helper()

	if os.Getenv("TF_ACC") == "" {
		t.Skip("set TF_ACC=1 to run acceptance tests")
	}
	dir := filepath.Join(t.TempDir(), "data")

	a, err := app.Open(context.Background(), app.Settings{DataDir: dir, ProvisionerURL: "fake:" + filepath.Join(dir, "plane")}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); a.Close() })

	go a.RunJobs(ctx)
	srv := httptest.NewServer(a.Handler)
	t.Cleanup(srv.Close)

	c := client.New(srv.URL, "")
	res, err := c.Signup(ctx, "user@example.com", "a long enough pass", "")
	if err != nil {
		t.Fatal(err)
	}
	c.Token = res.Secret()

	files, _ := filepath.Glob(filepath.Join(dir, "mailbox", "*.txt"))
	if len(files) != 1 {
		t.Fatalf("mailbox = %v", files)
	}
	text, _ := os.ReadFile(files[0])

	tok := regexp.MustCompile(`(?m)^\s+([a-z2-7]{26})$`).FindSubmatch(text)
	if tok == nil {
		t.Fatalf("no verification token in %s", text)
	}

	if err := c.VerifyEmail(ctx, string(tok[1])); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MARQUIRE_URL", srv.URL)
	t.Setenv("MARQUIRE_TOKEN", c.Token)

	return c
}

func TestAccDatabase(t *testing.T) {
	c := start(t)
	ctx := context.Background()

	const name = "marquire_database.test"
	const initial = `resource "marquire_database" "test" { name = "notes" }`
	const changed = `resource "marquire_database" "test" {
  name   = "renamed"
  config = { timeout_s = 30, access_log = true }
}`
	var id string

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		CheckDestroy: func(*terraform.State) error {
			dbs, err := c.ListDatabases(ctx)
			if err == nil && len(dbs) != 0 {
				t.Errorf("left behind: %+v", dbs)
			}

			return err
		},
		Steps: []resource.TestStep{
			{
				Config: initial,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(name, "name", "notes"),
					resource.TestCheckResourceAttr(name, "state", "active"),
					resource.TestCheckResourceAttrSet(name, "mqdb_version"),
					resource.TestCheckResourceAttrWith(name, "id", func(v string) error { id = v; return nil }),
				),
			},
			{
				Config:           changed,
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(name, plancheck.ResourceActionUpdate)}},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(name, "name", "renamed"),
					resource.TestCheckResourceAttr(name, "config.timeout_s", "30"),
					resource.TestCheckResourceAttr(name, "config.access_log", "true"),
				),
			},
			{ResourceName: name, ImportState: true, ImportStateVerify: true},
			{ResourceName: name, ImportState: true, ImportStateVerify: true, ImportStateId: "renamed"},
			// Deleted outside Terraform: the next apply makes it again.
			{
				PreConfig: func() {
					if err := c.DeleteDatabase(ctx, id); err != nil {
						t.Fatal(err)
					}
				},
				Config:           changed,
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(name, plancheck.ResourceActionCreate)}},
			},
		},
	})
}
