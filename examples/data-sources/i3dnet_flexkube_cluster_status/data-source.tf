data "i3dnet_flexkube_cluster_status" "example" {
  cluster_id = i3dnet_flexkube_cluster.example.id
}

# Machines and nodes are read live from the cluster.
output "game_pool" {
  value = {
    ready   = data.i3dnet_flexkube_cluster_status.example.node_pools["game"].machines_healthy
    total   = data.i3dnet_flexkube_cluster_status.example.node_pools["game"].machines_total
    settled = data.i3dnet_flexkube_cluster_status.example.node_pools["game"].machines_healthy == i3dnet_flexkube_cluster.example.node_pools["game"].replicas
    nodes   = data.i3dnet_flexkube_cluster_status.example.node_pools["game"].nodes[*].stage
  }
}

# Why an upgrade is not running, e.g. "outside-window". Can lag up to 15 minutes.
output "talos_upgrade" {
  value = {
    running = data.i3dnet_flexkube_cluster_status.example.talos.current_version
    next    = data.i3dnet_flexkube_cluster_status.example.talos.target_version
    held    = data.i3dnet_flexkube_cluster_status.example.talos.held_reason
  }
}
