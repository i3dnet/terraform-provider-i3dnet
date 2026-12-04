package provider

import (
	"fmt"
	"net/http"
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// FM-5617: servers in a placement group, through Terraform against a fake One API.

func groupServersConfig(baseURL string, count int, server string) string {
	return fmt.Sprintf(`
provider "i3dnet" {
  api_key  = "unit-test-key"
  base_url = %q
}

resource "i3dnet_flexmetal_placement_group" "workers" {
  name      = "workers"
  strategy  = "spread"
  min_racks = 3
}

resource "i3dnet_flexmetal_server" "worker" {
  count         = %d
  name          = "worker-${count.index}"
  location      = "EU: Rotterdam"
  instance_type = "bm7.std.8"
  os = {
    slug = "ubuntu-2404-lts"
  }
%s
}
`, baseURL, count, server)
}

const inWorkersGroup = `  placement_group_id = i3dnet_flexmetal_placement_group.workers.id`

// Three servers are created into a spread group: each gets the group, its rack and whether the group's placement was
// honored, and the group reads them back as its members.
func TestServersInASpreadGroupThroughTheProvider(t *testing.T) {
	t.Parallel() // waits for the first delivery poll
	api, srv := newFakeOneAPI(t)
	const group = "i3dnet_flexmetal_placement_group.workers"

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             api.groupsDeleted,
		Steps: []resource.TestStep{
			{
				Config: groupServersConfig(srv.URL, 3, inWorkersGroup),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrPair("i3dnet_flexmetal_server.worker.0", "placement_group_id", group, "id"),
					resource.TestCheckResourceAttrPair("i3dnet_flexmetal_server.worker.2", "placement_group_id", group, "id"),
					resource.TestCheckResourceAttrSet("i3dnet_flexmetal_server.worker.0", "rack"),
					resource.TestCheckResourceAttr("i3dnet_flexmetal_server.worker.1", "placement_honored", "true"),
					func(*terraform.State) error {
						api.mu.Lock()
						defer api.mu.Unlock()
						for i, req := range api.requests {
							if req["placementGroupId"] != "01a1d491-9673-706d-97f2-000000000001" {
								return fmt.Errorf("create request %d placementGroupId = %v", i, req["placementGroupId"])
							}
						}
						return nil
					},
				),
			},
			{
				// The group refreshed: the servers are its members, in 3 racks.
				Config: groupServersConfig(srv.URL, 3, inWorkersGroup),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(group, "members.#", "3"),
					resource.TestCheckResourceAttrSet(group, "members.0.server_id"),
					resource.TestCheckResourceAttrSet(group, "members.0.rack"),
					resource.TestCheckResourceAttr(group, "members.0.location", "EU: Rotterdam"),
					resource.TestCheckResourceAttr(group, "racks_used.0.location", "EU: Rotterdam"),
					resource.TestCheckResourceAttr(group, "racks_used.0.racks", "3"),
				),
			},
			{
				// An imported server gets its group from the API.
				ResourceName:                         "i3dnet_flexmetal_server.worker[1]",
				ImportState:                          true,
				ImportStateVerify:                    true,
				ImportStateIdFunc:                    importUUID("i3dnet_flexmetal_server.worker.1"),
				ImportStateVerifyIdentifierAttribute: "uuid",
				ImportStateVerifyIgnore:              []string{"ssh_key", "post_install_script", "timeouts", "overflow"},
			},
			{
				// A server cannot leave its group: taking it out of the config replaces the server.
				Config: groupServersConfig(srv.URL, 3, ""),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("i3dnet_flexmetal_server.worker[0]",
							plancheck.ResourceActionDestroyBeforeCreate),
					},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckNoResourceAttr("i3dnet_flexmetal_server.worker.0", "placement_group_id"),
					resource.TestCheckNoResourceAttr("i3dnet_flexmetal_server.worker.0", "placement_honored"),
				),
			},
		},
	})
}

// A group with servers is not deleted: the One API message says why.
func TestPlacementGroupWithServersIsNotDeleted(t *testing.T) {
	api, srv := newFakeOneAPI(t)
	providerOnly := fmt.Sprintf("provider \"i3dnet\" {\n  api_key  = \"unit-test-key\"\n  base_url = %q\n}\n", srv.URL)
	const outsider = "5f2b1c3d-0000-4000-8000-999999999999"

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: placementGroupConfig(srv.URL, "name = \"workers\"\n strategy = \"spread\"")},
			{
				// A server created into the group outside Terraform.
				PreConfig: func() {
					api.mu.Lock()
					defer api.mu.Unlock()
					api.servers[outsider] = map[string]any{"status": "delivered", "rack": "3fa1c0aa",
						"placementGroupId": "01a1d491-9673-706d-97f2-000000000001",
						"location":         map[string]any{"id": 6, "name": "EU: Rotterdam"}}
				},
				Config:      providerOnly,
				ExpectError: regexp.MustCompile(`(?s)Error deleting placement group.*Status code: 409.*still has 1 servers`),
			},
			{
				PreConfig: func() {
					api.mu.Lock()
					defer api.mu.Unlock()
					delete(api.servers, outsider)
				},
				Config: providerOnly,
			},
		},
	})
}

// No free server for the group's placement: One API refuses the create, and its message is the error.
func TestServerPlacementRefusalShowsTheOneAPIMessage(t *testing.T) {
	api, srv := newFakeOneAPI(t)
	refuse := `{"errorCode": 10012, "errorMessage": "No free server of this instance type in the rack of placement ` +
		`group \"workers\" in EU: Rotterdam. The group is strict, so no other rack was used.", "errors": []}`
	api.refuse, api.refuseStatus = &refuse, http.StatusConflict

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config:      groupServersConfig(srv.URL, 1, inWorkersGroup),
			ExpectError: regexp.MustCompile(`(?s)Error creating server.*Status code: 409.*No free server of this.*The group is strict`),
		}},
	})
}

// The placement turned out impossible while the server was being created: the server fails with the reason.
func TestServerFailedPlacementShowsTheStatusMessage(t *testing.T) {
	t.Parallel() // waits for the first delivery poll
	api, srv := newFakeOneAPI(t)
	reason := `No free server of this instance type in a rack that placement group "workers" doesn't use yet in ` +
		`EU: Rotterdam. It needs 3 racks there.`
	api.failWith = &reason

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config:      groupServersConfig(srv.URL, 1, inWorkersGroup),
			ExpectError: regexp.MustCompile(`(?s)Server creation failed.*Status message: No free server.*needs 3 racks`),
		}},
	})
}
