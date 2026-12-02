package provider

import (
	"context"

	"terraform-provider-i3dnet/internal/flexkube_api"

	"github.com/hashicorp/terraform-plugin-framework/ephemeral"
	"github.com/hashicorp/terraform-plugin-framework/ephemeral/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var _ ephemeral.EphemeralResourceWithConfigure = (*flexkubeKubeconfigEphemeralResource)(nil)

func NewFlexkubeKubeconfigEphemeralResource() ephemeral.EphemeralResource {
	return &flexkubeKubeconfigEphemeralResource{}
}

// flexkubeKubeconfigEphemeralResource fetches a kubeconfig without writing it
// to state or plan: a data source would put a cluster-admin credential in
// every copy of the state file.
type flexkubeKubeconfigEphemeralResource struct {
	client *flexkube_api.ClientWithResponses
}

type flexkubeKubeconfigModel struct {
	ClusterID  types.String `tfsdk:"cluster_id"`
	Readonly   types.Bool   `tfsdk:"readonly"`
	Kubeconfig types.String `tfsdk:"kubeconfig"`
}

func (e *flexkubeKubeconfigEphemeralResource) Configure(_ context.Context, req ephemeral.ConfigureRequest, resp *ephemeral.ConfigureResponse) {
	e.client = flexkubeClientFromProviderData(req.ProviderData, &resp.Diagnostics)
}

func (e *flexkubeKubeconfigEphemeralResource) Metadata(_ context.Context, req ephemeral.MetadataRequest, resp *ephemeral.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_flexkube_kubeconfig"
}

func (e *flexkubeKubeconfigEphemeralResource) Schema(_ context.Context, _ ephemeral.SchemaRequest, resp *ephemeral.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "A kubeconfig for a FlexKube cluster, fetched on every run and never stored in state or plan. " +
			"Use it to configure the `kubernetes` or `helm` provider: decode it with `yamldecode` and pass the " +
			"cluster's `server` as `host` and the user's `token` as `token`. The token expires after a few hours, " +
			"which is why it is fetched fresh on every run. Requires Terraform 1.10 or later.\n\n" +
			"For `kubectl`, fetch a kubeconfig from the API instead: see the guide *Managing FlexKube clusters with Terraform*.",
		Attributes: map[string]schema.Attribute{
			"cluster_id": schema.StringAttribute{
				MarkdownDescription: "The cluster's UUID.",
				Required:            true,
			},
			"readonly": schema.BoolAttribute{
				MarkdownDescription: "Fetch the read-only kubeconfig, bound to the built-in `view` ClusterRole, instead of the admin one. Defaults to `false`.",
				Optional:            true,
			},
			"kubeconfig": schema.StringAttribute{
				MarkdownDescription: "The kubeconfig, YAML.",
				Computed:            true,
				Sensitive:           true,
			},
		},
	}
}

func (e *flexkubeKubeconfigEphemeralResource) Open(ctx context.Context, req ephemeral.OpenRequest, resp *ephemeral.OpenResponse) {
	var data flexkubeKubeconfigModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	id := data.ClusterID.ValueString()
	call := e.client.GetClusterKubeconfig
	if data.Readonly.ValueBool() {
		call = e.client.GetClusterReadonlyKubeconfig
	}

	got, err := flexkube_api.Do[[]byte](call(ctx, id))
	if err != nil {
		addFlexkubeErrorToDiags("Could not fetch the FlexKube kubeconfig", err, &resp.Diagnostics)
		return
	}

	data.Kubeconfig = types.StringValue(string(got.Body))
	resp.Diagnostics.Append(resp.Result.Set(ctx, &data)...)
}
