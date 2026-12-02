# Fetched on every plan and apply, never written to state or plan.
# Requires Terraform 1.10+.
ephemeral "i3dnet_flexkube_kubeconfig" "example" {
  cluster_id = i3dnet_flexkube_cluster.example.id
}

locals {
  kubeconfig = yamldecode(ephemeral.i3dnet_flexkube_kubeconfig.example.kubeconfig)
}

provider "kubernetes" {
  host  = local.kubeconfig.clusters[0].cluster.server
  token = local.kubeconfig.users[0].user.token
}

provider "helm" {
  kubernetes = {
    host  = local.kubeconfig.clusters[0].cluster.server
    token = local.kubeconfig.users[0].user.token
  }
}
