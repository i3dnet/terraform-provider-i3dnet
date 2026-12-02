# The public IPs FlexKube reserved for LoadBalancer Services.
output "loadbalancer_ips" {
  value = [for a in data.i3dnet_flexkube_cluster_status.game.load_balancer.addresses : a.address]
}

# Node IPs come from the cluster itself. Listing nodes needs the admin
# kubeconfig: the readonly one is not allowed to.
data "kubernetes_nodes" "all" {}

output "node_ips" {
  value = {
    for n in data.kubernetes_nodes.all.nodes :
    n.metadata[0].name => [for a in n.status[0].addresses : a.address if a.type == "InternalIP"]
  }
}
