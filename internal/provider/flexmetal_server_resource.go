package provider

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-timeouts/resource/timeouts"

	"terraform-provider-i3dnet/internal/one_api"
	"terraform-provider-i3dnet/internal/provider/modifiers"
	"terraform-provider-i3dnet/internal/provider/resource_flexmetal_server"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

var waitForReleasedTimeout = 5 * time.Minute

// releasePollInterval is flat rather than backed off: releasing a server
// normally completes in seconds, so latency matters more than request count.
const releasePollInterval = 2 * time.Second

var _ resource.Resource = (*serverResource)(nil)
var _ resource.ResourceWithConfigure = (*serverResource)(nil)

func NewServerResource() resource.Resource {
	return &serverResource{}
}

type serverResource struct {
	client *one_api.Client
}

type FlexmetalServerModel struct {
	resource_flexmetal_server.FlexmetalServerModel
	Timeouts timeouts.Value `tfsdk:"timeouts"`
}

func (r *serverResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = clientFromProviderData(req.ProviderData, &resp.Diagnostics)
}

func (r *serverResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_flexmetal_server"
}

func (r *serverResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	generatedSchema := resource_flexmetal_server.FlexmetalServerResourceSchema(ctx)

	generatedSchema.MarkdownDescription = "FlexMetal servers are physical servers that can be requested and released at will.\n\n" +
		"A How to Guide is available at this URL : https://docs.i3d.net/compute/flexmetal/api\n\n" +
		"~> **Note on import:** the API does not return `ssh_key`, `post_install_script`, " +
		"`os.kernel_params`, `os.partitions` or `os.ipxe_script_url`, so an imported server has " +
		"these unset. Add them to your configuration to match the server as it was provisioned; " +
		"note that a change to `post_install_script` forces replacement. A server in a placement group gets " +
		"`placement_group_id` from the API: put it in your configuration too, or the server is replaced."

	// make post_install_script, os.kernel_params and os.partitions as optional:true and computed:false
	// because they are not included in the GET response body
	generatedSchema.Attributes["post_install_script"] = schema.StringAttribute{
		Optional:            true,
		Computed:            false,
		Description:         generatedSchema.Attributes["post_install_script"].GetDescription(),
		MarkdownDescription: generatedSchema.Attributes["post_install_script"].GetMarkdownDescription(),
	}

	generatedOSAttribute := generatedSchema.Attributes["os"].(schema.SingleNestedAttribute)

	osAttributes := generatedOSAttribute.GetAttributes()

	ipxeScriptUrl := osAttributes["ipxe_script_url"].(schema.StringAttribute)
	ipxeScriptUrl.Optional = true
	ipxeScriptUrl.Computed = false

	kernelParams := osAttributes["kernel_params"].(schema.ListNestedAttribute)
	kernelParams.Optional = true
	kernelParams.Computed = false

	partitions := osAttributes["partitions"].(schema.ListNestedAttribute)
	partitions.Optional = true
	partitions.Computed = false

	generatedSchema.Attributes["os"] = schema.SingleNestedAttribute{
		Attributes: map[string]schema.Attribute{
			"ipxe_script_url": ipxeScriptUrl,
			"kernel_params":   kernelParams,
			"partitions":      partitions,
			"slug": schema.StringAttribute{
				Required:            true,
				Description:         "Identifier of the OS. Available operating systems can be obtained from [/v3/operatingsystem](https://docs.i3d.net/api/api_general#get-v3-operatingsystem). Use the `slug` field from the response.",
				MarkdownDescription: "Identifier of the OS. Available operating systems can be obtained from [/v3/operatingsystem](https://docs.i3d.net/api/api_general#get-v3-operatingsystem). Use the `slug` field from the response.",
			},
		},
		CustomType:          generatedOSAttribute.CustomType,
		Required:            generatedOSAttribute.Required,
		Description:         generatedOSAttribute.GetDescription(),
		MarkdownDescription: generatedOSAttribute.GetMarkdownDescription(),
	}

	// For certain OS(talos, windows) ssh_key is not needed
	generatedSchema.Attributes["ssh_key"] = schema.ListAttribute{
		ElementType:         types.StringType,
		Optional:            true,
		Description:         "A list of SSH keys. You can either supply SSH key UUIDs from stored objects in [/v3/sshKey](https://docs.i3d.net/api/api_general#get-v3-sshkey) or provide public keys directly. SSH keys are installed for the root user.",
		MarkdownDescription: "A list of SSH keys. You can either supply SSH key UUIDs from stored objects in [/v3/sshKey](https://docs.i3d.net/api/api_general#get-v3-sshkey) or provide public keys directly. SSH keys are installed for the root user.",
	}

	// Add extra info to docs
	generatedSchema.Attributes["instance_type"] = schema.StringAttribute{
		Required:            true,
		Description:         "Server instance type. Available instance types can be obtained from [/v3/flexMetal/location/{locationId}}/instanceTypes](https://docs.i3d.net/api/api_general#get-v3-flexmetal-location-locationid-instancetypes). Use the `name` field from the response.",
		MarkdownDescription: "Server instance type. Available instance types can be obtained from [/v3/flexMetal/location/{locationId}}/instanceTypes](https://docs.i3d.net/api/api_general#get-v3-flexmetal-location-locationid-instancetypes). Use the `name` field from the response.",
	}
	generatedSchema.Attributes["location"] = schema.StringAttribute{
		Required:            true,
		Description:         "Server location. Available locations can be obtained from [/v3/flexMetal/location](https://docs.i3d.net/api/api_general#get-v3-flexmetal-location). Use the `name` field from the response.",
		MarkdownDescription: "Server location. Available locations can be obtained from [/v3/flexMetal/location](https://docs.i3d.net/api/api_general#get-v3-flexmetal-location). Use the `name` field from the response.",
	}
	// Add timeouts to schema
	generatedSchema.Attributes["timeouts"] = timeouts.Attributes(ctx, timeouts.Opts{
		Create: true,
	})

	generatedSchema.Attributes["networks"] = networksSchema(generatedSchema.Attributes["networks"].(schema.ListNestedAttribute))

	// A server cannot leave or change its placement group (FM-5617): not computed, so removing it replaces the server.
	placementGroupDoc := "The `id` of an `i3dnet_flexmetal_placement_group` to create the server into. The group " +
		"decides the rack: spread over racks, or together in one rack. Leave it out to place the server on any rack. " +
		"Changing it replaces the server."
	generatedSchema.Attributes["placement_group_id"] = schema.StringAttribute{
		Optional:            true,
		Description:         placementGroupDoc,
		MarkdownDescription: placementGroupDoc,
	}

	modifiers.UpdateComputed(generatedSchema, []string{"tags", "overflow", "contract_id"}, false)

	modifiers.ApplyRequireReplace(generatedSchema, []string{"instance_type", "location", "post_install_script", "placement_group_id"})
	modifiers.ApplyUseStateForUnknown(generatedSchema, []string{"uuid", "status", "status_message", "ip_addresses", "released_at", "created_at", "delivered_at", "overflow", "rack", "placement_honored"})

	resp.Schema = generatedSchema
}

func (r *serverResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var data FlexmetalServerModel

	// Read Terraform plan data into the model
	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)

	if resp.Diagnostics.HasError() {
		return
	}
	var kernelParams []one_api.KernelParam
	for _, kernelParam := range data.Os.KernelParams.Elements() {
		kernelParam1 := kernelParam.(resource_flexmetal_server.KernelParamsValue)
		kernelParams = append(kernelParams, one_api.KernelParam{
			Key:   kernelParam1.Key.ValueString(),
			Value: kernelParam1.Value.ValueString(),
		})
	}
	var tags []string
	for _, tag := range data.Tags.Elements() {
		tags = append(tags, strings.ReplaceAll(tag.String(), "\"", ""))
	}

	var sskKeys []string
	for _, sshKey := range data.SshKey.Elements() {
		sskKeys = append(sskKeys, strings.ReplaceAll(sshKey.String(), "\"", ""))
	}

	var partitions []one_api.Partition
	for _, v := range data.Os.Partitions.Elements() {
		part := v.(resource_flexmetal_server.PartitionsValue)

		partitions = append(partitions, one_api.Partition{
			Target:     part.Target.ValueString(),
			Filesystem: part.Filesystem.ValueString(),
			Size:       part.Size.ValueInt64(),
		})
	}

	createServerReq := one_api.CreateServerReq{
		Name:         data.Name.ValueString(),
		Location:     data.Location.ValueString(),
		InstanceType: data.InstanceType.ValueString(),
		OS: one_api.OS{
			Slug:          data.Os.Slug.ValueString(),
			KernelParams:  kernelParams,
			Partitions:    partitions,
			IpxeScriptUrl: data.Os.IpxeScriptUrl.ValueString(),
		},
		Tags:              tags,
		SSHkey:            sskKeys,
		PostInstallScript: data.PostInstallScript.ValueString(),
		ContractID:        data.ContractId.ValueString(),
		Overflow:          data.Overflow.ValueBool(),
		Networks:          networksToRequest(ctx, data.Networks),
		PlacementGroupID:  data.PlacementGroupId.ValueStringPointer(),
	}

	createTimeout, diags := data.Timeouts.Create(ctx, 45*time.Minute)

	resp.Diagnostics.Append(diags...)

	if resp.Diagnostics.HasError() {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, createTimeout)
	defer cancel()

	startedAt := time.Now().Unix()

	serverResp, err := r.client.CreateServer(ctx, createServerReq)
	if err != nil {
		// The request may have registered a server without us learning its
		// UUID. Look it up instead of losing track of it.
		criteria := createdServerCriteria{
			Name:         createServerReq.Name,
			Location:     createServerReq.Location,
			InstanceType: createServerReq.InstanceType,
			NotBefore:    startedAt - createRecoveryClockSkew,
			// A server in another placement group would break the requested placement.
			PlacementGroupID: data.PlacementGroupId.ValueString(),
		}

		if !createRecoveryPossible(err, ctx.Err()) {
			detail := fmt.Sprintf("Unexpected error: %v for server name: %s location: %s instance type: %s", err,
				data.Name.ValueString(),
				data.Location.ValueString(),
				data.InstanceType.ValueString(),
			)
			// The request produced no response, so a server may exist; we just
			// have no context left to go looking with.
			if errors.Is(err, one_api.ErrRequestNotCompleted) {
				detail += "\n\n" + createRecoveryUnavailableHint(ctx.Err())
			}

			resp.Diagnostics.AddError("Error creating server", detail)

			return
		}

		tflog.Warn(ctx, "create server request did not complete, looking for the server it may have registered",
			map[string]interface{}{"name": criteria.Name, "error": err.Error()})

		recovered, candidates, recoveryErr := recoverCreatedServer(ctx, r.client.ListServers, criteria,
			createRecoveryTimeout, createRecoveryInterval)
		if recoveryErr != nil {
			resp.Diagnostics.AddError(
				"Error creating server",
				createRecoveryError(err, recoveryErr, criteria, candidates),
			)
			return
		}

		resp.Diagnostics.AddWarning(createRecoveryWarning(recovered, candidates))
		serverResp = &one_api.ServerResponse{Server: recovered}
	}
	if serverResp.ErrorResponse != nil {
		AddErrorResponseToDiags("Error creating server", serverResp.ErrorResponse, &resp.Diagnostics)
		return
	}

	// The create response has no addresses yet. Keep the planned networks, so the delivered server is mapped against
	// what was configured rather than against that early, partial answer.
	plannedNetworks := data.Networks
	serverRespToPlan(ctx, serverResp.Server, &data)
	data.Networks = networksRespToPlan(ctx, serverResp.Server.Networks, plannedNetworks)

	// Add resource to TF state earlier to prevent dangling servers
	// Example: timeout reached, but server is delivered later on
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	serverID := data.Uuid.ValueString()
	statusMessage := data.StatusMessage.ValueString()
	lastStatus := data.Status.ValueString()

	err = r.waitForStatus(ctx, serverID, []string{"delivered", "failed"}, createTimeout, newDeliveryPoll(), func(s *one_api.Server) {
		statusMessage = s.StatusMessage
		lastStatus = s.Status
	})
	if err != nil {
		resp.Diagnostics.AddError(
			"Error waiting for server to be ready",
			fmt.Sprintf("Error: %v\nLast status: %s\nServer id: %s", err, lastStatus, serverID),
		)
		return
	}

	if lastStatus == "failed" {
		resp.Diagnostics.AddError(
			"Server creation failed",
			fmt.Sprintf("Status message: %s\nServer id: %s", statusMessage, serverID),
		)
		return
	}

	// server is delivered, get its details to save them to state
	getServerResp, err := r.client.GetServer(ctx, serverID)
	if err != nil {
		resp.Diagnostics.AddError("Error getting server", "Unexpected error: "+err.Error())
		return
	}
	if getServerResp.ErrorResponse != nil {
		AddErrorResponseToDiags("Error getting server", getServerResp.ErrorResponse, &resp.Diagnostics)
		return
	}

	// A server with only layer 2 networks (every ip_allocations = []) has no addresses by design.
	if len(getServerResp.Server.IpAddresses) == 0 && expectsAddresses(plannedNetworks) {
		resp.Diagnostics.AddError(
			"Server creation failed",
			fmt.Sprintf("Server has no ipAddresses attached.\nServer id: %s", getServerResp.Server.Uuid),
		)
		return
	}

	serverRespToPlan(ctx, getServerResp.Server, &data)
	// Create keeps what the config set verbatim, so the state matches the plan.
	data.Networks = networksRespToPlan(ctx, getServerResp.Server.Networks, plannedNetworks)

	// Save data into Terraform state
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func serverRespToPlan(ctx context.Context, server *one_api.Server, data *FlexmetalServerModel) {
	data.Uuid = types.StringValue(server.Uuid)

	// name, location, instance_type and os are Required, so on create/update
	// data already holds the config value and must keep it verbatim - the API
	// normalizes case and whitespace, and a normalized value in state would
	// trip Terraform's "inconsistent result after apply" check. They are only
	// unset on import, which is where the response has to supply them.
	fillIfUnset(&data.Name, server.Name)
	fillIfUnset(&data.Location, server.Location.Name)
	fillIfUnset(&data.InstanceType, server.InstanceType.Name)
	data.Os = osRespToPlan(ctx, server, data.Os)

	data.CreatedAt = types.Int64Value(server.CreatedAt)
	data.ReleasedAt = types.Int64Value(server.ReleasedAt)
	data.DeliveredAt = types.Int64Value(server.DeliveredAt)
	data.Status = types.StringValue(server.Status)
	data.StatusMessage = types.StringValue(server.StatusMessage)

	if server.ContractID != "" {
		data.ContractId = types.StringValue(server.ContractID)
	}

	// The configured group is kept verbatim, like name; the response supplies it on import.
	if data.PlacementGroupId.IsNull() || data.PlacementGroupId.IsUnknown() {
		data.PlacementGroupId = types.StringPointerValue(server.PlacementGroupID)
	}
	data.Rack = types.StringPointerValue(server.Rack)
	data.PlacementHonored = types.BoolPointerValue(server.PlacementHonored)

	data.IpAddresses = basetypes.NewListValueMust(
		resource_flexmetal_server.IpAddressesValue{}.Type(context.Background()),
		[]attr.Value{},
	)
	if len(server.IpAddresses) > 0 {
		var values []attr.Value
		for _, ip := range server.IpAddresses {
			ipAddressValue := resource_flexmetal_server.NewIpAddressesValueMust(
				map[string]attr.Type{
					"ip_address": basetypes.StringType{},
				},
				map[string]attr.Value{
					"ip_address": basetypes.NewStringValue(ip.IpAddress),
				})
			values = append(values, ipAddressValue)
		}
		data.IpAddresses = basetypes.NewListValueMust(
			resource_flexmetal_server.IpAddressesValue{}.Type(context.Background()),
			values,
		)
	}

	data.Networks = networksRefresh(ctx, server.Networks, data.Networks)

	if len(server.Tags) > 0 {
		var values []attr.Value
		for _, tag := range server.Tags {
			values = append(values, types.StringValue(tag))
		}
		data.Tags = basetypes.NewListValueMust(types.StringType, values)
	}
}

// fillIfUnset sets target from the API response only when state has no value
// for it, so a config-supplied value is never overwritten.
func fillIfUnset(target *types.String, value string) {
	if target.IsNull() || target.IsUnknown() {
		*target = types.StringValue(value)
	}
}

// osRespToPlan fills os.slug from the response when prior has none, and always
// carries the remaining os attributes over from prior, since the GET response
// omits them. On import prior is the null OsValue, so slug comes from the
// response and the rest stay null.
func osRespToPlan(ctx context.Context, server *one_api.Server, prior resource_flexmetal_server.OsValue) resource_flexmetal_server.OsValue {
	slug := prior.Slug
	fillIfUnset(&slug, server.Os.Slug)

	// A null/unknown OsValue holds zero-value lists with no element type,
	// which NewOsValue would reject.
	kernelParams := prior.KernelParams
	if kernelParams.ElementType(ctx) == nil {
		kernelParams = basetypes.NewListNull(resource_flexmetal_server.KernelParamsValue{}.Type(ctx))
	}
	partitions := prior.Partitions
	if partitions.ElementType(ctx) == nil {
		partitions = basetypes.NewListNull(resource_flexmetal_server.PartitionsValue{}.Type(ctx))
	}

	return resource_flexmetal_server.NewOsValueMust(
		resource_flexmetal_server.OsValue{}.AttributeTypes(ctx),
		map[string]attr.Value{
			"slug":            slug,
			"ipxe_script_url": prior.IpxeScriptUrl,
			"kernel_params":   kernelParams,
			"partitions":      partitions,
		},
	)
}

func (r *serverResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var data FlexmetalServerModel

	// Read Terraform prior state data into the model
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)

	if resp.Diagnostics.HasError() {
		return
	}

	serverResp, err := getServerWithRetry(ctx, r.client.GetServer, data.Uuid.ValueString(),
		readRetryAttempts, readRetryDelay)
	if err != nil {
		resp.Diagnostics.AddError(
			"Error reading server",
			"Could not read server by id "+data.Uuid.ValueString()+": "+err.Error(),
		)
		return
	}

	if serverResp.ErrorResponse != nil {
		AddErrorResponseToDiags("Error reading server", serverResp.ErrorResponse, &resp.Diagnostics)
		return
	}

	serverRespToPlan(ctx, serverResp.Server, &data)

	// Save updated data into Terraform state
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *serverResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {

	var plan, state FlexmetalServerModel

	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)

	if resp.Diagnostics.HasError() {
		return
	}

	if !r.osDeepEqual(plan.Os, state.Os) || !plan.SshKey.Equal(state.SshKey) || !plan.Name.Equal(state.Name) {
		tflog.Debug(ctx, "OS changed, reinstalling OS", map[string]interface{}{"os": plan.Os})
		var kernelParams []one_api.KernelParam
		for _, kernelParam := range plan.Os.KernelParams.Elements() {
			kernelParam1 := kernelParam.(resource_flexmetal_server.KernelParamsValue)
			kernelParams = append(kernelParams, one_api.KernelParam{
				Key:   kernelParam1.Key.ValueString(),
				Value: kernelParam1.Value.ValueString(),
			})
		}

		var sskKeys []string
		for _, sshKey := range plan.SshKey.Elements() {
			sskKeys = append(sskKeys, strings.ReplaceAll(sshKey.String(), "\"", ""))
		}

		var partitions []one_api.Partition
		for _, v := range plan.Os.Partitions.Elements() {
			part := v.(resource_flexmetal_server.PartitionsValue)

			partitions = append(partitions, one_api.Partition{
				Target:     part.Target.ValueString(),
				Filesystem: part.Filesystem.ValueString(),
				Size:       part.Size.ValueInt64(),
			})
		}
		patchReq := one_api.PatchServerReq{
			Name: plan.Name.ValueString(),
			Os: one_api.OS{
				Slug:          plan.Os.Slug.ValueString(),
				KernelParams:  kernelParams,
				Partitions:    partitions,
				IpxeScriptUrl: plan.Os.IpxeScriptUrl.ValueString(),
			},
			SSHKey:            sskKeys,
			PostInstallScript: plan.PostInstallScript.ValueString(),
		}
		response, err := r.client.ReinstallOs(ctx, plan.Uuid.ValueString(), patchReq)

		if err != nil {
			resp.Diagnostics.AddError(
				"Error updating server OS",
				fmt.Sprintf("Unexpected error: %v", err),
			)
			return
		}

		if response.ErrorResponse != nil {
			tflog.Debug(ctx, "Error updating server OS", map[string]interface{}{"err": response.ErrorResponse})
			AddErrorResponseToDiags("Error updating server OS", response.ErrorResponse, &resp.Diagnostics)
			return
		}

		var operationState string
		tflog.Debug(ctx, fmt.Sprintf("Updating server OS %v", response.Server))
		err = r.waitForOperationFinish(ctx, response.Server.Uuid, []string{"finished", "failed"}, 20*time.Minute, newDeliveryPoll(), func(c *one_api.Command) {
			tflog.Debug(ctx, "I am here waiting for OS reinstall operation to finish", map[string]interface{}{"id": response.Server.Uuid, "state": c.State})
			operationState = c.State
		})

		if operationState == "failed" {
			resp.Diagnostics.AddError(
				"Operating System reinstall failed",
				fmt.Sprintf("Status: %s", operationState),
			)
			return
		}

		if err != nil {
			resp.Diagnostics.AddError(
				"Error waiting for OS reinstall operation to finish",
				fmt.Sprintf("Unexpected error: %v", err),
			)
			return
		}
	}

	var planTags []string
	for _, v := range plan.Tags.Elements() {
		planTags = append(planTags, v.(types.String).ValueString())
	}

	var stateTags []string
	for _, v := range state.Tags.Elements() {
		stateTags = append(stateTags, v.(types.String).ValueString())
	}

	var newTags []string
	for _, v := range planTags {
		if !slices.Contains(stateTags, v) {
			newTags = append(newTags, v)
		}
	}

	var removedTags []string
	for _, v := range stateTags {
		if !slices.Contains(planTags, v) {
			removedTags = append(removedTags, v)
		}
	}

	for _, tag := range newTags {
		serverResp, err := r.client.AddTagToServer(ctx, plan.Uuid.ValueString(), tag)
		if err != nil {
			resp.Diagnostics.AddError(
				"Error adding tag to server",
				"Unexpected error: "+err.Error(),
			)
			return
		}
		if serverResp.ErrorResponse != nil {
			AddErrorResponseToDiags("Error adding tag to server", serverResp.ErrorResponse, &resp.Diagnostics)
			return
		}
	}

	for _, tag := range removedTags {
		serverResp, err := r.client.DeleteTagFromServer(ctx, plan.Uuid.ValueString(), tag)
		if err != nil {
			resp.Diagnostics.AddError(
				"Error deleting tag from server",
				"Could not delete tag from server, unexpected error: "+err.Error(),
			)
			return
		}
		if serverResp.ErrorResponse != nil {
			AddErrorResponseToDiags("Error deleting tag from server", serverResp.ErrorResponse, &resp.Diagnostics)
			return
		}
	}

	s, err := r.client.GetServer(ctx, plan.Uuid.ValueString())
	if err != nil {
		resp.Diagnostics.AddError(
			"Error getting server",
			"Could not get server, unexpected error: "+err.Error(),
		)
		return
	}

	if s.ErrorResponse != nil {
		AddErrorResponseToDiags("Error reading server", s.ErrorResponse, &resp.Diagnostics)
		return
	}

	serverRespToPlan(ctx, s.Server, &plan)

	// Save updated plan into Terraform state
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *serverResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var data FlexmetalServerModel

	// Read Terraform prior state data into the model
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// In the case that the server failed delivery earlier, and has a failed status in the state file,
	// we can already return, because you cannot release a failed server - its status will just remain the same.
	if data.Status.ValueString() == "failed" {
		return
	}

	serverResp, err := r.client.DeleteServer(ctx, data.Uuid.ValueString())
	if err != nil {
		resp.Diagnostics.AddError(
			"Error deleting server",
			"Could not delete server by id: "+err.Error(),
		)
		return
	}

	if serverResp.ErrorResponse != nil {
		AddErrorResponseToDiags("Error deleting server", serverResp.ErrorResponse, &resp.Diagnostics)
		return
	}

	lastStatus := data.Status.ValueString()
	err = r.waitForStatus(ctx, data.Uuid.ValueString(), []string{"released"}, waitForReleasedTimeout, newFixedPoll(releasePollInterval), func(s *one_api.Server) {
		lastStatus = s.Status
	})
	if err != nil {
		resp.Diagnostics.AddError("Server deletion failed", fmt.Sprintf("Last status: %q", lastStatus))
		return
	}
}

// waitForStatus polls GET server until the status reaches desiredStatuses or
// the timeout is hit, waiting schedule.next() between polls
// it returns an error and last known status
func (r *serverResource) waitForStatus(ctx context.Context, serverID string, desiredStatuses []string, timeout time.Duration, schedule *pollSchedule, onServerResponse func(s *one_api.Server)) (err error) {
	deadline := time.After(timeout)
	timer := time.NewTimer(schedule.next())
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline:
			return fmt.Errorf("timeout reached while waiting for server status")
		case <-timer.C:
			// Rescheduled before the poll, since the error paths below
			// continue and would otherwise leave the timer drained.
			timer.Reset(schedule.next())

			serverResponse, err := r.client.GetServer(ctx, serverID)
			if err != nil {
				tflog.Error(ctx, "error getting server by id", map[string]interface{}{"id": serverID})
				continue
			}

			if serverResponse.ErrorResponse != nil {
				tflog.Error(ctx, "error response on get server", map[string]interface{}{"errorMsg": serverResponse.ErrorResponse.ErrorMessage})
				continue
			}

			if serverResponse.Server != nil && onServerResponse != nil {
				onServerResponse(serverResponse.Server)
			}

			if slices.Contains(desiredStatuses, serverResponse.Server.Status) {
				tflog.Info(ctx, fmt.Sprintf("server reached desired status: %s", serverResponse.Server.Status))
				return nil
			}
		}
	}
}

// waitForOperationFinish polls GET server until the operation reaches
// desiredStatuses or the timeout is hit, waiting schedule.next() between polls
// it returns an error and last known status
func (r *serverResource) waitForOperationFinish(ctx context.Context, serverID string, desiredStatuses []string, timeout time.Duration, schedule *pollSchedule, onServerResponse func(s *one_api.Command)) (err error) {
	deadline := time.After(timeout)
	timer := time.NewTimer(schedule.next())
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline:
			return fmt.Errorf("timeout reached while waiting for operation status")
		case <-timer.C:
			// Rescheduled before the poll, since the error paths below
			// continue and would otherwise leave the timer drained.
			timer.Reset(schedule.next())

			operationStatus, err := r.client.GetOperationStatus(ctx, serverID)
			if err != nil {
				tflog.Error(ctx, "error getting operation state", map[string]interface{}{"err": err})
				continue
			}

			if operationStatus.ErrorResponse != nil {
				tflog.Error(ctx, "error response on get server", map[string]interface{}{"errorMsg": operationStatus.ErrorResponse.ErrorMessage})
				continue
			}

			if operationStatus.Command != nil && onServerResponse != nil {
				onServerResponse(operationStatus.Command)
			}

			if slices.Contains(desiredStatuses, operationStatus.Command.State) {
				tflog.Info(ctx, fmt.Sprintf("server reached desired status: %s", operationStatus.Command.State))
				return nil
			}
		}
	}
}

func (r *serverResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if err := errServerManagedByProduct(ctx, r.client.GetServer, req.ID); err != nil {
		resp.Diagnostics.AddError("Server cannot be imported", err.Error())
		return
	}

	resource.ImportStatePassthroughID(ctx, path.Root("uuid"), req, resp)
}

func (r *serverResource) osDeepEqual(a, b resource_flexmetal_server.OsValue) bool {
	if a.Slug != b.Slug {
		return false
	}
	if a.IpxeScriptUrl != b.IpxeScriptUrl {
		return false
	}
	if len(a.KernelParams.Elements()) != len(b.KernelParams.Elements()) {
		return false
	}
	for i := range a.KernelParams.Elements() {
		if a.KernelParams.Elements()[i] != b.KernelParams.Elements()[i] {
			return false
		}
	}
	if len(a.Partitions.Elements()) != len(b.Partitions.Elements()) {
		return false
	}
	for i := range a.Partitions.Elements() {
		if a.Partitions.Elements()[i] != b.Partitions.Elements()[i] {
			return false
		}
	}
	return true
}
