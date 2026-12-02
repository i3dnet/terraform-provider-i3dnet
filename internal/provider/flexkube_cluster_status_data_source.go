package provider

import (
	"context"
	"time"

	"terraform-provider-i3dnet/internal/flexkube_api"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var _ datasource.DataSourceWithConfigure = (*flexkubeClusterStatusDataSource)(nil)

func NewFlexkubeClusterStatusDataSource() datasource.DataSource {
	return &flexkubeClusterStatusDataSource{}
}

// flexkubeClusterStatusDataSource reads the live status, including where each
// upgrade component stands. It is separate from the cluster resource on
// purpose: the endpoint reads Omni on every call and answers 503 while Omni is
// unreachable, which must not fail every plan of the cluster.
type flexkubeClusterStatusDataSource struct {
	client *flexkube_api.ClientWithResponses
}

type flexkubeClusterStatusModel struct {
	ClusterID    types.String `tfsdk:"cluster_id"`
	Phase        types.String `tfsdk:"phase"`
	Talos        types.Object `tfsdk:"talos"`
	Kubernetes   types.Object `tfsdk:"kubernetes"`
	ControlPlane types.Object `tfsdk:"control_plane"`
	NodePools    types.Map    `tfsdk:"node_pools"`
	LoadBalancer types.Object `tfsdk:"load_balancer"`
}

type flexkubeStatusLBAddressModel struct {
	Address types.String `tfsdk:"address"`
	InUse   types.Bool   `tfsdk:"in_use"`
}

type flexkubeStatusLBModel struct {
	State      types.String `tfsdk:"state"`
	Addresses  types.List   `tfsdk:"addresses"`
	ObservedAt types.String `tfsdk:"observed_at"`
}

var flexkubeStatusLBAddressAttrTypes = map[string]attr.Type{
	"address": types.StringType,
	"in_use":  types.BoolType,
}

var flexkubeStatusLBAttrTypes = map[string]attr.Type{
	"state":       types.StringType,
	"addresses":   types.ListType{ElemType: types.ObjectType{AttrTypes: flexkubeStatusLBAddressAttrTypes}},
	"observed_at": types.StringType,
}

type flexkubeStatusNodeModel struct {
	Name  types.String `tfsdk:"name"`
	Stage types.String `tfsdk:"stage"`
	Ready types.Bool   `tfsdk:"ready"`
}

type flexkubeStatusGroupModel struct {
	Phase           types.String `tfsdk:"phase"`
	MachinesTotal   types.Int64  `tfsdk:"machines_total"`
	MachinesHealthy types.Int64  `tfsdk:"machines_healthy"`
	Nodes           types.List   `tfsdk:"nodes"`
}

type flexkubeStatusPoolModel struct {
	flexkubeStatusGroupModel
	EffectiveMax types.Int64  `tfsdk:"effective_max"`
	BoundBy      types.String `tfsdk:"bound_by"`
	DriftedAbove types.String `tfsdk:"drifted_above"`
}

var flexkubeStatusNodeAttrTypes = map[string]attr.Type{
	"name":  types.StringType,
	"stage": types.StringType,
	"ready": types.BoolType,
}

var flexkubeStatusGroupAttrTypes = map[string]attr.Type{
	"phase":            types.StringType,
	"machines_total":   types.Int64Type,
	"machines_healthy": types.Int64Type,
	"nodes":            types.ListType{ElemType: types.ObjectType{AttrTypes: flexkubeStatusNodeAttrTypes}},
}

var flexkubeStatusPoolAttrTypes = func() map[string]attr.Type {
	m := map[string]attr.Type{
		"effective_max": types.Int64Type,
		"bound_by":      types.StringType,
		"drifted_above": types.StringType,
	}
	for k, v := range flexkubeStatusGroupAttrTypes {
		m[k] = v
	}
	return m
}()

type flexkubeUpgradeComponentModel struct {
	Phase          types.String `tfsdk:"phase"`
	CurrentVersion types.String `tfsdk:"current_version"`
	TargetVersion  types.String `tfsdk:"target_version"`
	HeldReason     types.String `tfsdk:"held_reason"`
	HeldDetail     types.String `tfsdk:"held_detail"`
	Step           types.String `tfsdk:"step"`
	Error          types.String `tfsdk:"error"`
}

var flexkubeUpgradeComponentAttrTypes = map[string]attr.Type{
	"phase":           types.StringType,
	"current_version": types.StringType,
	"target_version":  types.StringType,
	"held_reason":     types.StringType,
	"held_detail":     types.StringType,
	"step":            types.StringType,
	"error":           types.StringType,
}

func (d *flexkubeClusterStatusDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.client = flexkubeClientFromProviderData(req.ProviderData, &resp.Diagnostics)
}

func (d *flexkubeClusterStatusDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_flexkube_cluster_status"
}

func (d *flexkubeClusterStatusDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	component := func(name string) schema.SingleNestedAttribute {
		return schema.SingleNestedAttribute{
			MarkdownDescription: "Where the " + name + " upgrade stands. Null for a cluster Omni holds nothing for yet.",
			Computed:            true,
			Attributes: map[string]schema.Attribute{
				"phase":           schema.StringAttribute{Computed: true, MarkdownDescription: "Omni's rollout phase, e.g. `done`, `upgrading`, `failed`. Open set."},
				"current_version": schema.StringAttribute{Computed: true, MarkdownDescription: "Last version this component fully settled on."},
				"target_version":  schema.StringAttribute{Computed: true, MarkdownDescription: "Version FlexKube would move to next. Null at the track's ceiling or when held."},
				"held_reason":     schema.StringAttribute{Computed: true, MarkdownDescription: "Why an upgrade is not proceeding, e.g. `outside-window`, `policy-manual`. Open set."},
				"held_detail":     schema.StringAttribute{Computed: true, MarkdownDescription: "Omni's reason when `held_reason` is `preflight-refused`."},
				"step":            schema.StringAttribute{Computed: true, MarkdownDescription: "Omni's progress narration while a rollout runs."},
				"error":           schema.StringAttribute{Computed: true, MarkdownDescription: "Omni's message when the rollout failed."},
			},
		}
	}

	resp.Schema = schema.Schema{
		MarkdownDescription: "Live status of a FlexKube cluster: the cluster phase, its machines and nodes, its LoadBalancer IPs, " +
			"and where each upgrade component stands. Machines and nodes are read live from Omni; the LoadBalancer IPs are " +
			"what FlexKube last observed, every few minutes; the upgrade blocks can lag up to 15 minutes. Node IP addresses " +
			"are not part of the FlexKube API: read them with the `kubernetes` provider's `kubernetes_nodes` data source.",
		Attributes: map[string]schema.Attribute{
			"cluster_id": schema.StringAttribute{
				MarkdownDescription: "The cluster's UUID, e.g. `i3dnet_flexkube_cluster.example.id`.",
				Required:            true,
			},
			"phase": schema.StringAttribute{
				MarkdownDescription: "Observed phase: `provisioning`, `running`, `destroying` or `unknown`. Open set.",
				Computed:            true,
			},
			"talos":      component("Talos"),
			"kubernetes": component("Kubernetes"),
			"control_plane": schema.SingleNestedAttribute{
				MarkdownDescription: "The control-plane machines.",
				Computed:            true,
				Attributes:          statusGroupAttributes(nil),
			},
			"load_balancer": schema.SingleNestedAttribute{
				MarkdownDescription: "The public IPs reserved for the cluster's `LoadBalancer` Services. This is what FlexKube last " +
					"observed in the cluster, every few minutes; `observed_at` says when.",
				Computed: true,
				Attributes: map[string]schema.Attribute{
					"state": schema.StringAttribute{Computed: true, MarkdownDescription: "`none` (no pool, or not reserved yet), `reserved`, or `exhausted` (no free IP left in the pool or the customer prefix). Open set."},
					"addresses": schema.ListNestedAttribute{
						Computed:            true,
						MarkdownDescription: "The reserved IPs a Service can be given. Empty when `state` is `none`.",
						NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
							"address": schema.StringAttribute{Computed: true, MarkdownDescription: "An IPv4 or IPv6 address."},
							"in_use":  schema.BoolAttribute{Computed: true, MarkdownDescription: "Whether a Service held this IP at `observed_at`. Null until FlexKube first observed the cluster."},
						}},
					},
					"observed_at": schema.StringAttribute{Computed: true, MarkdownDescription: "When FlexKube last read which IPs the cluster's Services hold (RFC 3339). Null until it first has."},
				},
			},
			"node_pools": schema.MapNestedAttribute{
				MarkdownDescription: "Worker pools, keyed by pool name: how many machines each holds and how far each node is. " +
					"A pool is settled when `machines_total` and `machines_healthy` both equal its `replicas`.",
				Computed: true,
				NestedObject: schema.NestedAttributeObject{
					Attributes: statusGroupAttributes(map[string]schema.Attribute{
						"effective_max": schema.Int64Attribute{Computed: true, MarkdownDescription: "The size the pool may grow to now: its `max`, lowered by the payer's remaining quota."},
						"bound_by":      schema.StringAttribute{Computed: true, MarkdownDescription: "What holds `effective_max` below `max`: `none` or `quota`. Open set."},
						"drifted_above": schema.StringAttribute{Computed: true, MarkdownDescription: "`none`, or why the pool holds more machines than FlexKube accounts for, e.g. `out-of-band` (added in Omni directly). Open set."},
					}),
				},
			},
		},
	}
}

// statusGroupAttributes is the schema of a machine group, plus extra.
func statusGroupAttributes(extra map[string]schema.Attribute) map[string]schema.Attribute {
	attrs := map[string]schema.Attribute{
		"phase":            schema.StringAttribute{Computed: true, MarkdownDescription: "`provisioning`, `running`, `destroying` or `unknown`. Open set."},
		"machines_total":   schema.Int64Attribute{Computed: true, MarkdownDescription: "Machines Omni reports in the group, including ones still provisioning or being removed."},
		"machines_healthy": schema.Int64Attribute{Computed: true, MarkdownDescription: "Machines whose Kubernetes node is Ready."},
		"nodes": schema.ListNestedAttribute{
			Computed:            true,
			MarkdownDescription: "One entry per machine, from the moment provisioning starts.",
			NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
				"name":  schema.StringAttribute{Computed: true, MarkdownDescription: "Machine name, which is also the Kubernetes node name. Empty until known."},
				"stage": schema.StringAttribute{Computed: true, MarkdownDescription: "e.g. `provisioning`, `installing`, `running`, `destroying`. Open set."},
				"ready": schema.BoolAttribute{Computed: true, MarkdownDescription: "Whether the Kubernetes node is Ready."},
			}},
		},
	}
	for k, v := range extra {
		attrs[k] = v
	}
	return attrs
}

func statusGroupValue(ctx context.Context, g flexkube_api.ClusterStatusGroup, diags *diag.Diagnostics) flexkubeStatusGroupModel {
	nodes := make([]flexkubeStatusNodeModel, 0, len(g.Nodes))
	for _, n := range g.Nodes {
		nodes = append(nodes, flexkubeStatusNodeModel{
			Name:  types.StringValue(n.Name),
			Stage: types.StringValue(string(n.Stage)),
			Ready: types.BoolValue(n.Ready),
		})
	}
	list, d := types.ListValueFrom(ctx, types.ObjectType{AttrTypes: flexkubeStatusNodeAttrTypes}, nodes)
	diags.Append(d...)
	return flexkubeStatusGroupModel{
		Phase:           types.StringValue(string(g.Phase)),
		MachinesTotal:   types.Int64Value(int64(g.Machines.Total)),
		MachinesHealthy: types.Int64Value(int64(g.Machines.Healthy)),
		Nodes:           list,
	}
}

func (d *flexkubeClusterStatusDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var data flexkubeClusterStatusModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	got, err := flexkube_api.Do[flexkube_api.ClusterStatus](d.client.GetClusterStatus(ctx, data.ClusterID.ValueString()))
	if err != nil {
		addFlexkubeErrorToDiags("Could not read the FlexKube cluster status", err, &resp.Diagnostics)
		return
	}

	data.Phase = types.StringValue(string(got.Body.Phase))
	data.Talos = types.ObjectNull(flexkubeUpgradeComponentAttrTypes)
	data.Kubernetes = types.ObjectNull(flexkubeUpgradeComponentAttrTypes)
	if u := got.Body.Upgrade; u != nil {
		for _, c := range []struct {
			dst *types.Object
			src flexkube_api.ClusterStatusUpgradeComponent
		}{{&data.Talos, u.Talos}, {&data.Kubernetes, u.Kubernetes}} {
			held := types.StringNull()
			if c.src.HeldReason != nil {
				held = types.StringValue(string(*c.src.HeldReason))
			}
			obj, diags := types.ObjectValueFrom(ctx, flexkubeUpgradeComponentAttrTypes, flexkubeUpgradeComponentModel{
				Phase:          types.StringValue(string(c.src.Phase)),
				CurrentVersion: stringPtrValue(&c.src.CurrentVersion),
				TargetVersion:  stringPtrValue(c.src.TargetVersion),
				HeldReason:     held,
				HeldDetail:     stringPtrValue(c.src.HeldDetail),
				Step:           stringPtrValue(c.src.Step),
				Error:          stringPtrValue(c.src.Error),
			})
			resp.Diagnostics.Append(diags...)
			*c.dst = obj
		}
	}

	cp, diags := types.ObjectValueFrom(ctx, flexkubeStatusGroupAttrTypes, statusGroupValue(ctx, got.Body.ControlPlane, &resp.Diagnostics))
	resp.Diagnostics.Append(diags...)
	data.ControlPlane = cp

	pools := make(map[string]flexkubeStatusPoolModel, len(got.Body.NodePools))
	for _, p := range got.Body.NodePools {
		pools[p.Name] = flexkubeStatusPoolModel{
			flexkubeStatusGroupModel: statusGroupValue(ctx, flexkube_api.ClusterStatusGroup{
				Phase: flexkube_api.ClusterStatusGroupPhase(p.Phase), Machines: p.Machines, Nodes: p.Nodes,
			}, &resp.Diagnostics),
			EffectiveMax: types.Int64Value(int64(p.EffectiveMax)),
			BoundBy:      types.StringValue(string(p.BoundBy)),
			DriftedAbove: types.StringValue(string(p.DriftedAbove)),
		}
	}
	lb := got.Body.LoadBalancer
	addrs := make([]flexkubeStatusLBAddressModel, 0, len(lb.Addresses))
	for _, a := range lb.Addresses {
		inUse := types.BoolNull()
		if a.InUse != nil {
			inUse = types.BoolValue(*a.InUse)
		}
		addrs = append(addrs, flexkubeStatusLBAddressModel{Address: types.StringValue(a.Address), InUse: inUse})
	}
	addrList, diags := types.ListValueFrom(ctx, types.ObjectType{AttrTypes: flexkubeStatusLBAddressAttrTypes}, addrs)
	resp.Diagnostics.Append(diags...)
	observed := types.StringNull()
	if lb.ObservedAt != nil {
		observed = types.StringValue(lb.ObservedAt.UTC().Format(time.RFC3339))
	}
	lbObj, diags := types.ObjectValueFrom(ctx, flexkubeStatusLBAttrTypes, flexkubeStatusLBModel{
		State: types.StringValue(string(lb.State)), Addresses: addrList, ObservedAt: observed,
	})
	resp.Diagnostics.Append(diags...)
	data.LoadBalancer = lbObj

	poolMap, diags := types.MapValueFrom(ctx, types.ObjectType{AttrTypes: flexkubeStatusPoolAttrTypes}, pools)
	resp.Diagnostics.Append(diags...)
	data.NodePools = poolMap

	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}
