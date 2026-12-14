// Command terraform-provider-marquire is the Terraform provider for Marquire.
package main

import (
	"context"
	"flag"
	"log"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"

	"github.com/harehare/marquire/terraform/internal/provider"
)

var version = "dev"

func main() {
	debug := flag.Bool("debug", false, "run for a debugger such as delve")
	flag.Parse()

	err := providerserver.Serve(context.Background(), provider.New(version), providerserver.ServeOpts{
		Address: "registry.terraform.io/harehare/marquire",
		Debug:   *debug,
	})
	if err != nil {
		log.Fatal(err)
	}
}
