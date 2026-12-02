package provider

import (
	"context"
	"fmt"
	"strings"

	"github.com/hashicorp/go-version"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
)

var objectAsOptions = basetypes.ObjectAsOptions{}

const (
	roleControlPlane    = "control-plane"
	scalingAutoscaled   = "autoscaled"
	upgradePolicyManual = "manual"
)

const recreateHint = "FlexKube cannot change this on an existing cluster. To get it, recreate the cluster " +
	"on purpose, for example with `terraform apply -replace=<address>`; every workload on it is lost."

// ModifyPlan enforces the ownership rules of the design: values the API
// cannot change are plan errors instead of replacements, server-owned counts
// are never planned against the server, and a version floor only turns into
// an upgrade when the cluster is below it.
func (r *flexkubeClusterResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		return // destroy
	}

	var plan, config flexkubeClusterModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}

	planPools := plan.nodePools(ctx, &resp.Diagnostics)
	configPools := config.nodePools(ctx, &resp.Diagnostics)
	if planPools == nil || resp.Diagnostics.HasError() {
		return // node_pools unknown until apply; checked again then
	}

	autoscaled := plan.ScalingPolicy.ValueString() == scalingAutoscaled

	if req.State.Raw.IsNull() {
		planCreate(planPools, configPools, autoscaled, &resp.Diagnostics)
		plan.setNodePools(ctx, planPools, &resp.Diagnostics)
		resp.Diagnostics.Append(resp.Plan.Set(ctx, &plan)...)
		return
	}

	var state flexkubeClusterModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	statePools := state.nodePools(ctx, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	checkImmutable(plan, state, &resp.Diagnostics)
	planPoolsUpdate(planPools, configPools, statePools, autoscaled, &resp.Diagnostics)
	planVersions(&plan, state, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	plan.setNodePools(ctx, planPools, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.Plan.Set(ctx, &plan)...)
}

func poolPath(name string, attr string) path.Path {
	return path.Root("node_pools").AtMapKey(name).AtName(attr)
}

// planCreate fills in replicas the configuration left out and checks the
// create-time rules of the API.
func planCreate(plan, config map[string]flexkubeNodePoolModel, autoscaled bool, diags *diag.Diagnostics) {
	hasControlPlane := false
	runningWorkers := false // a worker pool planned with replicas >= 1, or unknown
	for name, p := range plan {
		if p.Role.ValueString() == roleControlPlane {
			hasControlPlane = true
		}
		cfg := config[name]
		if p.Min.IsUnknown() {
			if p.Role.ValueString() != roleControlPlane {
				runningWorkers = true // cannot tell yet; the API decides
			}
			continue
		}
		if cfg.Replicas.IsNull() {
			// The autoscaler boots a pool at its floor, and the API requires
			// replicas == min under autoscaled. Manual pools start there too.
			p.Replicas = p.Min
		} else if autoscaled && p.Role.ValueString() != roleControlPlane && !cfg.Replicas.IsUnknown() &&
			cfg.Replicas.ValueInt64() != p.Min.ValueInt64() {
			diags.AddAttributeError(poolPath(name, "replicas"), "replicas must be omitted under autoscaled",
				"With scaling_policy = \"autoscaled\", cluster-autoscaler owns worker replicas and starts the pool at min. Remove replicas from this pool.")
		}
		checkCounts(name, p, diags)
		if p.Role.ValueString() != roleControlPlane && (p.Replicas.IsUnknown() || p.Replicas.ValueInt64() >= 1) {
			runningWorkers = true
		}
		plan[name] = p
	}
	if !runningWorkers {
		diags.AddAttributeError(path.Root("node_pools"), "No worker pool with replicas",
			"FlexKube creates a cluster only with at least one worker pool starting at replicas >= 1 (E040140). "+
				"Set min (or replicas) of a worker pool to 1 or more.")
	}
	if !hasControlPlane {
		diags.AddAttributeError(path.Root("node_pools"), "No control-plane pool",
			"A cluster needs exactly one pool with role = \"control-plane\".")
	}
}

func checkCounts(name string, p flexkubeNodePoolModel, diags *diag.Diagnostics) {
	if p.Min.IsUnknown() || p.Max.IsUnknown() || p.Replicas.IsUnknown() {
		return
	}
	lo, hi, n := p.Min.ValueInt64(), p.Max.ValueInt64(), p.Replicas.ValueInt64()
	if lo > hi {
		diags.AddAttributeError(poolPath(name, "min"), "min is above max", fmt.Sprintf("min (%d) must be at most max (%d).", lo, hi))
	}
	if n < lo || n > hi {
		diags.AddAttributeError(poolPath(name, "replicas"), "replicas out of bounds",
			fmt.Sprintf("replicas (%d) must satisfy min (%d) <= replicas <= max (%d).", n, lo, hi))
	}
}

func checkImmutable(plan, state flexkubeClusterModel, diags *diag.Diagnostics) {
	if !plan.Name.Equal(state.Name) {
		diags.AddAttributeError(path.Root("name"), "Cluster name cannot change", recreateHint)
	}
	if !plan.Location.IsUnknown() && !plan.Location.Equal(state.Location) {
		diags.AddAttributeError(path.Root("location"), "Cluster location cannot change", recreateHint)
	}
}

// planPoolsUpdate checks pool changes against what the API can do and plans
// replicas: the server's value when the configuration leaves it out, raised to
// a raised min because the API does the same.
func planPoolsUpdate(plan, config, state map[string]flexkubeNodePoolModel, autoscaled bool, diags *diag.Diagnostics) {
	for name := range plan {
		if _, ok := state[name]; !ok {
			diags.AddAttributeError(path.Root("node_pools").AtMapKey(name), "Node pools cannot be added",
				"FlexKube has no way to add a pool to an existing cluster yet. "+recreateHint)
		}
	}
	for name := range state {
		if _, ok := plan[name]; !ok {
			diags.AddAttributeError(path.Root("node_pools"), "Node pools cannot be removed",
				fmt.Sprintf("Pool %q is in the cluster but not in the configuration. FlexKube has no way to remove a pool from an existing cluster. %s", name, recreateHint))
		}
	}
	if diags.HasError() {
		return
	}

	for name, p := range plan {
		s := state[name]
		cfg := config[name]

		for attr, same := range map[string]bool{
			"role":             p.Role.Equal(s.Role),
			"instance_type":    p.InstanceType.Equal(s.InstanceType),
			"contract_id":      p.ContractID.Equal(s.ContractID),
			"labels":           p.Labels.Equal(s.Labels),
			"allow_scheduling": p.AllowScheduling.IsUnknown() || p.AllowScheduling.Equal(s.AllowScheduling),
		} {
			if !same {
				diags.AddAttributeError(poolPath(name, attr), fmt.Sprintf("Node pool %s cannot change", attr), recreateHint)
			}
		}

		if !p.Max.IsUnknown() && p.Max.ValueInt64() < s.Max.ValueInt64() {
			diags.AddAttributeError(poolPath(name, "max"), "max cannot be lowered",
				fmt.Sprintf("FlexKube does not shrink a pool's max yet (%d to %d). Raise it, or keep it.", s.Max.ValueInt64(), p.Max.ValueInt64()))
		}

		isCP := p.Role.ValueString() == roleControlPlane

		switch {
		case cfg.Replicas.IsNull():
			p.Replicas = s.Replicas
			if !p.Min.IsUnknown() && p.Min.ValueInt64() > s.Replicas.ValueInt64() {
				p.Replicas = p.Min
			}
		case autoscaled && !isCP:
			diags.AddAttributeError(poolPath(name, "replicas"), "replicas must be omitted under autoscaled",
				"With scaling_policy = \"autoscaled\", cluster-autoscaler owns worker replicas and the API refuses a write to them. Remove replicas from this pool.")
		}

		if isCP && (!p.Min.Equal(s.Min) || !p.Max.Equal(s.Max) || !p.Replicas.Equal(s.Replicas)) {
			diags.AddAttributeError(poolPath(name, "replicas"), "The control-plane pool cannot be resized",
				"FlexKube refuses any count change on the control-plane pool. Keep replicas, min and max as they are.")
		}

		checkCounts(name, p, diags)
		plan[name] = p
	}
}

// planVersions turns the version floors into the planned pins. The pins are
// server-owned and stay what the server reported unless a floor rises above
// them, which plans an upgrade to exactly the floor.
func planVersions(plan *flexkubeClusterModel, state flexkubeClusterModel, diags *diag.Diagnostics) {
	plan.TalosVersion = state.TalosVersion
	plan.KubernetesVersion = state.KubernetesVersion

	talos := floorAbovePin(path.Root("min_talos_version"), plan.MinTalosVersion, state.TalosVersion, diags)
	kube := floorAbovePin(path.Root("min_kubernetes_version"), plan.MinKubernetesVersion, state.KubernetesVersion, diags)
	if diags.HasError() || (!talos && !kube) {
		return
	}

	if talos && kube {
		diags.AddError("One upgrade at a time",
			"Both min_talos_version and min_kubernetes_version are above the versions the cluster runs. "+
				"FlexKube upgrades one component at a time: raise one floor, apply, wait for the rollout "+
				"(see the i3dnet_flexkube_cluster_status data source), then raise the other.")
		return
	}

	if plan.UpgradePolicy.ValueString() != upgradePolicyManual {
		attr := "min_talos_version"
		if kube {
			attr = "min_kubernetes_version"
		}
		diags.AddAttributeError(path.Root(attr), "Choosing a version needs upgrade_policy = \"manual\"",
			"The floor is above the version the cluster runs, which asks FlexKube for that exact version. "+
				"Under upgrade_policy = \"automatic\" FlexKube chooses versions and refuses a named one. "+
				"Set upgrade_policy = \"manual\" in the same change, or lower the floor and let the maintenance window upgrade the cluster.")
		return
	}

	if talos {
		plan.TalosVersion = plan.MinTalosVersion
	}
	if kube {
		plan.KubernetesVersion = plan.MinKubernetesVersion
	}
}

// floorAbovePin reports whether floor is a known version above pin.
func floorAbovePin(p path.Path, floor, pin types.String, diags *diag.Diagnostics) bool {
	if floor.IsNull() || floor.IsUnknown() || floor.ValueString() == "" {
		return false
	}
	f, err := parseVersion(floor.ValueString())
	if err != nil {
		diags.AddAttributeError(p, "Invalid version", fmt.Sprintf("%q is not a version: %s", floor.ValueString(), err))
		return false
	}
	if pin.IsNull() || pin.IsUnknown() || pin.ValueString() == "" {
		return false // nothing pinned yet: nothing to compare against
	}
	cur, err := parseVersion(pin.ValueString())
	if err != nil {
		return false // the API's own spelling; leave the pin alone
	}
	return f.GreaterThan(cur)
}

func parseVersion(s string) (*version.Version, error) {
	return version.NewVersion(strings.TrimPrefix(strings.TrimSpace(s), "v"))
}
