package one_api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
)

const placementGroupsPath = "placementGroups"

// PlacementGroup is a rack placement group of FlexMetal servers (FM-959). MinRacks is set for spread groups only,
// Strict for cluster groups only.
type PlacementGroup struct {
	ID        string                 `json:"id"`
	Name      string                 `json:"name"`
	Strategy  string                 `json:"strategy"`
	MinRacks  *int64                 `json:"minRacks"`
	Strict    *bool                  `json:"strict"`
	Members   []PlacementGroupMember `json:"members"`
	RacksUsed []PlacementGroupRacks  `json:"racksUsed"`
	CreatedAt int64                  `json:"createdAt"`
	UpdatedAt int64                  `json:"updatedAt"`
}

// PlacementGroupMember is a server in the group. Rack is nil until the server got its machine.
type PlacementGroupMember struct {
	ServerID string                 `json:"serverId"`
	Rack     *string                `json:"rack"`
	Location PlacementGroupLocation `json:"location"`
}

// PlacementGroupRacks is the number of racks the group's servers use in a location.
type PlacementGroupRacks struct {
	Location PlacementGroupLocation `json:"location"`
	Racks    int64                  `json:"racks"`
}

type PlacementGroupLocation struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

type CreatePlacementGroupReq struct {
	Name     string `json:"name"`
	Strategy string `json:"strategy"`
	MinRacks *int64 `json:"minRacks,omitempty"`
	Strict   *bool  `json:"strict,omitempty"`
}

// UpdatePlacementGroupReq holds the changes only. SetMinRacks sends minRacks, as null when MinRacks is nil.
type UpdatePlacementGroupReq struct {
	Name        *string
	MinRacks    *int64
	SetMinRacks bool
	Strict      *bool
}

func (r UpdatePlacementGroupReq) MarshalJSON() ([]byte, error) {
	body := map[string]any{}
	if r.Name != nil {
		body["name"] = *r.Name
	}
	if r.SetMinRacks {
		body["minRacks"] = r.MinRacks
	}
	if r.Strict != nil {
		body["strict"] = *r.Strict
	}

	return json.Marshal(body)
}

// PlacementGroupResponse holds the group, or the ErrorResponse of a status >= 400.
type PlacementGroupResponse struct {
	ErrorResponse  *ErrorResponse
	PlacementGroup *PlacementGroup
}

func (c *Client) GetPlacementGroup(ctx context.Context, id string) (*PlacementGroupResponse, error) {
	return c.placementGroupCall(ctx, http.MethodGet, placementGroupsPath+"/"+id, nil)
}

func (c *Client) CreatePlacementGroup(ctx context.Context, req CreatePlacementGroupReq) (*PlacementGroupResponse, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("error marshalling request: %w", err)
	}

	return c.placementGroupCall(ctx, http.MethodPost, placementGroupsPath, body)
}

func (c *Client) UpdatePlacementGroup(ctx context.Context, id string, req UpdatePlacementGroupReq) (*PlacementGroupResponse, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("error marshalling request: %w", err)
	}

	return c.placementGroupCall(ctx, http.MethodPatch, placementGroupsPath+"/"+id, body)
}

// DeletePlacementGroup returns the ErrorResponse of a status >= 400, e.g. 409 while the group has servers.
func (c *Client) DeletePlacementGroup(ctx context.Context, id string) (*ErrorResponse, error) {
	resp, err := c.callAPI(ctx, http.MethodDelete, flexMetalEndpoint, placementGroupsPath+"/"+id, nil, nil)
	if err != nil {
		return nil, fmt.Errorf("error on calling delete placement group api: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		return decodeErrResponse(resp), nil
	}

	return nil, nil
}

// placementGroupCall does a request answered with an array of one group.
func (c *Client) placementGroupCall(ctx context.Context, method, path string, body []byte) (*PlacementGroupResponse, error) {
	resp, err := c.callAPI(ctx, method, flexMetalEndpoint, path, body, nil)
	if err != nil {
		return nil, fmt.Errorf("error on calling placement group api: %w", err)
	}
	defer resp.Body.Close()

	var response PlacementGroupResponse
	if resp.StatusCode >= 400 {
		response.ErrorResponse = decodeErrResponse(resp)
		return &response, nil
	}

	var groups []PlacementGroup
	if err := json.NewDecoder(resp.Body).Decode(&groups); err != nil {
		return nil, fmt.Errorf("error decoding response: %w", err)
	}
	if len(groups) == 0 {
		return nil, fmt.Errorf("unexpected empty response")
	}

	response.PlacementGroup = &groups[0]

	return &response, nil
}
