package one_api

import (
	"context"
	"net/http"
	"testing"
)

const testFlexvmNodeJSON = `{
	"id": "01a1d491-9673-706d-97f2-245d96a5e730",
	"name": "pve-node-frmtl1-814940-33",
	"serial": "3W3DN83",
	"status": "failed",
	"contract_id": "C-123",
	"failure_reason": "contract quota exhausted",
	"cloud": {"id": "cloud-1"}
}`

func TestFlexvmCreateNodeWithoutContractSendsNoBody(t *testing.T) {
	c, got := placementGroupTestClient(t, http.StatusCreated, testFlexvmNodeJSON)

	if _, err := c.FlexvmCreateNode(context.Background(), "cloud-1", FlexvmCreateNodeReq{}); err != nil {
		t.Fatalf("FlexvmCreateNode: %v", err)
	}

	if got.method != http.MethodPost || got.path != "/v3/flexVM/clouds/cloud-1/nodes" {
		t.Errorf("request = %s %s", got.method, got.path)
	}
	if got.body != "" {
		t.Errorf("body = %q, want empty", got.body)
	}
}

func TestFlexvmCreateNodeWithContractSendsContractID(t *testing.T) {
	c, got := placementGroupTestClient(t, http.StatusCreated, testFlexvmNodeJSON)
	contract := "C-123"

	if _, err := c.FlexvmCreateNode(context.Background(), "cloud-1", FlexvmCreateNodeReq{ContractID: &contract}); err != nil {
		t.Fatalf("FlexvmCreateNode: %v", err)
	}

	if got.body != `{"contract_id":"C-123"}` {
		t.Errorf("body = %q", got.body)
	}
}

func TestFlexvmGetNodeReadsContractAndFailureReason(t *testing.T) {
	c, _ := placementGroupTestClient(t, http.StatusOK, testFlexvmNodeJSON)

	resp, err := c.FlexvmGetNode(context.Background(), "cloud-1", "node-1")
	if err != nil {
		t.Fatalf("FlexvmGetNode: %v", err)
	}

	n := resp.Node
	if n.ContractID == nil || *n.ContractID != "C-123" {
		t.Errorf("ContractID = %v", n.ContractID)
	}
	if n.FailureReason == nil || *n.FailureReason != "contract quota exhausted" {
		t.Errorf("FailureReason = %v", n.FailureReason)
	}
}

func TestFlexvmGetNodeOnDemandHasNoContract(t *testing.T) {
	c, _ := placementGroupTestClient(t, http.StatusOK,
		`{"id": "n", "name": "x", "serial": "s", "status": "running", "contract_id": null, "failure_reason": null}`)

	resp, err := c.FlexvmGetNode(context.Background(), "cloud-1", "n")
	if err != nil {
		t.Fatalf("FlexvmGetNode: %v", err)
	}

	if resp.Node.ContractID != nil || resp.Node.FailureReason != nil {
		t.Errorf("ContractID = %v, FailureReason = %v, want nil", resp.Node.ContractID, resp.Node.FailureReason)
	}
}
