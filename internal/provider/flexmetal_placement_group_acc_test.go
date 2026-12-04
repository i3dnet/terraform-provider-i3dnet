package provider

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// TestAccFlexmetalPlacementGroup manages placement groups without servers on the real API (FM-5617): limits change in
// place, a cluster group defaults to strict, and the data source and import read a group back.
func TestAccFlexmetalPlacementGroup(t *testing.T) {
	t.Parallel()

	if os.Getenv("TF_MAIN") != "true" {
		t.Skip("To run this test, set TF_MAIN=true env var")
	}
	const spread, cluster = "i3dnet_flexmetal_placement_group.spread", "i3dnet_flexmetal_placement_group.cluster"

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             checkPlacementGroupsDeleted(t),
		Steps: []resource.TestStep{
			{
				Config: providerConfig(t, resourceNsFlexmetal) + `
resource "i3dnet_flexmetal_placement_group" "spread" {
  name      = "terraformAccSpread"
  strategy  = "spread"
  min_racks = 3
}

resource "i3dnet_flexmetal_placement_group" "cluster" {
  name     = "terraformAccCluster"
  strategy = "cluster"
}

data "i3dnet_flexmetal_placement_group" "spread" {
  id = i3dnet_flexmetal_placement_group.spread.id
}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrSet(spread, "id"),
					resource.TestCheckResourceAttr(spread, "min_racks", "3"),
					resource.TestCheckNoResourceAttr(spread, "strict"),
					resource.TestCheckResourceAttr(spread, "members.#", "0"),
					resource.TestCheckResourceAttr(cluster, "strict", "true"),
					resource.TestCheckNoResourceAttr(cluster, "min_racks"),
					resource.TestCheckResourceAttr("data.i3dnet_flexmetal_placement_group.spread", "name",
						"terraformAccSpread"),
					resource.TestCheckResourceAttr("data.i3dnet_flexmetal_placement_group.spread", "min_racks", "3"),
				),
			},
			{
				Config: providerConfig(t, resourceNsFlexmetal) + `
resource "i3dnet_flexmetal_placement_group" "spread" {
  name     = "terraformAccSpreadRenamed"
  strategy = "spread"
}

resource "i3dnet_flexmetal_placement_group" "cluster" {
  name     = "terraformAccCluster"
  strategy = "cluster"
  strict   = false
}
`,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(spread, plancheck.ResourceActionUpdate),
						plancheck.ExpectResourceAction(cluster, plancheck.ResourceActionUpdate),
					},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(spread, "name", "terraformAccSpreadRenamed"),
					resource.TestCheckNoResourceAttr(spread, "min_racks"),
					resource.TestCheckResourceAttr(cluster, "strict", "false"),
				),
			},
			{
				ResourceName:      spread,
				ImportState:       true,
				ImportStateVerify: true,
			},
		},
	})
}

// TestAccFlexmetalServersInPlacementGroup delivers three real servers into a spread group in one apply (FM-5617).
// Terraform creates them at the same time, so the members are placed while the others are being placed too. Each
// gets the group and a rack, and the group lists all three. Without min_racks the spread is best effort, so the
// racks themselves depend on the stock and are not asserted. The servers are only on the long-lived layer 2 network
// I3D_TEST_NETWORK_L2_ID (see TestAccFlexmetalServerNetworks): the test account has few public IPs per location.
func TestAccFlexmetalServersInPlacementGroup(t *testing.T) {
	// Parallel, so these deliveries run alongside the other acceptance tests instead of adding to the job's time.
	t.Parallel()

	if os.Getenv("TF_MAIN") != "true" {
		t.Skip("To run this test, set TF_MAIN=true env var")
	}
	l2Network := os.Getenv("I3D_TEST_NETWORK_L2_ID")
	if l2Network == "" {
		t.Skip("To run this test, set I3D_TEST_NETWORK_L2_ID")
	}
	const group = "i3dnet_flexmetal_placement_group.placed"
	config := providerConfig(t, resourceNsFlexmetal) + fmt.Sprintf(`
resource "i3dnet_flexmetal_placement_group" "placed" {
  name     = "terraformAccPlaced"
  strategy = "spread"
}

resource "i3dnet_flexmetal_server" "placed" {
  count              = 3
  name               = "terraformPlacementGroupAcceptanceTest${count.index}"
  location           = "EU: Rotterdam"
  instance_type      = "bm7.std.8"
  placement_group_id = i3dnet_flexmetal_placement_group.placed.id
  networks = [
    {
      network_id     = %q
      tagged         = true
      ip_allocations = []
    },
  ]
  # Talos installs faster than a full Linux install; the OS doesn't matter for placement.
  os = {
    slug = "talos-omni-1116"
    kernel_params = [
      {
        key   = "siderolink.api"
        value = "https://siderolink.api/?jointoken=secret"
      },
    ]
  }
}
`, l2Network)

	var checks []resource.TestCheckFunc
	for i := range 3 {
		server := fmt.Sprintf("i3dnet_flexmetal_server.placed.%d", i)
		checks = append(checks,
			resource.TestCheckResourceAttr(server, "status", "delivered"),
			resource.TestCheckResourceAttrPair(server, "placement_group_id", group, "id"),
			resource.TestCheckResourceAttrSet(server, "rack"),
			resource.TestCheckResourceAttrSet(server, "placement_honored"),
		)
	}

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             checkPlacementGroupsDeleted(t),
		Steps: []resource.TestStep{
			{Config: config, Check: resource.ComposeAggregateTestCheckFunc(checks...)},
			{
				// The group refreshed with its members.
				Config: config,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(group, "members.#", "3"),
					resource.TestCheckResourceAttr(group, "racks_used.#", "1"),
					resource.TestCheckResourceAttr(group, "racks_used.0.location", "EU: Rotterdam"),
					resource.TestCheckResourceAttrSet(group, "racks_used.0.racks"),
				),
			},
		},
	})
}

// checkPlacementGroupsDeleted checks that every placement group the test had is gone from the API after the destroy.
func checkPlacementGroupsDeleted(t *testing.T) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		client := newOneAPIClient(t, resourceNsFlexmetal)
		for _, rs := range s.RootModule().Resources {
			if rs.Type != "i3dnet_flexmetal_placement_group" {
				continue
			}
			resp, err := client.GetPlacementGroup(context.Background(), rs.Primary.ID)
			if err != nil {
				return fmt.Errorf("reading placement group %s: %w", rs.Primary.ID, err)
			}
			if resp.ErrorResponse == nil || resp.ErrorResponse.StatusCode != http.StatusNotFound {
				return fmt.Errorf("placement group %s still exists after destroy", rs.Primary.ID)
			}
		}

		return nil
	}
}
