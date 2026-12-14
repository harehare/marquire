// Package provider implements the Marquire Terraform provider.
package provider

import (
	"context"
	"os"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/harehare/marquire/client"
)

type marquireProvider struct{ version string }

type providerModel struct {
	Endpoint types.String `tfsdk:"endpoint"`
	Token    types.String `tfsdk:"token"`
}

// New returns a factory for the provider.
func New(version string) func() provider.Provider {
	return func() provider.Provider { return &marquireProvider{version: version} }
}

func (p *marquireProvider) Metadata(_ context.Context, _ provider.MetadataRequest, res *provider.MetadataResponse) {
	res.TypeName, res.Version = "marquire", p.version
}

func (p *marquireProvider) Schema(_ context.Context, _ provider.SchemaRequest, res *provider.SchemaResponse) {
	res.Schema = schema.Schema{
		Description: "Manage databases on a Marquire service.",
		Attributes: map[string]schema.Attribute{
			"endpoint": schema.StringAttribute{
				Optional:    true,
				Description: "Address of the service, such as https://marquire.example.com. Defaults to MARQUIRE_URL.",
			},
			"token": schema.StringAttribute{
				Optional:    true,
				Sensitive:   true,
				Description: "API token. Defaults to MARQUIRE_TOKEN.",
			},
		},
	}
}

func (p *marquireProvider) Configure(ctx context.Context, req provider.ConfigureRequest, res *provider.ConfigureResponse) {
	var cfg providerModel
	res.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)

	if res.Diagnostics.HasError() {
		return
	}

	setting := func(name, env string, v types.String) string {
		if v.IsUnknown() {
			res.Diagnostics.AddAttributeError(path.Root(name), "Unknown "+name, "It must be known when planning. Set it to a fixed value or use "+env+".")
			return ""
		}

		s := v.ValueString()
		if v.IsNull() {
			s = os.Getenv(env)
		}

		if s == "" {
			res.Diagnostics.AddAttributeError(path.Root(name), "Missing "+name, "Set "+name+" in the provider block or "+env+" in the environment.")
		}

		return s
	}

	endpoint := setting("endpoint", "MARQUIRE_URL", cfg.Endpoint)
	token := setting("token", "MARQUIRE_TOKEN", cfg.Token)

	if res.Diagnostics.HasError() {
		return
	}

	c := client.New(endpoint, token)
	c.UserAgent = "terraform-provider-marquire/" + p.version
	res.ResourceData = c
}

func (p *marquireProvider) Resources(context.Context) []func() resource.Resource {
	return []func() resource.Resource{newDatabaseResource}
}

func (p *marquireProvider) DataSources(context.Context) []func() datasource.DataSource { return nil }
