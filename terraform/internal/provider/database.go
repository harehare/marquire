package provider

import (
	"context"
	"errors"
	"net/http"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/objectplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"

	"github.com/harehare/marquire/client"
)

var _ resource.ResourceWithImportState = (*databaseResource)(nil)

type databaseResource struct{ client *client.Client }

type databaseModel struct {
	ID          types.String `tfsdk:"id"`
	Name        types.String `tfsdk:"name"`
	MqdbVersion types.String `tfsdk:"mqdb_version"`
	Config      types.Object `tfsdk:"config"`
	State       types.String `tfsdk:"state"`
	CreateTime  types.String `tfsdk:"create_time"`
}

type configModel struct {
	TimeoutS     types.Int64 `tfsdk:"timeout_s"`
	RateLimitRPS types.Int64 `tfsdk:"rate_limit_rps"`
	AccessLog    types.Bool  `tfsdk:"access_log"`
	Replicated   types.Bool  `tfsdk:"replicated"`
}

var configTypes = map[string]attr.Type{
	"timeout_s":      types.Int64Type,
	"rate_limit_rps": types.Int64Type,
	"access_log":     types.BoolType,
	"replicated":     types.BoolType,
}

func newDatabaseResource() resource.Resource { return &databaseResource{} }

func (r *databaseResource) Metadata(_ context.Context, req resource.MetadataRequest, res *resource.MetadataResponse) {
	res.TypeName = req.ProviderTypeName + "_database"
}

func (r *databaseResource) Schema(_ context.Context, _ resource.SchemaRequest, res *resource.SchemaResponse) {
	keep := []planmodifier.String{stringplanmodifier.UseStateForUnknown()}
	setting := " Removing it from the configuration keeps the current value."

	res.Schema = schema.Schema{
		Description: "A Marquire database.",
		Attributes: map[string]schema.Attribute{
			"id":   schema.StringAttribute{Computed: true, PlanModifiers: keep},
			"name": schema.StringAttribute{Required: true, Description: "Unique in the organization."},
			"mqdb_version": schema.StringAttribute{
				Optional: true, Computed: true, PlanModifiers: keep,
				Description: "Defaults to the service's version.",
			},
			"config": schema.SingleNestedAttribute{
				Optional: true, Computed: true,
				PlanModifiers: []planmodifier.Object{objectplanmodifier.UseStateForUnknown()},
				Attributes: map[string]schema.Attribute{
					"timeout_s":      schema.Int64Attribute{Optional: true, Computed: true, Description: "1 to 300." + setting},
					"rate_limit_rps": schema.Int64Attribute{Optional: true, Computed: true, Description: "1 to 10000." + setting},
					"access_log":     schema.BoolAttribute{Optional: true, Computed: true, Description: "Log queries." + setting},
					"replicated":     schema.BoolAttribute{Optional: true, Computed: true, Description: "Keep a copy off the database's host. The service needs a backup destination." + setting},
				},
			},
			"state":       schema.StringAttribute{Computed: true, Description: "creating, active, deleting or failed."},
			"create_time": schema.StringAttribute{Computed: true, PlanModifiers: keep},
		},
	}
}

func (r *databaseResource) Configure(_ context.Context, req resource.ConfigureRequest, res *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}

	c, ok := req.ProviderData.(*client.Client)
	if !ok {
		res.Diagnostics.AddError("Unexpected provider data", "This is a bug in the provider.")
		return
	}
	r.client = c
}

func (r *databaseResource) Create(ctx context.Context, req resource.CreateRequest, res *resource.CreateResponse) {
	var plan databaseModel
	res.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)

	if res.Diagnostics.HasError() {
		return
	}

	config, diags := configFrom(ctx, plan.Config)
	res.Diagnostics.Append(diags...)

	if res.Diagnostics.HasError() {
		return
	}

	d, err := r.client.CreateDatabaseWith(ctx, client.DatabaseSpec{Name: plan.Name.ValueString(), MqdbVersion: plan.MqdbVersion.ValueString(), Config: config})
	if err != nil {
		res.Diagnostics.AddError("Cannot create database", err.Error())

		// The service has the database. Saving its ID makes Terraform replace it, not orphan it.
		if d.ID != "" {
			res.Diagnostics.Append(res.State.SetAttribute(ctx, path.Root("id"), d.ID)...)
		}

		return
	}

	m, diags := modelOf(ctx, d)
	res.Diagnostics.Append(diags...)
	res.Diagnostics.Append(res.State.Set(ctx, m)...)
}

func (r *databaseResource) Read(ctx context.Context, req resource.ReadRequest, res *resource.ReadResponse) {
	var state databaseModel
	res.Diagnostics.Append(req.State.Get(ctx, &state)...)

	if res.Diagnostics.HasError() {
		return
	}

	d, err := r.client.GetDatabase(ctx, state.ID.ValueString())
	if notFound(err) {
		res.State.RemoveResource(ctx)
		return
	}

	if err != nil {
		res.Diagnostics.AddError("Cannot read database", err.Error())
		return
	}

	m, diags := modelOf(ctx, d)
	res.Diagnostics.Append(diags...)
	res.Diagnostics.Append(res.State.Set(ctx, m)...)
}

func (r *databaseResource) Update(ctx context.Context, req resource.UpdateRequest, res *resource.UpdateResponse) {
	var plan, state databaseModel
	res.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	res.Diagnostics.Append(req.State.Get(ctx, &state)...)

	if res.Diagnostics.HasError() {
		return
	}

	config, diags := configFrom(ctx, plan.Config)
	res.Diagnostics.Append(diags...)

	if res.Diagnostics.HasError() {
		return
	}

	// The name is always sent, so that the patch is never empty.
	d, err := r.client.UpdateDatabase(ctx, state.ID.ValueString(), client.DatabasePatch{Name: plan.Name.ValueString(), MqdbVersion: plan.MqdbVersion.ValueString(), Config: config})
	if err != nil {
		res.Diagnostics.AddError("Cannot update database", err.Error())
		return
	}

	m, diags := modelOf(ctx, d)
	res.Diagnostics.Append(diags...)
	res.Diagnostics.Append(res.State.Set(ctx, m)...)
}

func (r *databaseResource) Delete(ctx context.Context, req resource.DeleteRequest, res *resource.DeleteResponse) {
	var state databaseModel
	res.Diagnostics.Append(req.State.Get(ctx, &state)...)

	if res.Diagnostics.HasError() {
		return
	}

	if err := r.client.DeleteDatabase(ctx, state.ID.ValueString()); err != nil && !notFound(err) {
		res.Diagnostics.AddError("Cannot delete database", err.Error())
	}
}

// ImportState takes a database's ID or name.
func (r *databaseResource) ImportState(ctx context.Context, req resource.ImportStateRequest, res *resource.ImportStateResponse) {
	d, err := r.client.FindDatabase(ctx, req.ID)
	if err != nil {
		res.Diagnostics.AddError("Cannot import database", err.Error())
		return
	}
	res.Diagnostics.Append(res.State.SetAttribute(ctx, path.Root("id"), d.ID)...)
}

func notFound(err error) bool {
	var e *client.Error
	return errors.As(err, &e) && e.Status == http.StatusNotFound
}

// configFrom returns the settings that have a value, or nil if the whole block has none.
func configFrom(ctx context.Context, o types.Object) (*client.DatabaseConfig, diag.Diagnostics) {
	if o.IsNull() || o.IsUnknown() {
		return nil, nil
	}

	var m configModel
	diags := o.As(ctx, &m, basetypes.ObjectAsOptions{})

	number := func(v types.Int64) *int {
		if v.IsNull() || v.IsUnknown() {
			return nil
		}
		n := int(v.ValueInt64())

		return &n
	}
	flag := func(v types.Bool) *bool {
		if v.IsUnknown() {
			return nil
		}

		return v.ValueBoolPointer()
	}

	return &client.DatabaseConfig{TimeoutS: number(m.TimeoutS), RateLimitRPS: number(m.RateLimitRPS), AccessLog: flag(m.AccessLog), Replicated: flag(m.Replicated)}, diags
}

func modelOf(ctx context.Context, d client.Database) (databaseModel, diag.Diagnostics) {
	number := func(v *int) types.Int64 {
		if v == nil {
			return types.Int64Null()
		}

		return types.Int64Value(int64(*v))
	}

	c := d.Config
	config, diags := types.ObjectValueFrom(ctx, configTypes, configModel{
		TimeoutS:     number(c.TimeoutS),
		RateLimitRPS: number(c.RateLimitRPS),
		AccessLog:    types.BoolPointerValue(c.AccessLog),
		Replicated:   types.BoolPointerValue(c.Replicated),
	})

	return databaseModel{
		ID:          types.StringValue(d.ID),
		Name:        types.StringValue(d.Name),
		MqdbVersion: types.StringValue(d.MqdbVersion),
		Config:      config,
		State:       types.StringValue(d.State),
		CreateTime:  types.StringValue(d.CreateTime),
	}, diags
}
