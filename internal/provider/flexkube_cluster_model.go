package provider

import (
	"context"
	"sort"
	"time"

	"terraform-provider-i3dnet/internal/flexkube_api"

	"github.com/hashicorp/terraform-plugin-framework-timeouts/resource/timeouts"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/oapi-codegen/nullable"
)

type flexkubeClusterModel struct {
	ID                   types.String   `tfsdk:"id"`
	Name                 types.String   `tfsdk:"name"`
	Location             types.String   `tfsdk:"location"`
	NodePools            types.Map      `tfsdk:"node_pools"`
	ScalingPolicy        types.String   `tfsdk:"scaling_policy"`
	UpgradePolicy        types.String   `tfsdk:"upgrade_policy"`
	Track                types.String   `tfsdk:"track"`
	MaintenanceWindow    types.Object   `tfsdk:"maintenance_window"`
	PublicPorts          types.Set      `tfsdk:"public_ports"`
	MinTalosVersion      types.String   `tfsdk:"min_talos_version"`
	MinKubernetesVersion types.String   `tfsdk:"min_kubernetes_version"`
	TalosVersion         types.String   `tfsdk:"talos_version"`
	KubernetesVersion    types.String   `tfsdk:"kubernetes_version"`
	CiliumVersion        types.String   `tfsdk:"cilium_version"`
	State                types.String   `tfsdk:"state"`
	OmniClusterID        types.String   `tfsdk:"omni_cluster_id"`
	CreatedAt            types.String   `tfsdk:"created_at"`
	Timeouts             timeouts.Value `tfsdk:"timeouts"`
}

type flexkubeNodePoolModel struct {
	Role            types.String `tfsdk:"role"`
	InstanceType    types.String `tfsdk:"instance_type"`
	Replicas        types.Int64  `tfsdk:"replicas"`
	Min             types.Int64  `tfsdk:"min"`
	Max             types.Int64  `tfsdk:"max"`
	Labels          types.Map    `tfsdk:"labels"`
	AllowScheduling types.Bool   `tfsdk:"allow_scheduling"`
	ContractID      types.String `tfsdk:"contract_id"`
}

type flexkubeMaintenanceWindowModel struct {
	Days            types.List   `tfsdk:"days"`
	Start           types.String `tfsdk:"start"`
	DurationMinutes types.Int64  `tfsdk:"duration_minutes"`
	Timezone        types.String `tfsdk:"timezone"`
}

type flexkubePublicPortModel struct {
	Port     types.Int64  `tfsdk:"port"`
	EndPort  types.Int64  `tfsdk:"end_port"`
	Protocol types.String `tfsdk:"protocol"`
}

var (
	flexkubeNodePoolAttrTypes = map[string]attr.Type{
		"role":             types.StringType,
		"instance_type":    types.StringType,
		"replicas":         types.Int64Type,
		"min":              types.Int64Type,
		"max":              types.Int64Type,
		"labels":           types.MapType{ElemType: types.StringType},
		"allow_scheduling": types.BoolType,
		"contract_id":      types.StringType,
	}
	flexkubeNodePoolType = types.ObjectType{AttrTypes: flexkubeNodePoolAttrTypes}

	flexkubeMaintenanceWindowAttrTypes = map[string]attr.Type{
		"days":             types.ListType{ElemType: types.StringType},
		"start":            types.StringType,
		"duration_minutes": types.Int64Type,
		"timezone":         types.StringType,
	}

	flexkubePublicPortAttrTypes = map[string]attr.Type{
		"port":     types.Int64Type,
		"end_port": types.Int64Type,
		"protocol": types.StringType,
	}
	flexkubePublicPortType = types.ObjectType{AttrTypes: flexkubePublicPortAttrTypes}
)

// nodePools decodes the node_pools map. It returns nil without a diagnostic
// when the map is null or unknown.
func (m *flexkubeClusterModel) nodePools(ctx context.Context, diags *diag.Diagnostics) map[string]flexkubeNodePoolModel {
	if m.NodePools.IsNull() || m.NodePools.IsUnknown() {
		return nil
	}
	out := map[string]flexkubeNodePoolModel{}
	diags.Append(m.NodePools.ElementsAs(ctx, &out, false)...)
	return out
}

func (m *flexkubeClusterModel) setNodePools(ctx context.Context, pools map[string]flexkubeNodePoolModel, diags *diag.Diagnostics) {
	v, d := types.MapValueFrom(ctx, flexkubeNodePoolType, pools)
	diags.Append(d...)
	m.NodePools = v
}

func (m *flexkubeClusterModel) maintenanceWindow(ctx context.Context, diags *diag.Diagnostics) *flexkube_api.MaintenanceWindow {
	if m.MaintenanceWindow.IsNull() || m.MaintenanceWindow.IsUnknown() {
		return nil
	}
	var w flexkubeMaintenanceWindowModel
	diags.Append(m.MaintenanceWindow.As(ctx, &w, objectAsOptions)...)
	var days []string
	diags.Append(w.Days.ElementsAs(ctx, &days, false)...)
	out := &flexkube_api.MaintenanceWindow{
		Start:           w.Start.ValueString(),
		DurationMinutes: int(w.DurationMinutes.ValueInt64()),
		Timezone:        w.Timezone.ValueString(),
	}
	for _, d := range days {
		out.Days = append(out.Days, flexkube_api.MaintenanceWindowDays(d))
	}
	return out
}

func (m *flexkubeClusterModel) publicPorts(ctx context.Context, diags *diag.Diagnostics) []flexkube_api.PublicPort {
	if m.PublicPorts.IsNull() || m.PublicPorts.IsUnknown() {
		return nil
	}
	var ports []flexkubePublicPortModel
	diags.Append(m.PublicPorts.ElementsAs(ctx, &ports, false)...)
	out := make([]flexkube_api.PublicPort, 0, len(ports))
	for _, p := range ports {
		pp := flexkube_api.PublicPort{Port: int(p.Port.ValueInt64()), Protocol: flexkube_api.PortProtocol(p.Protocol.ValueString())}
		if !p.EndPort.IsNull() && !p.EndPort.IsUnknown() {
			e := int(p.EndPort.ValueInt64())
			pp.EndPort = &e
		}
		out = append(out, pp)
	}
	return out
}

// createRequest builds the create body from a plan whose node pool replicas
// ModifyPlan has already filled in.
func (m *flexkubeClusterModel) createRequest(ctx context.Context, diags *diag.Diagnostics) flexkube_api.CreateClusterRequest {
	req := flexkube_api.CreateClusterRequest{
		Name:     m.Name.ValueString(),
		Location: m.Location.ValueString(),
	}

	pools := m.nodePools(ctx, diags)
	for _, name := range sortedKeys(pools) {
		p := pools[name]
		cp := flexkube_api.CreateNodePool{
			Name:         name,
			Role:         flexkube_api.CreateNodePoolRole(p.Role.ValueString()),
			InstanceType: p.InstanceType.ValueString(),
			Replicas:     int(p.Replicas.ValueInt64()),
			Min:          int(p.Min.ValueInt64()),
			Max:          int(p.Max.ValueInt64()),
		}
		if !p.Labels.IsNull() && !p.Labels.IsUnknown() {
			labels := map[string]string{}
			diags.Append(p.Labels.ElementsAs(ctx, &labels, false)...)
			cp.Labels = &labels
		}
		if !p.AllowScheduling.IsNull() && !p.AllowScheduling.IsUnknown() {
			v := p.AllowScheduling.ValueBool()
			cp.AllowScheduling = &v
		}
		if s := p.ContractID.ValueString(); s != "" {
			cp.ContractId = &s
		}
		req.NodePools = append(req.NodePools, cp)
	}

	if s := m.ScalingPolicy.ValueString(); s != "" {
		v := flexkube_api.ScalingPolicy(s)
		req.ScalingPolicy = &v
	}
	if s := m.UpgradePolicy.ValueString(); s != "" {
		v := flexkube_api.UpgradePolicy(s)
		req.UpgradePolicy = &v
	}
	if s := m.Track.ValueString(); s != "" {
		v := flexkube_api.Track(s)
		req.Track = &v
	}
	if s := m.MinTalosVersion.ValueString(); s != "" {
		req.TalosVersion = &s
	}
	if s := m.MinKubernetesVersion.ValueString(); s != "" {
		req.KubernetesVersion = &s
	}
	req.MaintenanceWindow = m.maintenanceWindow(ctx, diags)
	if ports := m.publicPorts(ctx, diags); len(ports) > 0 {
		req.PublicPorts = nullable.NewNullableWithValue(ports)
	}

	return req
}

// fillFromAPI writes every server-owned value of c into m. The customer-owned
// floors (min_*_version) and timeouts are left alone. location is kept when m
// already holds one: the API answers with the display name it resolved, which
// can differ from the spelling in the configuration.
func (m *flexkubeClusterModel) fillFromAPI(ctx context.Context, c flexkube_api.Cluster, diags *diag.Diagnostics) {
	m.ID = types.StringValue(c.Id)
	m.Name = types.StringValue(c.Name)
	if m.Location.IsNull() || m.Location.IsUnknown() || m.Location.ValueString() == "" {
		m.Location = types.StringValue(c.Location)
	}

	pools := map[string]flexkubeNodePoolModel{}
	for _, p := range c.NodePools {
		labels := types.MapNull(types.StringType)
		if p.Labels != nil && len(*p.Labels) > 0 {
			v, d := types.MapValueFrom(ctx, types.StringType, *p.Labels)
			diags.Append(d...)
			labels = v
		}
		allow := false
		if p.AllowScheduling != nil {
			allow = *p.AllowScheduling
		}
		contract := types.StringNull()
		if p.ContractId != nil && *p.ContractId != "" {
			contract = types.StringValue(*p.ContractId)
		}
		pools[p.Name] = flexkubeNodePoolModel{
			Role:            types.StringValue(string(p.Role)),
			InstanceType:    types.StringValue(p.InstanceType),
			Replicas:        types.Int64Value(int64(p.Replicas)),
			Min:             types.Int64Value(int64(p.Min)),
			Max:             types.Int64Value(int64(p.Max)),
			Labels:          labels,
			AllowScheduling: types.BoolValue(allow),
			ContractID:      contract,
		}
	}
	m.setNodePools(ctx, pools, diags)

	m.ScalingPolicy = types.StringValue(string(c.ScalingPolicy))
	m.UpgradePolicy = types.StringValue(string(c.UpgradePolicy))
	m.Track = types.StringValue(string(c.Track))

	m.MaintenanceWindow = types.ObjectNull(flexkubeMaintenanceWindowAttrTypes)
	if c.MaintenanceWindow.IsSpecified() && !c.MaintenanceWindow.IsNull() {
		w := c.MaintenanceWindow.MustGet()
		days := make([]string, 0, len(w.Days))
		for _, d := range w.Days {
			days = append(days, string(d))
		}
		daysList, d := types.ListValueFrom(ctx, types.StringType, days)
		diags.Append(d...)
		obj, d := types.ObjectValueFrom(ctx, flexkubeMaintenanceWindowAttrTypes, flexkubeMaintenanceWindowModel{
			Days:            daysList,
			Start:           types.StringValue(w.Start),
			DurationMinutes: types.Int64Value(int64(w.DurationMinutes)),
			Timezone:        types.StringValue(w.Timezone),
		})
		diags.Append(d...)
		m.MaintenanceWindow = obj
	}

	m.PublicPorts = types.SetNull(flexkubePublicPortType)
	if len(c.PublicPorts) > 0 {
		ports := make([]flexkubePublicPortModel, 0, len(c.PublicPorts))
		for _, p := range c.PublicPorts {
			end := types.Int64Null()
			if p.EndPort != nil {
				end = types.Int64Value(int64(*p.EndPort))
			}
			ports = append(ports, flexkubePublicPortModel{
				Port:     types.Int64Value(int64(p.Port)),
				EndPort:  end,
				Protocol: types.StringValue(string(p.Protocol)),
			})
		}
		v, d := types.SetValueFrom(ctx, flexkubePublicPortType, ports)
		diags.Append(d...)
		m.PublicPorts = v
	}

	m.TalosVersion = stringPtrValue(c.TalosVersion)
	m.KubernetesVersion = stringPtrValue(c.KubernetesVersion)
	m.CiliumVersion = stringPtrValue(c.CiliumVersion)
	m.State = types.StringValue(string(c.State))
	m.OmniClusterID = types.StringNull()
	if c.OmniClusterId.IsSpecified() && !c.OmniClusterId.IsNull() {
		m.OmniClusterID = types.StringValue(c.OmniClusterId.MustGet())
	}
	m.CreatedAt = types.StringValue(c.CreatedAt.UTC().Format(time.RFC3339))
}

func stringPtrValue(s *string) types.String {
	if s == nil || *s == "" {
		return types.StringNull()
	}
	return types.StringValue(*s)
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
