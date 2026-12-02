package provider

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"terraform-provider-i3dnet/internal/flexkube_api"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/tfversion"
)

const flexkubeAddr = "i3dnet_flexkube_cluster.test"

// flexkubeConfig renders a cluster with a control plane and one worker pool.
// extra goes inside the resource block; workers is the worker pool body.
func flexkubeConfig(f *fakeFlexkube, extra, workers string) string {
	if workers == "" {
		workers = `role = "worker"
      instance_type = "bm7.std.8"
      min = 1
      max = 3`
	}
	return f.providerConfig() + fmt.Sprintf(`
resource "i3dnet_flexkube_cluster" "test" {
  name     = "demo"
  location = "EU: Rotterdam"
  node_pools = {
    cp = {
      role          = "control-plane"
      instance_type = "bm7.std.8"
      replicas      = 1
      min           = 1
      max           = 1
    }
    workers = {
      %s
    }
  }
  %s
}
`, workers, extra)
}

func TestFlexkubeClusterLifecycle(t *testing.T) {
	f := newFakeFlexkube(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: flexkubeConfig(f, `min_talos_version = "v1.10.3"`, ""),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(flexkubeAddr, "state", "active"),
					resource.TestCheckResourceAttr(flexkubeAddr, "talos_version", "v1.10.3"),
					resource.TestCheckResourceAttr(flexkubeAddr, "node_pools.workers.replicas", "1"),
					resource.TestCheckResourceAttr(flexkubeAddr, "upgrade_policy", "automatic"),
					resource.TestCheckResourceAttr(flexkubeAddr, "scaling_policy", "manual"),
					resource.TestCheckResourceAttr(flexkubeAddr, "track", "patch"),
				),
			},
			{
				// A scheduled upgrade moves the pin past the floor: no diff.
				PreConfig: func() {
					f.mutate(f.onlyID(), func(c *flexkube_api.Cluster) {
						v := "v1.10.5"
						c.TalosVersion = &v
					})
				},
				Config: flexkubeConfig(f, `min_talos_version = "v1.10.3"`, ""),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				Check: resource.TestCheckResourceAttr(flexkubeAddr, "talos_version", "v1.10.5"),
			},
			{
				ResourceName:            flexkubeAddr,
				ImportState:             true,
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"min_talos_version", "timeouts"},
				Config:                  flexkubeConfig(f, `min_talos_version = "v1.10.3"`, ""),
			},
		},
	})

	if got := f.apiKeys[0]; got != "test-key" {
		t.Errorf("PRIVATE-TOKEN = %q, want test-key", got)
	}
}

func TestFlexkubeClusterFloorUpgrade(t *testing.T) {
	f := newFakeFlexkube(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: flexkubeConfig(f, `min_talos_version = "v1.10.3"`, "")},
			{
				// Under automatic, naming a version is refused at plan time.
				Config:      flexkubeConfig(f, `min_talos_version = "v1.11.0"`, ""),
				ExpectError: regexp.MustCompile(`Choosing a version needs upgrade_policy = "manual"`),
			},
			{
				// Both floors at once is refused.
				Config: flexkubeConfig(f, `
  upgrade_policy         = "manual"
  min_talos_version      = "v1.11.0"
  min_kubernetes_version = "1.34.0"`, ""),
				ExpectError: regexp.MustCompile(`One upgrade at a time`),
			},
			{
				// Manual plus a raised floor: policy PATCH first, then the upgrade.
				Config: flexkubeConfig(f, `
  upgrade_policy    = "manual"
  min_talos_version = "v1.11.0"`, ""),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(flexkubeAddr, plancheck.ResourceActionUpdate)},
				},
				Check: resource.TestCheckResourceAttr(flexkubeAddr, "talos_version", "v1.11.0"),
			},
			{
				// Lowering the floor below the pin plans nothing on the API.
				Config: flexkubeConfig(f, `
  upgrade_policy    = "manual"
  min_talos_version = "1.10.0"`, ""),
				Check: resource.TestCheckResourceAttr(flexkubeAddr, "talos_version", "v1.11.0"),
			},
		},
	})

	if len(f.upgrades) != 1 || f.upgrades[0].Component != flexkube_api.Talos || f.upgrades[0].Version.MustGet() != "v1.11.0" {
		t.Errorf("upgrades = %+v, want one talos v1.11.0", f.upgrades)
	}
}

func TestFlexkubeClusterAutoscaled(t *testing.T) {
	f := newFakeFlexkube(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: flexkubeConfig(f, `scaling_policy = "autoscaled"`, `role = "worker"
      instance_type = "bm7.std.8"
      replicas = 2
      min = 1
      max = 3`),
				ExpectError: regexp.MustCompile(`replicas must be omitted under autoscaled`),
			},
			{
				Config: flexkubeConfig(f, `scaling_policy = "autoscaled"`, ""),
				Check:  resource.TestCheckResourceAttr(flexkubeAddr, "node_pools.workers.replicas", "1"),
			},
			{
				// The autoscaler scales up: state follows, no diff.
				PreConfig: func() {
					f.mutate(f.onlyID(), func(c *flexkube_api.Cluster) { c.NodePools[1].Replicas = 3 })
				},
				Config: flexkubeConfig(f, `scaling_policy = "autoscaled"`, ""),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				Check: resource.TestCheckResourceAttr(flexkubeAddr, "node_pools.workers.replicas", "3"),
			},
			{
				// Raising max sends max only, never replicas, and survives a
				// concurrent writer moving the ETag.
				PreConfig: func() { f.failNextPatches = 1 },
				Config: flexkubeConfig(f, `scaling_policy = "autoscaled"`, `role = "worker"
      instance_type = "bm7.std.8"
      min = 1
      max = 5`),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(flexkubeAddr, "node_pools.workers.max", "5"),
					resource.TestCheckResourceAttr(flexkubeAddr, "node_pools.workers.replicas", "3"),
				),
			},
		},
	})

	last := f.patches[len(f.patches)-1]
	pools := last["nodePools"].([]any)
	if len(pools) != 1 {
		t.Fatalf("patched pools = %v, want one", pools)
	}
	if _, sent := pools[0].(map[string]any)["replicas"]; sent {
		t.Errorf("patch sent replicas under autoscaled: %v", last)
	}
}

func TestFlexkubeClusterNeedsRunningWorker(t *testing.T) {
	f := newFakeFlexkube(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: flexkubeConfig(f, "", `role = "worker"
      instance_type = "bm7.std.8"
      min = 0
      max = 1`),
				ExpectError: regexp.MustCompile(`No worker pool with replicas`),
			},
		},
	})
	if f.creates != 0 {
		t.Fatalf("plan error must stop the create, got %d creates", f.creates)
	}
}

// TestFlexkubeClusterCreateRules checks the API's create rules are refused at
// plan time, before any request.
func TestFlexkubeClusterCreateRules(t *testing.T) {
	f := newFakeFlexkube(t)
	cp := func(counts string) string {
		return strings.Replace(flexkubeConfig(f, "", ""), `replicas      = 1
      min           = 1
      max           = 1`, counts, 1)
	}
	bad := []struct {
		config string
		err    string
	}{
		{cp("min = 2\n max = 2"), `Control-plane size must be odd`},
		{cp("min = 1\n max = 3"), `Control-plane pool has a fixed size`},
		{cp("replicas = 3\n min = 1\n max = 1"), `Control-plane replicas must equal min`},
		{strings.Replace(flexkubeConfig(f, "", ""), `name     = "demo"`, `name     = "Demo_1"`, 1), `must be a DNS label`},
		{flexkubeConfig(f, "", `role = "worker"
      instance_type = "bm7.std.8"
      min = 1
      max = 3
      contract_id = "c-lower"`), `must be a FlexMetal contract id`},
		{flexkubeConfig(f, `public_ports = [{ port = 7000, end_port = 6999, protocol = "UDP" }]`, ""), `end_port \(6999\) is below port`},
		{flexkubeConfig(f, `public_ports = [{ port = 7000, end_port = 8024, protocol = "UDP" }]`, ""), `Port range too wide`},
		{flexkubeConfig(f, `public_ports = [
    { port = 7000, end_port = 7100, protocol = "UDP" },
    { port = 7050, protocol = "UDP" },
  ]`, ""), `Overlapping public ports`},
	}
	steps := make([]resource.TestStep, 0, len(bad)+1)
	for _, b := range bad {
		steps = append(steps, resource.TestStep{Config: b.config, PlanOnly: true, ExpectError: regexp.MustCompile(b.err)})
	}
	// The same port on TCP and UDP is not an overlap.
	steps = append(steps, resource.TestStep{Config: flexkubeConfig(f, `public_ports = [
    { port = 7000, protocol = "UDP" },
    { port = 7000, protocol = "TCP" },
  ]`, "")})

	resource.UnitTest(t, resource.TestCase{ProtoV6ProviderFactories: testAccProtoV6ProviderFactories, Steps: steps})
	if f.creates != 1 {
		t.Fatalf("only the last step may create, got %d creates", f.creates)
	}
}

func TestFlexkubeClusterImmutable(t *testing.T) {
	f := newFakeFlexkube(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: flexkubeConfig(f, "", "")},
			{
				Config: flexkubeConfig(f, "", `role = "worker"
      instance_type = "bm9.std.16"
      min = 1
      max = 3`),
				ExpectError: regexp.MustCompile(`Node pool instance_type cannot change`),
			},
			{
				Config: flexkubeConfig(f, "", `role = "worker"
      instance_type = "bm7.std.8"
      min = 1
      max = 2`),
				ExpectError: regexp.MustCompile(`max cannot be lowered`),
			},
			{
				Config:      regexp.MustCompile(`location = "EU: Rotterdam"`).ReplaceAllString(flexkubeConfig(f, "", ""), `location = "EU: Frankfurt"`),
				ExpectError: regexp.MustCompile(`Cluster location cannot change`),
			},
			{
				// Manual scale-up with a raised min: replicas follows min.
				Config: flexkubeConfig(f, "", `role = "worker"
      instance_type = "bm7.std.8"
      min = 2
      max = 3`),
				Check: resource.TestCheckResourceAttr(flexkubeAddr, "node_pools.workers.replicas", "2"),
			},
		},
	})
}

func TestFlexkubeClusterMaintenanceWindowAndPorts(t *testing.T) {
	f := newFakeFlexkube(t)
	window := `
  maintenance_window = {
    days             = ["sat", "sun"]
    start            = "02:00"
    duration_minutes = 240
    timezone         = "Europe/Amsterdam"
  }
  public_ports = [
    { port = 7777, end_port = 7800, protocol = "UDP" },
    { port = 443, protocol = "TCP" },
  ]`

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: flexkubeConfig(f, window, ""),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(flexkubeAddr, "maintenance_window.start", "02:00"),
					resource.TestCheckResourceAttr(flexkubeAddr, "public_ports.#", "2"),
				),
			},
			{
				// Removing both clears them on the server.
				Config: flexkubeConfig(f, "", ""),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckNoResourceAttr(flexkubeAddr, "maintenance_window"),
					resource.TestCheckNoResourceAttr(flexkubeAddr, "public_ports"),
				),
			},
		},
	})

	last := f.patches[len(f.patches)-1]
	if v, ok := last["maintenanceWindow"]; !ok || v != nil {
		t.Errorf("maintenanceWindow in patch = %v (present %t), want null", v, ok)
	}
	if v, ok := last["publicPorts"].([]any); !ok || len(v) != 0 {
		t.Errorf("publicPorts in patch = %v, want []", last["publicPorts"])
	}
}

func TestFlexkubeClusterStatus(t *testing.T) {
	f := newFakeFlexkube(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: flexkubeConfig(f, "", "") + `
data "i3dnet_flexkube_cluster_status" "s" {
  cluster_id = i3dnet_flexkube_cluster.test.id
}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("data.i3dnet_flexkube_cluster_status.s", "phase", "running"),
					resource.TestCheckResourceAttr("data.i3dnet_flexkube_cluster_status.s", "talos.target_version", "v1.10.5"),
					resource.TestCheckResourceAttr("data.i3dnet_flexkube_cluster_status.s", "talos.held_reason", "outside-window"),
					resource.TestCheckNoResourceAttr("data.i3dnet_flexkube_cluster_status.s", "kubernetes.target_version"),
					resource.TestCheckResourceAttr("data.i3dnet_flexkube_cluster_status.s", "load_balancer.state", "reserved"),
					resource.TestCheckResourceAttr("data.i3dnet_flexkube_cluster_status.s", "load_balancer.addresses.0.address", "192.0.2.10"),
					resource.TestCheckResourceAttr("data.i3dnet_flexkube_cluster_status.s", "load_balancer.addresses.0.in_use", "true"),
					resource.TestCheckResourceAttr("data.i3dnet_flexkube_cluster_status.s", "load_balancer.addresses.1.in_use", "false"),
					resource.TestCheckResourceAttr("data.i3dnet_flexkube_cluster_status.s", "load_balancer.observed_at", "2026-12-02T12:00:00Z"),
				),
			},
		},
	})
}

func TestFlexkubeKubeconfig(t *testing.T) {
	f := newFakeFlexkube(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		// Ephemeral resources exist from Terraform 1.10 on; CI also runs 1.0.
		TerraformVersionChecks: []tfversion.TerraformVersionCheck{tfversion.SkipBelow(tfversion.Version1_10_0)},
		Steps: []resource.TestStep{
			{
				Config: flexkubeConfig(f, "", "") + `
ephemeral "i3dnet_flexkube_kubeconfig" "k" {
  cluster_id = i3dnet_flexkube_cluster.test.id
  readonly   = true
}
`,
			},
		},
	})

	var sawReadonly bool
	for _, p := range f.paths {
		if strings.HasSuffix(p, "/kubeconfig/readonly") {
			sawReadonly = true
		}
	}
	if !sawReadonly {
		t.Errorf("no request to the read-only kubeconfig; requests: %v", f.paths)
	}
}

func TestFlexkubeClusterCreateLostResponse(t *testing.T) {
	f := newFakeFlexkube(t)
	f.dropNextCreateResponse = true

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: flexkubeConfig(f, "", ""),
				Check:  resource.TestCheckResourceAttr(flexkubeAddr, "state", "active"),
			},
		},
	})

	if f.creates != 2 || len(f.clusters) != 1 {
		t.Errorf("creates = %d, clusters = %d; want a retry under the same key that made one cluster", f.creates, len(f.clusters))
	}
}

func TestFlexkubeClusterProvisioningFailed(t *testing.T) {
	f := newFakeFlexkube(t)
	f.provisioningFails = true

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config:      flexkubeConfig(f, "", ""),
				ExpectError: regexp.MustCompile(`(?s)Provisioning failed.*E040460`),
			},
			{
				// The failed cluster stayed in state, tainted: the next apply
				// replaces it instead of orphaning its servers.
				PreConfig: func() { f.provisioningFails = false },
				Config:    flexkubeConfig(f, "", ""),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(flexkubeAddr, plancheck.ResourceActionDestroyBeforeCreate)},
				},
			},
		},
	})
}

func TestFlexkubeClusterDeletionFailedIsRetried(t *testing.T) {
	f := newFakeFlexkube(t)
	api, err := flexkube_api.NewAPI("test-key", f.srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	r := &flexkubeClusterResource{client: api, poll: func() *pollSchedule { return newFixedPoll(time.Millisecond) }}
	ctx := context.Background()

	created, err := flexkube_api.Do[flexkube_api.Cluster](api.CreateCluster(ctx, nil, flexkube_api.CreateClusterRequest{Name: "x", Location: "EU: Rotterdam"}))
	if err != nil {
		t.Fatal(err)
	}
	id := created.Body.Id

	f.deletionFails = true
	if _, err := r.requestDeletion(ctx, id); err != nil {
		t.Fatalf("requestDeletion: %v", err)
	}
	if err := r.waitForDeletion(ctx, id); err == nil || !strings.Contains(err.Error(), "E040470") {
		t.Fatalf("waitForDeletion = %v, want the E040470 problem", err)
	}

	// The next destroy re-arms the failed teardown with a second DELETE.
	f.deletionFails = false
	if _, err := r.requestDeletion(ctx, id); err != nil {
		t.Fatalf("requestDeletion: %v", err)
	}
	if err := r.waitForDeletion(ctx, id); err != nil {
		t.Fatalf("waitForDeletion: %v", err)
	}
	if f.deleteCalls != 2 {
		t.Errorf("DELETE calls = %d, want 2", f.deleteCalls)
	}
}
