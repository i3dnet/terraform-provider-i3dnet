package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"terraform-provider-i3dnet/internal/flexkube_api"

	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-framework-timeouts/resource/timeouts"
	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/listvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
	"github.com/oapi-codegen/nullable"
)

var (
	_ resource.Resource                   = (*flexkubeClusterResource)(nil)
	_ resource.ResourceWithConfigure      = (*flexkubeClusterResource)(nil)
	_ resource.ResourceWithImportState    = (*flexkubeClusterResource)(nil)
	_ resource.ResourceWithModifyPlan     = (*flexkubeClusterResource)(nil)
	_ resource.ResourceWithValidateConfig = (*flexkubeClusterResource)(nil)
)

const (
	flexkubeCreateTimeout = 60 * time.Minute
	flexkubeUpdateTimeout = 60 * time.Minute
	flexkubeDeleteTimeout = 60 * time.Minute

	// flexkubeWriteAttempts bounds the GET + write loop that a 412 (another
	// writer moved the ETag) or a lost response restarts.
	flexkubeWriteAttempts = 3
)

func NewFlexkubeClusterResource() resource.Resource {
	return &flexkubeClusterResource{}
}

type flexkubeClusterResource struct {
	client *flexkube_api.ClientWithResponses
	// poll returns the schedule for the provisioning and deletion waits.
	// Tests replace it with a fast one.
	poll func() *pollSchedule
	// retryDelay is the step of the linear backoff between create attempts
	// that got no response.
	retryDelay time.Duration
}

// flexkubeDefaultPoll is the wait schedule a configured resource uses. A
// variable so that tests driving the provider end to end can make it fast.
var flexkubeDefaultPoll = newDeliveryPoll

func (r *flexkubeClusterResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = flexkubeClientFromProviderData(req.ProviderData, &resp.Diagnostics)
	if r.poll == nil {
		r.poll = flexkubeDefaultPoll
	}
	if r.retryDelay == 0 {
		r.retryDelay = 2 * time.Second
	}
}

func (r *flexkubeClusterResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_flexkube_cluster"
}

func (r *flexkubeClusterResource) Schema(ctx context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	keepState := []planmodifier.String{stringplanmodifier.UseStateForUnknown()}

	resp.Schema = schema.Schema{
		MarkdownDescription: "A FlexKube Kubernetes cluster on i3D.net bare metal.\n\n" +
			"FlexKube upgrades clusters on its own inside the maintenance window. The cluster's versions are " +
			"therefore split in two: `min_talos_version` and `min_kubernetes_version` are floors you own, and " +
			"`talos_version` and `kubernetes_version` report what the cluster is pinned to. A platform upgrade " +
			"moves the pin and never produces a diff. Raising a floor above the pin requests that exact version " +
			"and needs `upgrade_policy = \"manual\"`.\n\n" +
			"Name, location, the set of node pools and a pool's instance type, role, labels, contract and " +
			"`allow_scheduling` cannot change on an existing cluster. Changing them is a plan error, not a " +
			"replacement: replacing a cluster loses every workload on it, so it has to be asked for with " +
			"`terraform apply -replace`.\n\n" +
			"A cluster needs exactly one `control-plane` pool of a fixed, odd size and at least one `worker` pool " +
			"that starts with `replicas` of 1 or more. These are checked at plan time.\n\n" +
			"Changing a worker pool's `replicas`, or raising its `min` above `replicas`, waits until the pool holds " +
			"that many Ready nodes, or until the removed nodes have left the cluster, within the `update` timeout. " +
			"Raising a `min_*_version` floor waits until the cluster runs that version, within the same timeout. The " +
			"status the wait reads can lag up to 15 minutes, and a rollout reboots every node, so raise `timeouts.update` " +
			"for large clusters. A failed rollout fails the apply.\n\n" +
			"After `terraform import`, a `timeouts` block in the configuration shows as an in-place change. " +
			"Applying it only updates the state.\n\n" +
			"The guide *Managing FlexKube clusters with Terraform* covers deploying into the cluster, fetching a " +
			"kubeconfig for `kubectl`, scaling and upgrades.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "The cluster's public UUID.",
				Computed:            true,
				PlanModifiers:       keepState,
			},
			"name": schema.StringAttribute{
				MarkdownDescription: "Cluster name, unique in the organization: a DNS label (lowercase letters, digits and '-') of at most 63 characters. Cannot change.",
				Required:            true,
				Validators: []validator.String{
					stringvalidator.LengthBetween(1, 63),
					stringvalidator.RegexMatches(dnsLabel, "must be a DNS label: lowercase letters, digits and '-', starting and ending with a letter or digit"),
				},
			},
			"location": schema.StringAttribute{
				MarkdownDescription: "FlexMetal location name where FlexKube is offered, e.g. `EU: Rotterdam`; the `name` of the `i3dnet_locations` data source. Cannot change.",
				Required:            true,
			},
			"node_pools": schema.MapNestedAttribute{
				MarkdownDescription: "Node pools keyed by pool name (a DNS label, at most 56 characters). Exactly one pool has role `control-plane`. Pools cannot be added or removed after create.",
				Required:            true,
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"role": schema.StringAttribute{
							MarkdownDescription: "`control-plane` or `worker`. Cannot change.",
							Required:            true,
							Validators:          []validator.String{stringvalidator.OneOf("control-plane", "worker")},
						},
						"instance_type": schema.StringAttribute{
							MarkdownDescription: "FlexMetal instance type. Cannot change.",
							Required:            true,
						},
						"replicas": schema.Int64Attribute{
							MarkdownDescription: "Node count. Optional: omitted, it starts at `min` and then follows the cluster. " +
								"Must be omitted on worker pools under `scaling_policy = \"autoscaled\"`, where cluster-autoscaler owns it. " +
								"The control-plane pool cannot be resized.",
							Optional:   true,
							Computed:   true,
							Validators: []validator.Int64{int64validator.AtLeast(0)},
						},
						"min": schema.Int64Attribute{
							MarkdownDescription: "Lower bound for `replicas`. Raising it above `replicas` raises `replicas` with it.",
							Required:            true,
							Validators:          []validator.Int64{int64validator.AtLeast(0)},
						},
						"max": schema.Int64Attribute{
							MarkdownDescription: "Upper bound for `replicas`, charged against your FlexMetal quota. Can be raised, not lowered.",
							Required:            true,
							Validators:          []validator.Int64{int64validator.AtLeast(0)},
						},
						"labels": schema.MapAttribute{
							MarkdownDescription: "Kubernetes node labels. Cannot change.",
							Optional:            true,
							ElementType:         types.StringType,
						},
						"allow_scheduling": schema.BoolAttribute{
							MarkdownDescription: "Allow workloads on control-plane nodes. Ignored on worker pools. Cannot change.",
							Optional:            true,
							Computed:            true,
							Default:             booldefault.StaticBool(false),
						},
						"contract_id": schema.StringAttribute{
							MarkdownDescription: "FlexMetal contract the pool's servers are requested against. Omitted means on-demand. Cannot change.",
							Optional:            true,
							Validators: []validator.String{
								stringvalidator.RegexMatches(contractID, "must be a FlexMetal contract id: 1-240 characters from A-Z, 0-9, '_', '-' and '.'"),
							},
						},
					},
				},
			},
			"scaling_policy": schema.StringAttribute{
				MarkdownDescription: "Who owns worker pool counts: `manual` (you) or `autoscaled` (cluster-autoscaler). Defaults to `manual`.",
				Optional:            true,
				Computed:            true,
				Default:             stringdefault.StaticString("manual"),
				Validators:          []validator.String{stringvalidator.OneOf("manual", "autoscaled")},
			},
			"upgrade_policy": schema.StringAttribute{
				MarkdownDescription: "Who owns the versions: `automatic` (FlexKube upgrades inside the maintenance window, as far as `track` allows) or `manual` (you raise the `min_*_version` floors). Defaults to `automatic`.",
				Optional:            true,
				Computed:            true,
				Default:             stringdefault.StaticString("automatic"),
				Validators:          []validator.String{stringvalidator.OneOf("automatic", "manual")},
			},
			"track": schema.StringAttribute{
				MarkdownDescription: "How far an automatic upgrade may move the cluster: `patch` (stay on the current minor), `stable` or `rapid`. Only `patch` is generally available. Defaults to `patch`.",
				Optional:            true,
				Computed:            true,
				Default:             stringdefault.StaticString("patch"),
				Validators:          []validator.String{stringvalidator.OneOf("patch", "stable", "rapid")},
			},
			"maintenance_window": schema.SingleNestedAttribute{
				MarkdownDescription: "Weekly window in which automatic upgrades may start. Without one, the cluster upgrades inside i3D.net's default window. Removing it clears the window.",
				Optional:            true,
				Attributes: map[string]schema.Attribute{
					"days": schema.ListAttribute{
						MarkdownDescription: "Weekdays: `mon` to `sun`.",
						Required:            true,
						ElementType:         types.StringType,
						Validators: []validator.List{
							listvalidator.SizeAtLeast(1),
							listvalidator.ValueStringsAre(stringvalidator.OneOf("mon", "tue", "wed", "thu", "fri", "sat", "sun")),
						},
					},
					"start": schema.StringAttribute{
						MarkdownDescription: "Start time, `HH:MM` in 24h, in `timezone`.",
						Required:            true,
						Validators:          []validator.String{stringvalidator.RegexMatches(hhmm, "must be HH:MM in 24h")},
					},
					"duration_minutes": schema.Int64Attribute{
						MarkdownDescription: "How long the window stays open, at least 240. May run past midnight.",
						Required:            true,
						Validators:          []validator.Int64{int64validator.AtLeast(240)},
					},
					"timezone": schema.StringAttribute{
						MarkdownDescription: "IANA time zone, e.g. `Europe/Amsterdam`.",
						Required:            true,
					},
				},
			},
			"public_ports": schema.SetNestedAttribute{
				MarkdownDescription: "Public ports or ranges the cluster's LoadBalancer pool needs, at most 64. Removing it clears the list.",
				Optional:            true,
				Validators:          []validator.Set{setvalidator.SizeAtMost(64)},
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"port": schema.Int64Attribute{
							Required:   true,
							Validators: []validator.Int64{int64validator.Between(1, 65535)},
						},
						"end_port": schema.Int64Attribute{
							MarkdownDescription: "Last port of a range, at most 1024 ports wide. Omit for a single port.",
							Optional:            true,
							Validators:          []validator.Int64{int64validator.Between(1, 65535)},
						},
						"protocol": schema.StringAttribute{
							Required:   true,
							Validators: []validator.String{stringvalidator.OneOf("TCP", "UDP")},
						},
					},
				},
			},
			"min_talos_version": schema.StringAttribute{
				MarkdownDescription: "Floor for the Talos version. Sent as the exact version at create. Later, a value above `talos_version` requests that exact version (needs `upgrade_policy = \"manual\"`); a value at or below it does nothing.",
				Optional:            true,
			},
			"min_kubernetes_version": schema.StringAttribute{
				MarkdownDescription: "Floor for the Kubernetes version, with the same rules as `min_talos_version`. Raise one floor per apply: FlexKube upgrades one component at a time.",
				Optional:            true,
			},
			"talos_version": schema.StringAttribute{
				MarkdownDescription: "Talos version the cluster is pinned to. Moves when FlexKube upgrades the cluster. The `i3dnet_flexkube_cluster_status` data source shows the rollout.",
				Computed:            true,
			},
			"kubernetes_version": schema.StringAttribute{
				MarkdownDescription: "Kubernetes version the cluster is pinned to. Moves when FlexKube upgrades the cluster.",
				Computed:            true,
			},
			"cilium_version": schema.StringAttribute{
				MarkdownDescription: "Cilium version pinned at create.",
				Computed:            true,
				PlanModifiers:       keepState,
			},
			"state": schema.StringAttribute{
				MarkdownDescription: "Lifecycle state: `pending`, `creating`, `active`, `deleting`, `deleted` or `failed`.",
				Computed:            true,
				PlanModifiers:       keepState,
			},
			"omni_cluster_id": schema.StringAttribute{
				MarkdownDescription: "Omni cluster ID, for support requests.",
				Computed:            true,
				PlanModifiers:       keepState,
			},
			"created_at": schema.StringAttribute{
				MarkdownDescription: "Creation time, RFC 3339.",
				Computed:            true,
				PlanModifiers:       keepState,
			},
			"timeouts": timeouts.Attributes(ctx, timeouts.Opts{Create: true, Update: true, Delete: true}),
		},
	}
}

func (r *flexkubeClusterResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var cfg flexkubeClusterModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	for _, attr := range []struct {
		name string
		v    types.String
	}{{"min_talos_version", cfg.MinTalosVersion}, {"min_kubernetes_version", cfg.MinKubernetesVersion}} {
		if attr.v.IsNull() || attr.v.IsUnknown() {
			continue
		}
		if _, err := parseVersion(attr.v.ValueString()); err != nil {
			resp.Diagnostics.AddAttributeError(path.Root(attr.name), "Invalid version",
				fmt.Sprintf("%q is not a version: %s", attr.v.ValueString(), err))
		}
	}

	validatePublicPorts(cfg.publicPortModels(ctx, &resp.Diagnostics), &resp.Diagnostics)

	pools := cfg.nodePools(ctx, &resp.Diagnostics)
	controlPlanes := 0
	for name, p := range pools {
		if p.Role.ValueString() == roleControlPlane {
			controlPlanes++
			validateControlPlaneCounts(name, p, &resp.Diagnostics)
		}
		if len(name) > 56 || !dnsLabel.MatchString(name) {
			resp.Diagnostics.AddAttributeError(path.Root("node_pools").AtMapKey(name), "Invalid pool name",
				"A pool name is a DNS label (lowercase letters, digits and '-') of at most 56 characters.")
		}
		if name == "control-planes" && p.Role.ValueString() != roleControlPlane {
			resp.Diagnostics.AddAttributeError(path.Root("node_pools").AtMapKey(name), "Reserved pool name",
				"Omni gives the name control-planes to the control-plane machine set; a worker pool cannot use it.")
		}
	}
	if pools != nil && controlPlanes != 1 {
		resp.Diagnostics.AddAttributeError(path.Root("node_pools"), "Exactly one control-plane pool",
			fmt.Sprintf("Found %d pools with role = \"control-plane\"; a cluster needs exactly one.", controlPlanes))
	}
}

func (r *flexkubeClusterResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan flexkubeClusterModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	timeout, d := plan.Timeouts.Create(ctx, flexkubeCreateTimeout)
	resp.Diagnostics.Append(d...)
	if resp.Diagnostics.HasError() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	body := plan.createRequest(ctx, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	// One key for every attempt: a create whose response was lost is replayed
	// by the API instead of creating a second cluster.
	key := uuid.NewString()
	var created flexkube_api.Response[flexkube_api.Cluster]
	var err error
	for attempt := 1; attempt <= flexkubeWriteAttempts; attempt++ {
		created, err = flexkube_api.Do[flexkube_api.Cluster](r.client.CreateCluster(ctx, &flexkube_api.CreateClusterParams{IdempotencyKey: &key}, body))
		if !errors.Is(err, flexkube_api.ErrNoResponse) || ctx.Err() != nil {
			break
		}
		tflog.Warn(ctx, "create got no response; retrying with the same idempotency key", map[string]any{"attempt": attempt, "error": err.Error()})
		if serr := sleepCtx(ctx, time.Duration(attempt)*r.retryDelay); serr != nil {
			break
		}
	}
	if err != nil {
		addFlexkubeErrorToDiags("Could not create the FlexKube cluster", err, &resp.Diagnostics)
		return
	}

	id := created.Body.Id
	// Saved before the wait: if provisioning fails or times out, the cluster
	// stays in state (tainted) so it can be destroyed or inspected.
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), id)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if err := r.waitForProvisioning(ctx, id); err != nil {
		addFlexkubeErrorToDiags(fmt.Sprintf("FlexKube cluster %s did not provision", id), err, &resp.Diagnostics)
		return
	}

	got, err := flexkube_api.Do[flexkube_api.Cluster](r.client.GetCluster(ctx, id))
	if err != nil {
		addFlexkubeErrorToDiags("Could not read the new FlexKube cluster", err, &resp.Diagnostics)
		return
	}

	state := plan
	state.applyServerValues(ctx, plan, got.Body, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// applyServerValues fills m (a copy of the plan) with the server's answer
// where the plan left values unknown, and keeps the plan's known values: an
// autoscaler or a scheduled upgrade landing during the apply would otherwise
// make the result inconsistent with the plan. The next refresh picks them up.
func (m *flexkubeClusterModel) applyServerValues(ctx context.Context, plan flexkubeClusterModel, c flexkube_api.Cluster, diags *diag.Diagnostics) {
	var server flexkubeClusterModel
	server.Location = plan.Location
	server.fillFromAPI(ctx, c, diags)

	m.ID = server.ID
	pick := func(planned, srv types.String) types.String {
		if planned.IsUnknown() {
			return srv
		}
		return planned
	}
	m.TalosVersion = pick(plan.TalosVersion, server.TalosVersion)
	m.KubernetesVersion = pick(plan.KubernetesVersion, server.KubernetesVersion)
	m.CiliumVersion = pick(plan.CiliumVersion, server.CiliumVersion)
	m.State = pick(plan.State, server.State)
	m.OmniClusterID = pick(plan.OmniClusterID, server.OmniClusterID)
	m.CreatedAt = pick(plan.CreatedAt, server.CreatedAt)

	planPools := plan.nodePools(ctx, diags)
	serverPools := server.nodePools(ctx, diags)
	for name, p := range planPools {
		if s, ok := serverPools[name]; ok && p.Replicas.IsUnknown() {
			p.Replicas = s.Replicas
		}
		planPools[name] = p
	}
	m.setNodePools(ctx, planPools, diags)
}

func (r *flexkubeClusterResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state flexkubeClusterModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	got, err := flexkube_api.Do[flexkube_api.Cluster](r.client.GetCluster(ctx, state.ID.ValueString()))
	if flexkube_api.IsStatus(err, http.StatusNotFound) {
		tflog.Warn(ctx, "FlexKube cluster is gone; removing it from state", map[string]any{"id": state.ID.ValueString()})
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		addFlexkubeErrorToDiags("Could not read the FlexKube cluster", err, &resp.Diagnostics)
		return
	}

	// Only a 404 removes the cluster from state. One with a deletion request
	// still exists and still bills; a failed teardown is re-armed only by a
	// destroy, which needs the cluster in state.
	if got.Body.DeletionRequestedAt.IsSpecified() && !got.Body.DeletionRequestedAt.IsNull() {
		detail := fmt.Sprintf("Cluster %s has a deletion request and is being torn down; changes to it will be refused.", got.Body.Id)
		if got.Body.State == flexkube_api.ClusterStateFailed {
			detail = fmt.Sprintf("The teardown of cluster %s failed. Run terraform destroy to retry it.", got.Body.Id)
		}
		resp.Diagnostics.AddWarning("FlexKube cluster is being deleted", detail)
	}

	state.fillFromAPI(ctx, got.Body, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *flexkubeClusterResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state flexkubeClusterModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	timeout, d := plan.Timeouts.Update(ctx, flexkubeUpdateTimeout)
	resp.Diagnostics.Append(d...)
	if resp.Diagnostics.HasError() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	id := state.ID.ValueString()

	patch, changed := patchRequest(ctx, plan, state, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	var last *flexkube_api.Cluster
	if changed {
		c, err := r.patch(ctx, id, patch)
		if err != nil {
			addFlexkubeErrorToDiags("Could not update the FlexKube cluster", err, &resp.Diagnostics)
			return
		}
		last = &c
	}

	type requestedUpgrade struct {
		component flexkube_api.CreateClusterUpgradeRequestComponent
		version   string
	}
	var upgraded []requestedUpgrade

	// After the PATCH: a switch to upgrade_policy = "manual" in the same plan
	// has to land before a named version is accepted.
	for _, u := range []struct {
		component    flexkube_api.CreateClusterUpgradeRequestComponent
		planned, was types.String
	}{
		{flexkube_api.Talos, plan.TalosVersion, state.TalosVersion},
		{flexkube_api.Kubernetes, plan.KubernetesVersion, state.KubernetesVersion},
	} {
		if u.planned.IsUnknown() || u.planned.IsNull() || u.planned.Equal(u.was) {
			continue
		}
		c, err := r.upgrade(ctx, id, u.component, u.planned.ValueString())
		if err != nil {
			addFlexkubeErrorToDiags(fmt.Sprintf("Could not upgrade %s to %s", u.component, u.planned.ValueString()), err, &resp.Diagnostics)
			return
		}
		last = &c
		upgraded = append(upgraded, requestedUpgrade{u.component, u.planned.ValueString()})
	}

	if last == nil {
		got, err := flexkube_api.Do[flexkube_api.Cluster](r.client.GetCluster(ctx, id))
		if err != nil {
			addFlexkubeErrorToDiags("Could not read the FlexKube cluster", err, &resp.Diagnostics)
			return
		}
		last = &got.Body
	}

	newState := plan
	newState.applyServerValues(ctx, plan, *last, &resp.Diagnostics)
	// Saved before the wait: the API has accepted the change, so a timeout below
	// must not make the next plan send it again.
	resp.Diagnostics.Append(resp.State.Set(ctx, &newState)...)
	if resp.Diagnostics.HasError() {
		return
	}

	autoscaled := plan.ScalingPolicy.ValueString() == "autoscaled"
	resized := resizedPools(plan.nodePools(ctx, &resp.Diagnostics), state.nodePools(ctx, &resp.Diagnostics), autoscaled)
	if err := r.waitForPools(ctx, id, resized); err != nil {
		addFlexkubeErrorToDiags(fmt.Sprintf("FlexKube cluster %s did not reach its node pool sizes", id), err, &resp.Diagnostics)
		return
	}
	for _, u := range upgraded {
		if err := r.waitForUpgrade(ctx, id, u.component, u.version); err != nil {
			addFlexkubeErrorToDiags(fmt.Sprintf("FlexKube cluster %s did not finish upgrading %s", id, u.component), err, &resp.Diagnostics)
			return
		}
	}
}

// patchRequest is the merge patch from state to plan: only what changed, and
// for a pool only the counts that changed.
func patchRequest(ctx context.Context, plan, state flexkubeClusterModel, diags *diag.Diagnostics) (flexkube_api.PatchClusterRequest, bool) {
	var p flexkube_api.PatchClusterRequest
	changed := false

	if !plan.ScalingPolicy.Equal(state.ScalingPolicy) {
		v := flexkube_api.ScalingPolicy(plan.ScalingPolicy.ValueString())
		p.ScalingPolicy, changed = &v, true
	}
	if !plan.UpgradePolicy.Equal(state.UpgradePolicy) {
		v := flexkube_api.UpgradePolicy(plan.UpgradePolicy.ValueString())
		p.UpgradePolicy, changed = &v, true
	}
	if !plan.Track.Equal(state.Track) {
		v := flexkube_api.Track(plan.Track.ValueString())
		p.Track, changed = &v, true
	}
	if !plan.MaintenanceWindow.Equal(state.MaintenanceWindow) {
		changed = true
		if w := plan.maintenanceWindow(ctx, diags); w != nil {
			p.MaintenanceWindow = nullable.NewNullableWithValue(*w)
		} else {
			p.MaintenanceWindow = nullable.NewNullNullable[flexkube_api.MaintenanceWindow]()
		}
	}
	if !plan.PublicPorts.Equal(state.PublicPorts) {
		ports := plan.publicPorts(ctx, diags)
		if ports == nil {
			ports = []flexkube_api.PublicPort{}
		}
		p.PublicPorts, changed = &ports, true
	}

	planPools := plan.nodePools(ctx, diags)
	statePools := state.nodePools(ctx, diags)
	autoscaled := plan.ScalingPolicy.ValueString() == scalingAutoscaled
	var pools []flexkube_api.PatchNodePool
	for _, name := range sortedKeys(planPools) {
		np, sp := planPools[name], statePools[name]
		entry := flexkube_api.PatchNodePool{Name: name}
		touched := false
		if !np.Min.Equal(sp.Min) {
			v := int(np.Min.ValueInt64())
			entry.Min, touched = &v, true
		}
		if !np.Max.Equal(sp.Max) {
			v := int(np.Max.ValueInt64())
			entry.Max, touched = &v, true
		}
		// A replicas the plan only raised to follow min is the server's own
		// doing; sending it would be refused under autoscaled.
		followsMin := !np.Min.Equal(sp.Min) && np.Replicas.Equal(np.Min)
		if !autoscaled && !np.Replicas.Equal(sp.Replicas) && !followsMin {
			v := int(np.Replicas.ValueInt64())
			entry.Replicas, touched = &v, true
		}
		if touched {
			pools = append(pools, entry)
		}
	}
	if len(pools) > 0 {
		p.NodePools, changed = &pools, true
	}

	return p, changed
}

// patch sends a merge patch with a fresh If-Match. Another writer (the
// autoscaler, a scheduled upgrade) moving the ETag between the read and the
// write is a 412, answered by reading again.
func (r *flexkubeClusterResource) patch(ctx context.Context, id string, body flexkube_api.PatchClusterRequest) (flexkube_api.Cluster, error) {
	key := uuid.NewString()
	var lastErr error
	for attempt := 1; attempt <= flexkubeWriteAttempts; attempt++ {
		cur, err := flexkube_api.Do[flexkube_api.Cluster](r.client.GetCluster(ctx, id))
		if err != nil {
			return flexkube_api.Cluster{}, err
		}
		etag := cur.Header.Get("ETag")

		out, err := flexkube_api.Do[flexkube_api.Cluster](r.client.PatchClusterWithApplicationMergePatchPlusJSONBody(ctx, id,
			&flexkube_api.PatchClusterParams{IfMatch: etag, IdempotencyKey: &key}, body))
		if err == nil {
			return out.Body, nil
		}
		lastErr = err
		switch {
		case flexkube_api.IsStatus(err, http.StatusPreconditionFailed):
			// A 412 records nothing under the key, so the retry runs fresh.
			tflog.Info(ctx, "cluster changed between read and patch; retrying", map[string]any{"attempt": attempt})
		case errors.Is(err, flexkube_api.ErrNoResponse) && ctx.Err() == nil:
			// Same key and body: a patch that committed is replayed.
			tflog.Warn(ctx, "patch got no response; retrying with the same idempotency key", map[string]any{"attempt": attempt})
		default:
			return flexkube_api.Cluster{}, err
		}
	}
	return flexkube_api.Cluster{}, lastErr
}

// upgrade requests one component at an exact version. A version the cluster
// already pins (E040360) is what was asked for, not a failure.
func (r *flexkubeClusterResource) upgrade(ctx context.Context, id string, component flexkube_api.CreateClusterUpgradeRequestComponent, version string) (flexkube_api.Cluster, error) {
	body := flexkube_api.CreateClusterUpgradeRequest{Component: component, Version: nullable.NewNullableWithValue(version)}
	out, err := flexkube_api.Do[flexkube_api.Cluster](r.client.CreateClusterUpgrade(ctx, id, body))
	var apiErr *flexkube_api.APIError
	if errors.As(err, &apiErr) && apiErr.Code() == "E040360" {
		got, gerr := flexkube_api.Do[flexkube_api.Cluster](r.client.GetCluster(ctx, id))
		return got.Body, gerr
	}
	return out.Body, err
}

func (r *flexkubeClusterResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state flexkubeClusterModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	timeout, d := state.Timeouts.Delete(ctx, flexkubeDeleteTimeout)
	resp.Diagnostics.Append(d...)
	if resp.Diagnostics.HasError() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	id := state.ID.ValueString()
	gone, err := r.requestDeletion(ctx, id)
	if err != nil {
		addFlexkubeErrorToDiags("Could not delete the FlexKube cluster", err, &resp.Diagnostics)
		return
	}
	if gone {
		return
	}

	if err := r.waitForDeletion(ctx, id); err != nil {
		addFlexkubeErrorToDiags(fmt.Sprintf("FlexKube cluster %s did not finish deleting", id), err, &resp.Diagnostics)
	}
}

// requestDeletion sends DELETE with a fresh If-Match unless a deletion is
// already recorded. gone reports a cluster that no longer exists.
func (r *flexkubeClusterResource) requestDeletion(ctx context.Context, id string) (gone bool, err error) {
	for attempt := 1; attempt <= flexkubeWriteAttempts; attempt++ {
		cur, err := flexkube_api.Do[flexkube_api.Cluster](r.client.GetCluster(ctx, id))
		if flexkube_api.IsStatus(err, http.StatusNotFound) {
			return true, nil
		}
		if err != nil {
			return false, err
		}
		failed := cur.Body.State == flexkube_api.ClusterStateFailed
		requested := cur.Body.DeletionRequestedAt.IsSpecified() && !cur.Body.DeletionRequestedAt.IsNull()
		if requested && !failed {
			return false, nil // already on its way; a failed teardown is re-armed below
		}

		_, err = flexkube_api.Do[flexkube_api.Cluster](r.client.DeleteCluster(ctx, id,
			&flexkube_api.DeleteClusterParams{IfMatch: cur.Header.Get("ETag")}))
		switch {
		case err == nil:
			return false, nil
		case flexkube_api.IsStatus(err, http.StatusNotFound):
			return true, nil
		case flexkube_api.IsStatus(err, http.StatusPreconditionFailed),
			errors.Is(err, flexkube_api.ErrNoResponse) && ctx.Err() == nil:
			continue
		default:
			return false, err
		}
	}
	return false, fmt.Errorf("the cluster kept changing between read and delete after %d attempts", flexkubeWriteAttempts)
}

func (r *flexkubeClusterResource) waitForProvisioning(ctx context.Context, id string) error {
	schedule := r.poll()
	for {
		op, err := flexkube_api.Do[flexkube_api.OperationStatus](r.client.GetClusterProvisioning(ctx, id))
		switch {
		case errors.Is(err, flexkube_api.ErrNoResponse) && ctx.Err() == nil:
			// transient; poll again
		case err != nil:
			return err
		default:
			switch op.Body.Status {
			case flexkube_api.OperationStatusStatusSucceeded:
				return nil
			case flexkube_api.OperationStatusStatusFailed, flexkube_api.OperationStatusStatusCancelled:
				return operationError(op.Body, "provisioning "+string(op.Body.Status))
			}
			tflog.Debug(ctx, "waiting for FlexKube cluster provisioning", map[string]any{"id": id, "status": op.Body.Status})
		}
		if err := sleepCtx(ctx, schedule.next()); err != nil {
			return fmt.Errorf("timed out waiting for provisioning: %w", err)
		}
	}
}

func (r *flexkubeClusterResource) waitForDeletion(ctx context.Context, id string) error {
	schedule := r.poll()
	for {
		op, err := flexkube_api.Do[flexkube_api.OperationStatus](r.client.GetClusterDeletion(ctx, id))
		switch {
		case errors.Is(err, flexkube_api.ErrNoResponse) && ctx.Err() == nil:
		case flexkube_api.IsStatus(err, http.StatusNotFound):
			// Past the retention window, or never recorded: gone if the cluster is.
			_, gerr := flexkube_api.Do[flexkube_api.Cluster](r.client.GetCluster(ctx, id))
			if flexkube_api.IsStatus(gerr, http.StatusNotFound) {
				return nil
			}
		case err != nil:
			return err
		default:
			switch op.Body.Status {
			case flexkube_api.OperationStatusStatusSucceeded:
				return nil
			case flexkube_api.OperationStatusStatusFailed:
				return operationError(op.Body, "deletion failed; run terraform destroy again to retry the teardown")
			}
		}
		if err := sleepCtx(ctx, schedule.next()); err != nil {
			return fmt.Errorf("timed out waiting for deletion: %w", err)
		}
	}
}

func operationError(op flexkube_api.OperationStatus, fallback string) error {
	if op.Problem != nil {
		return &flexkube_api.APIError{StatusCode: op.Problem.Status, Problem: op.Problem}
	}
	return errors.New(fallback)
}

func (r *flexkubeClusterResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if _, err := uuid.Parse(req.ID); err != nil {
		resp.Diagnostics.AddError("Invalid import ID", fmt.Sprintf("Expected the cluster's UUID, got %q.", req.ID))
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
}
