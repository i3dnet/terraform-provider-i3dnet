package one_api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

const testGroupID = "01a1d491-9673-706d-97f2-245d96a5e729"

const testGroupJSON = `[{
	"id": "01a1d491-9673-706d-97f2-245d96a5e729",
	"name": "workers",
	"strategy": "spread",
	"minRacks": 3,
	"strict": null,
	"members": [
		{"serverId": "s-1", "rack": "3fa1c0aa", "location": {"id": 18, "name": "EU: Rotterdam"}},
		{"serverId": "s-2", "rack": null, "location": {"id": 18, "name": "EU: Rotterdam"}}
	],
	"racksUsed": [{"location": {"id": 18, "name": "EU: Rotterdam"}, "racks": 1}],
	"createdAt": 1773576000,
	"updatedAt": 1773576060
}]`

// recordedRequest is what the fake API saw.
type recordedRequest struct {
	method string
	path   string
	body   string
}

func placementGroupTestClient(t *testing.T, status int, respBody string) (*Client, *recordedRequest) {
	t.Helper()

	got := &recordedRequest{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		*got = recordedRequest{method: r.Method, path: r.URL.Path, body: string(b)}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(respBody))
	}))
	t.Cleanup(srv.Close)

	c, err := NewClient("token", srv.URL)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	return c, got
}

func TestGetPlacementGroupReadsMembersAndRacksUsed(t *testing.T) {
	c, got := placementGroupTestClient(t, http.StatusOK, testGroupJSON)

	resp, err := c.GetPlacementGroup(context.Background(), testGroupID)
	if err != nil {
		t.Fatalf("GetPlacementGroup: %v", err)
	}
	if got.method != http.MethodGet || got.path != "/v3/flexMetal/placementGroups/"+testGroupID {
		t.Errorf("request = %s %s", got.method, got.path)
	}
	if resp.ErrorResponse != nil {
		t.Fatalf("unexpected error response: %+v", resp.ErrorResponse)
	}

	g := resp.PlacementGroup
	if g.ID != testGroupID || g.Name != "workers" || g.Strategy != "spread" {
		t.Errorf("group = %+v", g)
	}
	if g.MinRacks == nil || *g.MinRacks != 3 {
		t.Errorf("minRacks = %v, want 3", g.MinRacks)
	}
	if g.Strict != nil {
		t.Errorf("strict = %v, want nil", *g.Strict)
	}
	if g.CreatedAt != 1773576000 || g.UpdatedAt != 1773576060 {
		t.Errorf("timestamps = %d, %d", g.CreatedAt, g.UpdatedAt)
	}
	if len(g.Members) != 2 || g.Members[0].ServerID != "s-1" || *g.Members[0].Rack != "3fa1c0aa" ||
		g.Members[1].Rack != nil || g.Members[0].Location.Name != "EU: Rotterdam" {
		t.Errorf("members = %+v", g.Members)
	}
	if len(g.RacksUsed) != 1 || g.RacksUsed[0].Racks != 1 || g.RacksUsed[0].Location.Name != "EU: Rotterdam" {
		t.Errorf("racksUsed = %+v", g.RacksUsed)
	}
}

func TestGetPlacementGroupNotFoundIsAnErrorResponse(t *testing.T) {
	c, _ := placementGroupTestClient(t, http.StatusNotFound,
		`{"errorCode":10001,"errorMessage":"Placement group not found.","errors":[]}`)

	resp, err := c.GetPlacementGroup(context.Background(), testGroupID)
	if err != nil {
		t.Fatalf("GetPlacementGroup: %v", err)
	}
	if resp.ErrorResponse == nil || resp.ErrorResponse.StatusCode != http.StatusNotFound ||
		resp.ErrorResponse.ErrorMessage != "Placement group not found." {
		t.Fatalf("error response = %+v", resp.ErrorResponse)
	}
	if resp.PlacementGroup != nil {
		t.Errorf("group = %+v, want nil", resp.PlacementGroup)
	}
}

func TestCreatePlacementGroupSendsOnlyGivenLimits(t *testing.T) {
	three := int64(3)
	no := false

	cases := map[string]struct {
		req  CreatePlacementGroupReq
		want string
	}{
		"spread with a minimum": {
			CreatePlacementGroupReq{Name: "workers", Strategy: "spread", MinRacks: &three},
			`{"name":"workers","strategy":"spread","minRacks":3}`,
		},
		"spread without limits": {
			CreatePlacementGroupReq{Name: "workers", Strategy: "spread"},
			`{"name":"workers","strategy":"spread"}`,
		},
		"cluster not strict": {
			CreatePlacementGroupReq{Name: "db", Strategy: "cluster", Strict: &no},
			`{"name":"db","strategy":"cluster","strict":false}`,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c, got := placementGroupTestClient(t, http.StatusOK, testGroupJSON)

			resp, err := c.CreatePlacementGroup(context.Background(), tc.req)
			if err != nil {
				t.Fatalf("CreatePlacementGroup: %v", err)
			}
			if got.method != http.MethodPost || got.path != "/v3/flexMetal/placementGroups" {
				t.Errorf("request = %s %s", got.method, got.path)
			}
			assertJSONEqual(t, got.body, tc.want)
			if resp.PlacementGroup == nil || resp.PlacementGroup.ID != testGroupID {
				t.Errorf("group = %+v", resp.PlacementGroup)
			}
		})
	}
}

func TestUpdatePlacementGroupSendsOnlyTheChanges(t *testing.T) {
	name := "renamed"
	two := int64(2)
	no := false

	cases := map[string]struct {
		req  UpdatePlacementGroupReq
		want string
	}{
		"name":                  {UpdatePlacementGroupReq{Name: &name}, `{"name":"renamed"}`},
		"strict":                {UpdatePlacementGroupReq{Strict: &no}, `{"strict":false}`},
		"minimum racks":         {UpdatePlacementGroupReq{MinRacks: &two, SetMinRacks: true}, `{"minRacks":2}`},
		"minimum racks removed": {UpdatePlacementGroupReq{SetMinRacks: true}, `{"minRacks":null}`},
		"name and minimum racks": {
			UpdatePlacementGroupReq{Name: &name, MinRacks: &two, SetMinRacks: true},
			`{"name":"renamed","minRacks":2}`,
		},
	}

	for desc, tc := range cases {
		t.Run(desc, func(t *testing.T) {
			c, got := placementGroupTestClient(t, http.StatusOK, testGroupJSON)

			resp, err := c.UpdatePlacementGroup(context.Background(), testGroupID, tc.req)
			if err != nil {
				t.Fatalf("UpdatePlacementGroup: %v", err)
			}
			if got.method != http.MethodPatch || got.path != "/v3/flexMetal/placementGroups/"+testGroupID {
				t.Errorf("request = %s %s", got.method, got.path)
			}
			assertJSONEqual(t, got.body, tc.want)
			if resp.PlacementGroup == nil {
				t.Errorf("no group in response")
			}
		})
	}
}

func TestUpdatePlacementGroupRefusalKeepsTheMessage(t *testing.T) {
	c, _ := placementGroupTestClient(t, http.StatusUnprocessableEntity,
		`{"errorCode":10003,"errorMessage":"Validation failed","errors":[{"property":"minRacks","message":"minRacks must be null or a whole number from 2 to 255."}]}`)

	resp, err := c.UpdatePlacementGroup(context.Background(), testGroupID, UpdatePlacementGroupReq{SetMinRacks: true})
	if err != nil {
		t.Fatalf("UpdatePlacementGroup: %v", err)
	}
	if resp.ErrorResponse == nil || len(resp.ErrorResponse.Errors) != 1 ||
		resp.ErrorResponse.Errors[0].Property != "minRacks" {
		t.Fatalf("error response = %+v", resp.ErrorResponse)
	}
}

func TestDeletePlacementGroup(t *testing.T) {
	c, got := placementGroupTestClient(t, http.StatusNoContent, "")

	errResp, err := c.DeletePlacementGroup(context.Background(), testGroupID)
	if err != nil {
		t.Fatalf("DeletePlacementGroup: %v", err)
	}
	if errResp != nil {
		t.Fatalf("unexpected error response: %+v", errResp)
	}
	if got.method != http.MethodDelete || got.path != "/v3/flexMetal/placementGroups/"+testGroupID {
		t.Errorf("request = %s %s", got.method, got.path)
	}
}

func TestDeletePlacementGroupWithServersIsAConflict(t *testing.T) {
	c, _ := placementGroupTestClient(t, http.StatusConflict,
		`{"errorCode":10010,"errorMessage":"Placement group \"workers\" still has 2 servers.","errors":[]}`)

	errResp, err := c.DeletePlacementGroup(context.Background(), testGroupID)
	if err != nil {
		t.Fatalf("DeletePlacementGroup: %v", err)
	}
	if errResp == nil || errResp.StatusCode != http.StatusConflict ||
		errResp.ErrorMessage != `Placement group "workers" still has 2 servers.` {
		t.Fatalf("error response = %+v", errResp)
	}
}

func TestServerReadsPlacementFields(t *testing.T) {
	var s Server
	if err := json.Unmarshal([]byte(`{"rack":"3fa1c0aa","placementGroupId":"`+testGroupID+`","placementHonored":true}`), &s); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if s.Rack == nil || *s.Rack != "3fa1c0aa" || s.PlacementGroupID == nil || *s.PlacementGroupID != testGroupID ||
		s.PlacementHonored == nil || !*s.PlacementHonored {
		t.Errorf("server = rack %v, group %v, honored %v", s.Rack, s.PlacementGroupID, s.PlacementHonored)
	}
}

func TestCreateServerReqSendsPlacementGroupOnlyWhenSet(t *testing.T) {
	without, _ := json.Marshal(CreateServerReq{Name: "a"})
	var m map[string]any
	_ = json.Unmarshal(without, &m)
	if _, ok := m["placementGroupId"]; ok {
		t.Errorf("placementGroupId sent without a group: %s", without)
	}

	id := testGroupID
	with, _ := json.Marshal(CreateServerReq{Name: "a", PlacementGroupID: &id})
	m = nil
	_ = json.Unmarshal(with, &m)
	if m["placementGroupId"] != testGroupID {
		t.Errorf("placementGroupId = %v in %s", m["placementGroupId"], with)
	}
}

func assertJSONEqual(t *testing.T, got, want string) {
	t.Helper()

	var g, w any
	if err := json.Unmarshal([]byte(got), &g); err != nil {
		t.Fatalf("body %q is not JSON: %v", got, err)
	}
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatalf("want %q is not JSON: %v", want, err)
	}
	gb, _ := json.Marshal(g)
	wb, _ := json.Marshal(w)
	if string(gb) != string(wb) {
		t.Errorf("body = %s, want %s", gb, wb)
	}
}
