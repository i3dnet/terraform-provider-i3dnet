package one_api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/hashicorp/terraform-plugin-log/tflog"
)

const flexMetalEndpoint = "flexMetal"

// flexmetalServersPageSize is the page size requested via the RANGED-DATA
// header when listing servers.
const flexmetalServersPageSize = 100

// flexmetalServersMaxPages caps the number of pages fetched as a safety net
// against a server that ignores the RANGED-DATA header.
const flexmetalServersMaxPages = 50

type CreateServerReq struct {
	Name              string   `json:"name"`
	Location          string   `json:"location"`
	InstanceType      string   `json:"instanceType"`
	OS                OS       `json:"os"`
	Tags              []string `json:"tags"`
	SSHkey            []string `json:"sshKey,omitempty"`
	PostInstallScript string   `json:"postInstallScript"`
	ContractID        string   `json:"contractId,omitempty"`
	Overflow          bool     `json:"overflow"`
	// Networks is left out when nil; an empty list is sent as [] (One API refuses it with a clear message).
	Networks *[]NetworkReq `json:"networks,omitempty"`
	// PlacementGroupID puts the server in a rack placement group (FM-5617).
	PlacementGroupID *string `json:"placementGroupId,omitempty"`
}

// NetworkReq is a network to attach the server to (FM-5404). The network and its prefixes must already exist.
type NetworkReq struct {
	NetworkID string `json:"networkId"`
	Tagged    bool   `json:"tagged"`
	// IpAllocations is left out when nil (the default addresses in the network); [] means layer 2 only.
	IpAllocations *[]IpAllocationReq `json:"ipAllocations,omitempty"`
}

// IpAllocationReq is one address in a network: either Family (4 or 6) or PrefixID.
type IpAllocationReq struct {
	Family   *int64  `json:"family,omitempty"`
	PrefixID *string `json:"prefixId,omitempty"`
}

type PatchServerReq struct {
	Name              string   `json:"name"`
	Os                OS       `json:"os"`
	SSHKey            []string `json:"sshKey,omitempty"`
	PostInstallScript string   `json:"postInstallScript"`
}

type OS struct {
	Slug          string        `json:"slug"`
	KernelParams  []KernelParam `json:"kernelParams"`
	Partitions    []Partition   `json:"partitions"`
	IpxeScriptUrl string        `json:"ipxeScriptUrl"`
}

type KernelParam struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

type Partition struct {
	Target     string `json:"target"`
	Filesystem string `json:"filesystem"`
	Size       int64  `json:"size"`
}

type Server struct {
	Uuid          string `json:"uuid"`
	Name          string `json:"name"`
	Status        string `json:"status"`
	StatusMessage string `json:"statusMessage"`
	Location      struct {
		Id   int    `json:"id"`
		Name string `json:"name"`
	} `json:"location"`
	InstanceType struct {
		Id   int    `json:"id"`
		Name string `json:"name"`
	} `json:"instanceType"`
	Os struct {
		Slug string `json:"slug"`
	} `json:"os"`
	IpAddresses []struct {
		IpAddress string `json:"ipAddress"`
	} `json:"ipAddresses"`
	Networks    []ServerNetwork `json:"networks"`
	Tags        []string        `json:"tags"`
	CreatedAt   int64           `json:"createdAt"`
	DeliveredAt int64           `json:"deliveredAt"`
	ReleasedAt  int64           `json:"releasedAt"`
	ContractID  string          `json:"contractId"`
	// ManagedBy names the i3D product that manages the server (e.g. "flexvm"),
	// or is empty when the customer manages it.
	ManagedBy string `json:"managedBy"`
	// Rack is a hash of the server's rack, nil until it got its machine. PlacementHonored is nil outside a group.
	Rack             *string `json:"rack"`
	PlacementGroupID *string `json:"placementGroupId"`
	PlacementHonored *bool   `json:"placementHonored"`
}

// ServerNetwork is a network the server is attached to, with its addresses in it (FM-5404). For a server created with
// networks, in request order. One API sends null for details it doesn't know.
type ServerNetwork struct {
	NetworkID     string                    `json:"networkId"`
	Tagged        bool                      `json:"tagged"`
	Name          *string                   `json:"name"`
	VlanID        *int64                    `json:"vlanId"`
	Fabric        *string                   `json:"fabric"`
	Connectivity  *string                   `json:"connectivity"`
	IpAllocations []ServerNetworkAllocation `json:"ipAllocations"`
}

// ServerNetworkAllocation is one of the server's addresses in a network, in request order.
type ServerNetworkAllocation struct {
	ID      string              `json:"id"`
	Family  int64               `json:"family"`
	Address string              `json:"address"`
	Prefix  ServerNetworkPrefix `json:"prefix"`
}

// ServerNetworkPrefix is the prefix an address is in. Gateway is nil when the prefix has none.
type ServerNetworkPrefix struct {
	ID      string  `json:"id"`
	Cidr    string  `json:"cidr"`
	Gateway *string `json:"gateway"`
}

type ErrorResponse struct {
	StatusCode   int    `json:"-"`
	ErrorCode    int    `json:"errorCode"`
	ErrorMessage string `json:"errorMessage"`
	Errors       []struct {
		Property string `json:"property"`
		Message  string `json:"message"`
	} `json:"errors"`
}

// ServerResponse can contain Server in case of a 200 response
// or an ErrorResponse
type ServerResponse struct {
	ErrorResponse *ErrorResponse
	Server        *Server
}

// ServerListResponse holds every server of the account, or an ErrorResponse
// with no servers at all.
type ServerListResponse struct {
	ErrorResponse *ErrorResponse
	Servers       []Server
}

type OperationStatus struct {
	UUID       string        `json:"uuid"`
	ServerUUID string        `json:"serverUuid"`
	Payload    []interface{} `json:"payload"`
	State      string        `json:"state"`
	CreatedAt  string        `json:"createdAt"`
	UpdatedAt  string        `json:"updatedAt"`
}

type OperationStatusResponse struct {
	ErrorResponse *ErrorResponse
	Command       *Command
}

type Command struct {
	UUID       string        `json:"uuid"`
	ServerUUID string        `json:"server_uuid"`
	Payload    []interface{} `json:"payload"`
	State      string        `json:"state"`
	CreatedAt  string        `json:"created_at"`
	UpdatedAt  string        `json:"updated_at"`
}

type Paginator struct {
	From         int     `json:"from"`
	To           int     `json:"to"`
	Total        int     `json:"total"`
	CurrentPage  int     `json:"current_page"`
	LastPage     int     `json:"last_page"`
	FirstPageURL string  `json:"first_page_url"`
	PrevPageURL  *string `json:"prev_page_url"`
	NextPageURL  *string `json:"next_page_url"`
	LastPageURL  string  `json:"last_page_url"`
	Path         string  `json:"path"`
	PerPage      int     `json:"per_page"`
}

func (c *Client) CreateServer(ctx context.Context, req CreateServerReq) (*ServerResponse, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("error marshalling request: %w", err)
	}

	resp, err := c.callAPI(ctx, http.MethodPost, "flexMetal", "servers", body, nil)
	if err != nil {
		return nil, fmt.Errorf("error on calling create flexmetal server api: %w", err)
	}
	defer resp.Body.Close()

	var response ServerResponse
	if resp.StatusCode >= 400 {
		response.ErrorResponse = decodeErrResponse(resp)
		return &response, nil
	}

	var serverResp []Server
	dec := json.NewDecoder(resp.Body)
	if err := dec.Decode(&serverResp); err != nil {
		return nil, fmt.Errorf("error decoding response: %w", err)
	}

	if len(serverResp) == 0 {
		return nil, fmt.Errorf("unexpected empty response")
	}

	response.Server = &serverResp[0]

	return &response, nil
}

// ListServers returns every server of the account, paging through the
// RANGED-DATA header until all of them are retrieved. The API offers no name
// filter, so callers match on the fields they care about themselves.
func (c *Client) ListServers(ctx context.Context) (*ServerListResponse, error) {
	var response ServerListResponse

	for start, page := 0, 0; page < flexmetalServersMaxPages; start, page = start+flexmetalServersPageSize, page+1 {
		servers, errResp, err := c.listServersPage(ctx, start)
		if err != nil {
			return nil, err
		}
		if errResp != nil {
			// Pages gathered so far are an incomplete list; handing them back
			// next to the error invites callers to match against them.
			response.Servers = nil
			response.ErrorResponse = errResp

			return &response, nil
		}

		response.Servers = append(response.Servers, servers...)

		// A page smaller than the requested size means we reached the end.
		if len(servers) < flexmetalServersPageSize {
			return &response, nil
		}
	}

	// Never hand back a list that is silently incomplete: callers match against
	// it, and a missing server would read as a server that does not exist. An
	// API ignoring the RANGED-DATA header lands here too, with a list of
	// duplicates.
	return nil, fmt.Errorf("list flexmetal servers did not complete within %d pages of %d",
		flexmetalServersMaxPages, flexmetalServersPageSize)
}

// listServersPage fetches a single page of servers starting at the given
// offset. It returns an *ErrorResponse when the API responds with status >= 400.
func (c *Client) listServersPage(ctx context.Context, start int) ([]Server, *ErrorResponse, error) {
	headers := map[string]string{
		"RANGED-DATA": fmt.Sprintf("start=%d,results=%d", start, flexmetalServersPageSize),
	}

	resp, err := c.callAPIWithHeaders(ctx, http.MethodGet, flexMetalEndpoint, "servers", nil, nil, headers)
	if err != nil {
		return nil, nil, fmt.Errorf("error on calling list flexmetal servers api: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		return nil, decodeErrResponse(resp), nil
	}

	var servers []Server
	if err := json.NewDecoder(resp.Body).Decode(&servers); err != nil {
		return nil, nil, fmt.Errorf("error decoding response: %w", err)
	}

	return servers, nil, nil
}

func (c *Client) GetServer(ctx context.Context, id string) (*ServerResponse, error) {
	resp, err := c.callAPI(ctx, http.MethodGet, flexMetalEndpoint, fmt.Sprintf("servers/%s", id), nil, nil)
	if err != nil {
		return nil, fmt.Errorf("error on calling get flexmetal server api: %w", err)
	}
	defer resp.Body.Close()

	var response ServerResponse

	if resp.StatusCode >= 400 {
		response.ErrorResponse = decodeErrResponse(resp)
		return &response, nil
	}

	var serverResp []Server
	dec := json.NewDecoder(resp.Body)
	if err := dec.Decode(&serverResp); err != nil {
		return nil, fmt.Errorf("error decoding response: %w", err)
	}

	if len(serverResp) == 0 {
		return nil, fmt.Errorf("unexpected empty response")
	}

	response.Server = &serverResp[0]

	return &response, nil
}

func (c *Client) DeleteServer(ctx context.Context, id string) (*ServerResponse, error) {
	resp, err := c.callAPI(ctx, http.MethodDelete, flexMetalEndpoint, fmt.Sprintf("servers/%s", id), nil, nil)
	if err != nil {
		return nil, fmt.Errorf("error calling delete flexmetal server API: %w", err)
	}
	defer resp.Body.Close()

	var response ServerResponse

	if resp.StatusCode >= 400 {
		response.ErrorResponse = decodeErrResponse(resp)
		return &response, nil
	}

	var serverResp []Server
	dec := json.NewDecoder(resp.Body)
	if err := dec.Decode(&serverResp); err != nil {
		return nil, fmt.Errorf("error decoding response: %w", err)
	}

	if len(serverResp) == 0 {
		return nil, fmt.Errorf("unexpected empty response")
	}

	response.Server = &serverResp[0]

	return &response, nil
}

func (c *Client) ReinstallOs(ctx context.Context, serverID string, req PatchServerReq) (*ServerResponse, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("error marshalling request: %w", err)
	}

	resp, err := c.callAPI(ctx, http.MethodPatch, flexMetalEndpoint, fmt.Sprintf("servers/%s", serverID), body, nil)
	if err != nil {
		return nil, fmt.Errorf("error calling reinstall flexmetal server API: %w", err)
	}
	defer resp.Body.Close()

	var response ServerResponse
	if resp.StatusCode >= 400 {
		response.ErrorResponse = decodeErrResponse(resp)
		return &response, nil
	}

	var serverResp []Server
	dec := json.NewDecoder(resp.Body)
	if err := dec.Decode(&serverResp); err != nil {
		return nil, fmt.Errorf("error decoding response: %w", err)
	}

	if len(serverResp) == 0 {
		return nil, fmt.Errorf("unexpected empty response")
	}

	response.Server = &serverResp[0]

	return &response, nil
}

func (c *Client) GetOperationStatus(ctx context.Context, serverID string) (*OperationStatusResponse, error) {
	resp, err := c.callAPI(ctx, http.MethodGet, flexMetalEndpoint, fmt.Sprintf("servers/%s/commands", serverID), nil, map[string]string{"type": "update-server"})
	if err != nil {
		return nil, fmt.Errorf("error calling get flexmetal server operation API: %w", err)
	}
	defer resp.Body.Close()

	var response OperationStatusResponse
	if resp.StatusCode >= 400 {
		response.ErrorResponse = decodeErrResponse(resp)
		return &response, nil
	}

	var commands []Command
	dec := json.NewDecoder(resp.Body)
	err = dec.Decode(&commands)
	if err != nil {
		panic(err)
	}

	var firstStatus Command
	if len(commands) > 0 {
		firstStatus = commands[0]
		tflog.Debug(ctx, fmt.Sprintf("First operation status:\n%+v\n", firstStatus))
	}

	response.Command = &firstStatus
	return &response, nil
}

func (c *Client) AddTagToServer(ctx context.Context, serverID, tag string) (*ServerResponse, error) {
	resp, err := c.callAPI(ctx, http.MethodPost, flexMetalEndpoint, fmt.Sprintf("servers/%s/tag/%s", serverID, tag), nil, nil)
	if err != nil {
		return nil, fmt.Errorf("error calling delete flexmetal server API: %w", err)
	}
	defer resp.Body.Close()

	var response ServerResponse
	if resp.StatusCode >= 400 {
		response.ErrorResponse = decodeErrResponse(resp)
		return &response, nil
	}

	var serverResp []Server
	dec := json.NewDecoder(resp.Body)
	if err := dec.Decode(&serverResp); err != nil {
		return nil, fmt.Errorf("error decoding response: %w", err)
	}

	if len(serverResp) == 0 {
		return nil, fmt.Errorf("unexpected empty response")
	}

	response.Server = &serverResp[0]

	return &response, nil
}

func (c *Client) DeleteTagFromServer(ctx context.Context, serverID, tag string) (*ServerResponse, error) {
	resp, err := c.callAPI(ctx, http.MethodDelete, flexMetalEndpoint, fmt.Sprintf("servers/%s/tag/%s", serverID, tag), nil, nil)
	if err != nil {
		return nil, fmt.Errorf("error calling delete flexmetal server API: %w", err)
	}
	defer resp.Body.Close()

	var response ServerResponse
	if resp.StatusCode >= 400 {
		response.ErrorResponse = decodeErrResponse(resp)
		return &response, nil
	}

	var serverResp []Server
	dec := json.NewDecoder(resp.Body)
	if err := dec.Decode(&serverResp); err != nil {
		return nil, fmt.Errorf("error decoding response: %w", err)
	}

	if len(serverResp) == 0 {
		return nil, fmt.Errorf("unexpected empty response")
	}

	response.Server = &serverResp[0]

	return &response, nil
}

func decodeErrResponse(resp *http.Response) *ErrorResponse {
	var errResponse ErrorResponse
	dec := json.NewDecoder(resp.Body)
	if err := dec.Decode(&errResponse); err != nil {
		// if we cannot decode, it means response format is different, so we compute custom ErrorResponse with status code
		errResponse = ErrorResponse{
			ErrorMessage: fmt.Sprintf("Received %d status code.", resp.StatusCode),
		}
	}

	errResponse.StatusCode = resp.StatusCode

	return &errResponse
}
