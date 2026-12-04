package provider

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"terraform-provider-i3dnet/internal/one_api"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// FM-5617: rack placement groups of FlexMetal servers.

const (
	strategySpread  = "spread"
	strategyCluster = "cluster"
)

var (
	_ resource.Resource                   = (*flexmetalPlacementGroupResource)(nil)
	_ resource.ResourceWithConfigure      = (*flexmetalPlacementGroupResource)(nil)
	_ resource.ResourceWithImportState    = (*flexmetalPlacementGroupResource)(nil)
	_ resource.ResourceWithValidateConfig = (*flexmetalPlacementGroupResource)(nil)
)

func NewFlexmetalPlacementGroupResource() resource.Resource {
	return &flexmetalPlacementGroupResource{}
}

type flexmetalPlacementGroupResource struct {
	client *one_api.Client
}

// placementGroupModel is the state of the resource and of the data source.
type placementGroupModel struct {
	ID        types.String `tfsdk:"id"`
	Name      types.String `tfsdk:"name"`
	Strategy  types.String `tfsdk:"strategy"`
	MinRacks  types.Int64  `tfsdk:"min_racks"`
	Strict    types.Bool   `tfsdk:"strict"`
	Members   types.List   `tfsdk:"members"`
	RacksUsed types.List   `tfsdk:"racks_used"`
	CreatedAt types.Int64  `tfsdk:"created_at"`
}

type placementGroupMemberModel struct {
	ServerID types.String `tfsdk:"server_id"`
	Rack     types.String `tfsdk:"rack"`
	Location types.String `tfsdk:"location"`
}

type placementGroupRacksModel struct {
	Location types.String `tfsdk:"location"`
	Racks    types.Int64  `tfsdk:"racks"`
}

var (
	placementGroupMemberType = types.ObjectType{AttrTypes: map[string]attr.Type{
		"server_id": types.StringType, "rack": types.StringType, "location": types.StringType,
	}}
	placementGroupRacksType = types.ObjectType{AttrTypes: map[string]attr.Type{
		"location": types.StringType, "racks": types.Int64Type,
	}}
)

const (
	placementGroupDescription = "A rack placement group of FlexMetal servers. Servers created with its id are " +
		"placed by its strategy: `spread` puts them in different racks, `cluster` in the same rack."
	minRacksDescription = "Spread groups only: the fewest racks the group's servers use per location, from 2 to " +
		"255. While fewer racks are used, a new server goes to a rack the group doesn't use yet; without it, servers " +
		"are spread as far as the free stock allows."
	strictDescription = "Cluster groups only: whether a server is refused when the group's rack has no free " +
		"server (`true`, the default), or placed in another rack (`false`)."
	membersDescription   = "The group's servers. Released and failed servers leave the group."
	racksUsedDescription = "The number of racks the group's servers use, per location."
)

func (r *flexmetalPlacementGroupResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = clientFromProviderData(req.ProviderData, &resp.Diagnostics)
}

func (r *flexmetalPlacementGroupResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_flexmetal_placement_group"
}

func (r *flexmetalPlacementGroupResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: placementGroupDescription + " The name and limits change in place; a new strategy " +
			"replaces the group. A group with servers cannot be deleted, so delete its servers first.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Placement group UUID.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"name": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Placement group name, 1 to 64 characters.",
				Validators:          []validator.String{stringvalidator.LengthBetween(1, 64)},
			},
			"strategy": schema.StringAttribute{
				Required: true,
				MarkdownDescription: "`spread` or `cluster`. Changing it replaces the group, and with it every " +
					"server created into the group: their `placement_group_id` changes.",
				Validators:    []validator.String{stringvalidator.OneOf(strategySpread, strategyCluster)},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"min_racks": schema.Int64Attribute{
				Optional:            true,
				MarkdownDescription: minRacksDescription,
				Validators:          []validator.Int64{int64validator.Between(2, 255)},
			},
			"strict": schema.BoolAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: strictDescription,
				PlanModifiers:       []planmodifier.Bool{strictDefault{}},
			},
			"members": schema.ListNestedAttribute{
				Computed:            true,
				MarkdownDescription: membersDescription,
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"server_id": schema.StringAttribute{Computed: true, MarkdownDescription: "Server UUID."},
					"rack": schema.StringAttribute{Computed: true, MarkdownDescription: "The server's rack, as a " +
						"hash. Null until the server got its machine."},
					"location": schema.StringAttribute{Computed: true, MarkdownDescription: "The server's location."},
				}},
			},
			"racks_used": schema.ListNestedAttribute{
				Computed:            true,
				MarkdownDescription: racksUsedDescription,
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"location": schema.StringAttribute{Computed: true, MarkdownDescription: "Location."},
					"racks":    schema.Int64Attribute{Computed: true, MarkdownDescription: "Racks used there."},
				}},
			},
			"created_at": schema.Int64Attribute{
				Computed:            true,
				MarkdownDescription: "Placement group creation timestamp.",
				PlanModifiers:       []planmodifier.Int64{int64planmodifier.UseStateForUnknown()},
			},
		},
	}
}

func (r *flexmetalPlacementGroupResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var data placementGroupModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() || data.Strategy.IsUnknown() || data.Strategy.IsNull() {
		return
	}

	strategy := data.Strategy.ValueString()
	// An unknown value may still turn out null.
	if strategy == strategyCluster && !data.MinRacks.IsNull() && !data.MinRacks.IsUnknown() {
		resp.Diagnostics.AddAttributeError(path.Root("min_racks"), "Invalid placement group",
			"min_racks is for the spread strategy only.")
	}
	if strategy == strategySpread && !data.Strict.IsNull() && !data.Strict.IsUnknown() {
		resp.Diagnostics.AddAttributeError(path.Root("strict"), "Invalid placement group",
			"strict is for the cluster strategy only.")
	}
}

func (r *flexmetalPlacementGroupResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var data placementGroupModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	groupResp, err := r.client.CreatePlacementGroup(ctx, one_api.CreatePlacementGroupReq{
		Name:     data.Name.ValueString(),
		Strategy: data.Strategy.ValueString(),
		MinRacks: data.MinRacks.ValueInt64Pointer(),
		Strict:   data.Strict.ValueBoolPointer(),
	})
	if err != nil {
		resp.Diagnostics.AddError("Error creating placement group", "Unexpected error: "+err.Error())
		return
	}
	if groupResp.ErrorResponse != nil {
		AddErrorResponseToDiags("Error creating placement group", groupResp.ErrorResponse, &resp.Diagnostics)
		return
	}

	resp.Diagnostics.Append(placementGroupToModel(ctx, groupResp.PlacementGroup, &data)...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *flexmetalPlacementGroupResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var data placementGroupModel
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	groupResp, err := r.client.GetPlacementGroup(ctx, data.ID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Error reading placement group",
			"Could not read placement group id "+data.ID.ValueString()+": "+err.Error())
		return
	}
	if groupResp.ErrorResponse != nil {
		if groupResp.ErrorResponse.StatusCode == http.StatusNotFound {
			resp.State.RemoveResource(ctx)
			return
		}
		AddErrorResponseToDiags("Error reading placement group", groupResp.ErrorResponse, &resp.Diagnostics)
		return
	}

	resp.Diagnostics.Append(placementGroupToModel(ctx, groupResp.PlacementGroup, &data)...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *flexmetalPlacementGroupResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state placementGroupModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Only the changes are sent: One API refuses limits of the other strategy, even unchanged.
	var changes one_api.UpdatePlacementGroupReq
	changed := false
	if !plan.Name.Equal(state.Name) {
		changes.Name, changed = plan.Name.ValueStringPointer(), true
	}
	if !plan.MinRacks.Equal(state.MinRacks) {
		changes.MinRacks, changes.SetMinRacks, changed = plan.MinRacks.ValueInt64Pointer(), true, true
	}
	if !plan.Strict.Equal(state.Strict) && !plan.Strict.IsNull() {
		changes.Strict, changed = plan.Strict.ValueBoolPointer(), true
	}

	var groupResp *one_api.PlacementGroupResponse
	var err error
	if changed {
		groupResp, err = r.client.UpdatePlacementGroup(ctx, state.ID.ValueString(), changes)
	} else {
		groupResp, err = r.client.GetPlacementGroup(ctx, state.ID.ValueString())
	}
	if err != nil {
		resp.Diagnostics.AddError("Error updating placement group", "Unexpected error: "+err.Error())
		return
	}
	if groupResp.ErrorResponse != nil {
		AddErrorResponseToDiags("Error updating placement group", groupResp.ErrorResponse, &resp.Diagnostics)
		return
	}

	resp.Diagnostics.Append(placementGroupToModel(ctx, groupResp.PlacementGroup, &plan)...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *flexmetalPlacementGroupResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var data placementGroupModel
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	errResp, err := r.client.DeletePlacementGroup(ctx, data.ID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Error deleting placement group", "Unexpected error: "+err.Error())
		return
	}
	// A 404 means it is gone already. A 409 says the group still has servers.
	if errResp != nil && errResp.StatusCode != http.StatusNotFound {
		AddErrorResponseToDiags("Error deleting placement group", errResp, &resp.Diagnostics)
	}
}

func (r *flexmetalPlacementGroupResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

func placementGroupToModel(ctx context.Context, g *one_api.PlacementGroup, data *placementGroupModel) diag.Diagnostics {
	var diags diag.Diagnostics

	data.ID = types.StringValue(g.ID)
	// The API trims the name: keep the configured one unless the group was renamed meanwhile.
	if data.Name.IsNull() || data.Name.IsUnknown() || strings.TrimSpace(data.Name.ValueString()) != g.Name {
		data.Name = types.StringValue(g.Name)
	}
	data.Strategy = types.StringValue(g.Strategy)
	data.MinRacks = types.Int64PointerValue(g.MinRacks)
	data.Strict = types.BoolPointerValue(g.Strict)
	data.CreatedAt = types.Int64Value(g.CreatedAt)

	members := make([]placementGroupMemberModel, 0, len(g.Members))
	for _, m := range g.Members {
		members = append(members, placementGroupMemberModel{
			ServerID: types.StringValue(m.ServerID),
			Rack:     types.StringPointerValue(m.Rack),
			Location: types.StringValue(m.Location.Name),
		})
	}
	var d diag.Diagnostics
	data.Members, d = types.ListValueFrom(ctx, placementGroupMemberType, members)
	diags.Append(d...)

	racks := make([]placementGroupRacksModel, 0, len(g.RacksUsed))
	for _, r := range g.RacksUsed {
		racks = append(racks, placementGroupRacksModel{
			Location: types.StringValue(r.Location.Name),
			Racks:    types.Int64Value(r.Racks),
		})
	}
	data.RacksUsed, d = types.ListValueFrom(ctx, placementGroupRacksType, racks)
	diags.Append(d...)

	return diags
}

// strictDefault plans strict as true for a cluster group and null for a spread group when it is not configured, so
// removing it from the config goes back to the default.
type strictDefault struct{}

func (strictDefault) Description(context.Context) string {
	return "Defaults to true for the cluster strategy."
}

func (m strictDefault) MarkdownDescription(ctx context.Context) string {
	return m.Description(ctx)
}

func (strictDefault) PlanModifyBool(ctx context.Context, req planmodifier.BoolRequest, resp *planmodifier.BoolResponse) {
	if !req.ConfigValue.IsNull() {
		return
	}

	var strategy types.String
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root("strategy"), &strategy)...)

	switch {
	case strategy.IsUnknown():
		resp.PlanValue = types.BoolUnknown()
	case strategy.ValueString() == strategyCluster:
		resp.PlanValue = types.BoolValue(true)
	default:
		resp.PlanValue = types.BoolNull()
	}
}

// placementGroupNotFound is the data source error for an unknown id.
func placementGroupNotFound(id string) (string, string) {
	return "Placement group not found", fmt.Sprintf("No placement group found for id %s", id)
}
