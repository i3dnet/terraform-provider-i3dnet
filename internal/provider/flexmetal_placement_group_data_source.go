package provider

import (
	"context"
	"net/http"

	"terraform-provider-i3dnet/internal/one_api"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
)

var (
	_ datasource.DataSource              = (*flexmetalPlacementGroupDataSource)(nil)
	_ datasource.DataSourceWithConfigure = (*flexmetalPlacementGroupDataSource)(nil)
)

func NewFlexmetalPlacementGroupDataSource() datasource.DataSource {
	return &flexmetalPlacementGroupDataSource{}
}

// flexmetalPlacementGroupDataSource reads a placement group by its UUID (FM-5617).
type flexmetalPlacementGroupDataSource struct {
	client *one_api.Client
}

func (d *flexmetalPlacementGroupDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.client = clientFromProviderData(req.ProviderData, &resp.Diagnostics)
}

func (d *flexmetalPlacementGroupDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_flexmetal_placement_group"
}

func (d *flexmetalPlacementGroupDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Get an existing placement group by its UUID. " + placementGroupDescription,
		Attributes: map[string]schema.Attribute{
			"id":         schema.StringAttribute{Required: true, MarkdownDescription: "Placement group UUID."},
			"name":       schema.StringAttribute{Computed: true, MarkdownDescription: "Placement group name."},
			"strategy":   schema.StringAttribute{Computed: true, MarkdownDescription: "`spread` or `cluster`."},
			"min_racks":  schema.Int64Attribute{Computed: true, MarkdownDescription: minRacksDescription},
			"strict":     schema.BoolAttribute{Computed: true, MarkdownDescription: strictDescription},
			"created_at": schema.Int64Attribute{Computed: true, MarkdownDescription: "Placement group creation timestamp."},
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
		},
	}
}

func (d *flexmetalPlacementGroupDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var data placementGroupModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	groupResp, err := d.client.GetPlacementGroup(ctx, data.ID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Error reading placement group",
			"Could not read placement group id "+data.ID.ValueString()+": "+err.Error())
		return
	}
	if groupResp.ErrorResponse != nil {
		if groupResp.ErrorResponse.StatusCode == http.StatusNotFound {
			resp.Diagnostics.AddError(placementGroupNotFound(data.ID.ValueString()))
			return
		}
		AddErrorResponseToDiags("Error reading placement group", groupResp.ErrorResponse, &resp.Diagnostics)
		return
	}

	resp.Diagnostics.Append(placementGroupToModel(ctx, groupResp.PlacementGroup, &data)...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}
