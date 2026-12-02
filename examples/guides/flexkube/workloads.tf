# Fetched on every plan and apply, never stored in state. The token in it is
# short-lived, so Terraform always works with a fresh one.
ephemeral "i3dnet_flexkube_kubeconfig" "game" {
  cluster_id = i3dnet_flexkube_cluster.game.id
}

locals {
  kubeconfig = yamldecode(ephemeral.i3dnet_flexkube_kubeconfig.game.kubeconfig)
}

provider "kubernetes" {
  host  = local.kubeconfig.clusters[0].cluster.server
  token = local.kubeconfig.users[0].user.token
}

resource "kubernetes_namespace_v1" "game_servers" {
  metadata {
    name = "game-servers"
  }
}
