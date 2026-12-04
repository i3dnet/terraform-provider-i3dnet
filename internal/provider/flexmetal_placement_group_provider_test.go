package provider

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
)

// FM-5617: i3dnet_flexmetal_placement_group through Terraform against a fake One API.

// handlePlacementGroup answers /flexMetal/placementGroups like One API. Members are the servers created with the
// group's id that are not released or failed, as in Metalworks. Called with f.mu held; false when the path is not a placement group one.
func (f *fakeOneAPI) handlePlacementGroup(w http.ResponseWriter, r *http.Request, path string) bool {
	i := strings.Index(path, "/flexMetal/placementGroups")
	if i < 0 {
		return false
	}
	id := strings.TrimPrefix(strings.TrimPrefix(path[i:], "/flexMetal/placementGroups"), "/")

	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	if r.Method == http.MethodPost || r.Method == http.MethodPatch {
		raw, _ := json.Marshal(body)
		f.groupRequests = append(f.groupRequests, r.Method+" "+string(raw))
	}
	// Metalworks trims every string input.
	if name, ok := body["name"].(string); ok {
		body["name"] = strings.TrimSpace(name)
	}

	if r.Method == http.MethodPost {
		id = fmt.Sprintf("01a1d491-9673-706d-97f2-%012d", len(f.groups)+1)
		group := map[string]any{"id": id, "name": body["name"], "strategy": body["strategy"],
			"minRacks": body["minRacks"], "strict": body["strict"], "createdAt": 1773576000, "updatedAt": 1773576000}
		if group["strategy"] == "cluster" && group["strict"] == nil {
			group["strict"] = true
		}
		f.groups[id] = group
		_ = json.NewEncoder(w).Encode([]any{f.groupWithMembers(id)})
		return true
	}

	group, ok := f.groups[id]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"errorCode": 10001, "errorMessage": "Placement group not found.", "errors": []}`))
		return true
	}

	switch r.Method {
	case http.MethodPatch:
		for k, v := range body {
			group[k] = v
		}
		group["updatedAt"] = 1773576060
	case http.MethodDelete:
		if members := len(f.groupWithMembers(id)["members"].([]any)); members > 0 {
			w.WriteHeader(http.StatusConflict)
			_, _ = fmt.Fprintf(w, `{"errorCode": 10010, "errorMessage": "Placement group \"%s\" still has %d servers. `+
				`Release them first.", "errors": []}`, group["name"], members)
			return true
		}
		delete(f.groups, id)
		w.WriteHeader(http.StatusNoContent)
		return true
	}

	_ = json.NewEncoder(w).Encode([]any{f.groupWithMembers(id)})
	return true
}

// groupWithMembers is the group with its members, each in its own rack.
func (f *fakeOneAPI) groupWithMembers(id string) map[string]any {
	group := map[string]any{}
	for k, v := range f.groups[id] {
		group[k] = v
	}

	members := []any{}
	racks := map[string]int{}
	for uuid, server := range f.servers {
		if server["placementGroupId"] != id || server["status"] == "released" || server["status"] == "failed" {
			continue
		}
		location := server["location"].(map[string]any)
		members = append(members, map[string]any{"serverId": uuid, "rack": server["rack"], "location": location})
		racks[location["name"].(string)]++
	}
	racksUsed := []any{}
	for location, n := range racks {
		racksUsed = append(racksUsed, map[string]any{"location": map[string]any{"id": 6, "name": location}, "racks": n})
	}
	group["members"], group["racksUsed"] = members, racksUsed

	return group
}

// place gives a server created into a group its own rack (spread), and fails it when failWith is set.
func (f *fakeOneAPI) place(uuid string, request map[string]any) {
	server := f.servers[uuid]
	server["rack"] = fmt.Sprintf("3fa1c%03d", len(f.servers))
	if id, ok := request["placementGroupId"]; ok {
		server["placementGroupId"], server["placementHonored"] = id, true
	}
	if f.failWith != nil {
		server["status"], server["statusMessage"] = "failed", *f.failWith
	}
}

// groupsDeleted checks that the destroy deleted every placement group from the fake API.
func (f *fakeOneAPI) groupsDeleted(*terraform.State) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.groups) > 0 {
		return fmt.Errorf("%d placement groups left after destroy", len(f.groups))
	}

	return nil
}

func (f *fakeOneAPI) lastGroupRequest() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.groupRequests) == 0 {
		return ""
	}

	return f.groupRequests[len(f.groupRequests)-1]
}

func placementGroupConfig(baseURL, group string) string {
	return fmt.Sprintf(`
provider "i3dnet" {
  api_key  = "unit-test-key"
  base_url = %q
}

resource "i3dnet_flexmetal_placement_group" "g" {
%s
}
`, baseURL, group)
}

// Name and limits change in place, removing min_racks sends null, a new strategy replaces the group.
func TestPlacementGroupSpreadThroughTheProvider(t *testing.T) {
	api, srv := newFakeOneAPI(t)
	const name = "i3dnet_flexmetal_placement_group.g"

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             api.groupsDeleted,
		Steps: []resource.TestStep{
			{
				Config: placementGroupConfig(srv.URL, `
  name      = "workers"
  strategy  = "spread"
  min_racks = 3`),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(name, "id", "01a1d491-9673-706d-97f2-000000000001"),
					resource.TestCheckResourceAttr(name, "name", "workers"),
					resource.TestCheckResourceAttr(name, "strategy", "spread"),
					resource.TestCheckResourceAttr(name, "min_racks", "3"),
					resource.TestCheckNoResourceAttr(name, "strict"),
					resource.TestCheckResourceAttr(name, "members.#", "0"),
					resource.TestCheckResourceAttr(name, "racks_used.#", "0"),
					resource.TestCheckResourceAttr(name, "created_at", "1773576000"),
					func(*terraform.State) error {
						return expectRequest(api, `POST {"minRacks":3,"name":"workers","strategy":"spread"}`)
					},
				),
			},
			{
				Config: placementGroupConfig(srv.URL, `
  name      = "web"
  strategy  = "spread"
  min_racks = 2`),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(name, plancheck.ResourceActionUpdate)},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(name, "name", "web"),
					resource.TestCheckResourceAttr(name, "min_racks", "2"),
					func(*terraform.State) error {
						return expectRequest(api, `PATCH {"minRacks":2,"name":"web"}`)
					},
				),
			},
			{
				Config: placementGroupConfig(srv.URL, `
  name     = "web"
  strategy = "spread"`),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(name, plancheck.ResourceActionUpdate)},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckNoResourceAttr(name, "min_racks"),
					func(*terraform.State) error { return expectRequest(api, `PATCH {"minRacks":null}`) },
				),
			},
			{
				Config: placementGroupConfig(srv.URL, `
  name     = "web"
  strategy = "cluster"`),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(name, plancheck.ResourceActionDestroyBeforeCreate),
					},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(name, "id", "01a1d491-9673-706d-97f2-000000000001"),
					resource.TestCheckResourceAttr(name, "strategy", "cluster"),
					resource.TestCheckResourceAttr(name, "strict", "true"),
				),
			},
			{
				ResourceName:      name,
				ImportState:       true,
				ImportStateVerify: true,
			},
		},
	})
}

// strict defaults to true for a cluster group: in the plan already, and again when it is removed from the config.
func TestPlacementGroupClusterStrictThroughTheProvider(t *testing.T) {
	api, srv := newFakeOneAPI(t)
	const name = "i3dnet_flexmetal_placement_group.g"

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             api.groupsDeleted,
		Steps: []resource.TestStep{
			{
				Config: placementGroupConfig(srv.URL, `
  name     = "db"
  strategy = "cluster"`),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectKnownValue(name, tfjsonpath.New("strict"), knownvalue.Bool(true)),
					},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(name, "strict", "true"),
					resource.TestCheckNoResourceAttr(name, "min_racks"),
					func(*terraform.State) error {
						return expectRequest(api, `POST {"name":"db","strategy":"cluster","strict":true}`)
					},
				),
			},
			{
				Config: placementGroupConfig(srv.URL, `
  name     = "db"
  strategy = "cluster"
  strict   = false`),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(name, plancheck.ResourceActionUpdate)},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(name, "strict", "false"),
					func(*terraform.State) error { return expectRequest(api, `PATCH {"strict":false}`) },
				),
			},
			{
				Config: placementGroupConfig(srv.URL, `
  name     = "db"
  strategy = "cluster"`),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(name, plancheck.ResourceActionUpdate)},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(name, "strict", "true"),
					func(*terraform.State) error { return expectRequest(api, `PATCH {"strict":true}`) },
				),
			},
		},
	})
}

// The API trims the name: the configured name stays in state, and a rename outside Terraform still shows as a diff.
func TestPlacementGroupNameIsKeptAsConfigured(t *testing.T) {
	api, srv := newFakeOneAPI(t)
	const name = "i3dnet_flexmetal_placement_group.g"
	config := placementGroupConfig(srv.URL, "name = \"web \"\n strategy = \"spread\"")

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: config, Check: resource.TestCheckResourceAttr(name, "name", "web ")},
			{
				PreConfig: func() {
					api.mu.Lock()
					defer api.mu.Unlock()
					api.groups["01a1d491-9673-706d-97f2-000000000001"]["name"] = "renamed"
				},
				Config: config,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(name, plancheck.ResourceActionUpdate)},
				},
				Check: resource.TestCheckResourceAttr(name, "name", "web "),
			},
		},
	})
}

func TestPlacementGroupConfigIsValidatedAtPlan(t *testing.T) {
	_, srv := newFakeOneAPI(t)

	cases := map[string]struct {
		group string
		want  string
	}{
		"min_racks on a cluster group": {
			"name = \"db\"\n strategy = \"cluster\"\n min_racks = 2",
			`min_racks is for the spread strategy only`,
		},
		"strict on a spread group": {
			"name = \"web\"\n strategy = \"spread\"\n strict = true",
			`strict is for the cluster strategy only`,
		},
		"min_racks below 2": {
			"name = \"web\"\n strategy = \"spread\"\n min_racks = 1",
			`(?s)min_racks.*between 2 and 255`,
		},
		"unknown strategy": {
			"name = \"web\"\n strategy = \"pack\"",
			`(?s)strategy.*value must be one of`,
		},
		"empty name": {
			"name = \"\"\n strategy = \"spread\"",
			`(?s)name.*length must be between 1 and 64`,
		},
	}

	for desc, tc := range cases {
		t.Run(desc, func(t *testing.T) {
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
				Steps: []resource.TestStep{{
					Config:      placementGroupConfig(srv.URL, tc.group),
					PlanOnly:    true,
					ExpectError: regexp.MustCompile(tc.want),
				}},
			})
		})
	}
}

// A group deleted outside Terraform is created again.
func TestPlacementGroupGoneIsCreatedAgain(t *testing.T) {
	api, srv := newFakeOneAPI(t)
	const name = "i3dnet_flexmetal_placement_group.g"
	config := placementGroupConfig(srv.URL, "name = \"web\"\n strategy = \"spread\"")

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: config},
			{
				PreConfig: func() {
					api.mu.Lock()
					defer api.mu.Unlock()
					clear(api.groups)
				},
				Config: config,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(name, plancheck.ResourceActionCreate)},
				},
			},
		},
	})
}

// The data source reads a group by id.
func TestPlacementGroupDataSource(t *testing.T) {
	_, srv := newFakeOneAPI(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config: placementGroupConfig(srv.URL, "name = \"web\"\n strategy = \"spread\"\n min_racks = 2") + `
data "i3dnet_flexmetal_placement_group" "g" {
  id = i3dnet_flexmetal_placement_group.g.id
}
`,
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttrPair("data.i3dnet_flexmetal_placement_group.g", "id",
					"i3dnet_flexmetal_placement_group.g", "id"),
				resource.TestCheckResourceAttr("data.i3dnet_flexmetal_placement_group.g", "name", "web"),
				resource.TestCheckResourceAttr("data.i3dnet_flexmetal_placement_group.g", "strategy", "spread"),
				resource.TestCheckResourceAttr("data.i3dnet_flexmetal_placement_group.g", "min_racks", "2"),
				resource.TestCheckNoResourceAttr("data.i3dnet_flexmetal_placement_group.g", "strict"),
				resource.TestCheckResourceAttr("data.i3dnet_flexmetal_placement_group.g", "members.#", "0"),
			),
		}},
	})
}

func TestPlacementGroupDataSourceNotFound(t *testing.T) {
	_, srv := newFakeOneAPI(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config: placementGroupConfig(srv.URL, "name = \"web\"\n strategy = \"spread\"") + `
data "i3dnet_flexmetal_placement_group" "g" {
  id = "01a1d491-9673-706d-97f2-999999999999"
}
`,
			ExpectError: regexp.MustCompile(`No placement group found for id 01a1d491-9673-706d-97f2-999999999999`),
		}},
	})
}

func expectRequest(api *fakeOneAPI, want string) error {
	if got := api.lastGroupRequest(); got != want {
		return fmt.Errorf("last placement group request = %s, want %s", got, want)
	}

	return nil
}
