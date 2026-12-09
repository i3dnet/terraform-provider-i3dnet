data "i3dnet_flexvm_cloud" "my-cloud" {
  id = "019256ab-1554-73a7-b091-f024b0a724ea"
}

# Provision a bare metal Node in an existing FlexVM Cloud. The Node inherits the
# Cloud's instance type and location, so cloud_id is the only required input.
resource "i3dnet_flexvm_node" "my-node" {
  cloud_id = data.i3dnet_flexvm_cloud.my-cloud.id
}

# Bill the Node to a FlexMetal contract instead of on demand. It then uses the
# contract's committed quota and fails if that quota is used up.
resource "i3dnet_flexvm_node" "contract-node" {
  cloud_id    = data.i3dnet_flexvm_cloud.my-cloud.id
  contract_id = "C-123"
}
