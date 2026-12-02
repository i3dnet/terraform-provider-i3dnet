resource "i3dnet_flexkube_cluster" "example" {
  name     = "game-eu"
  location = "EU: Rotterdam"

  node_pools = {
    cp = {
      role          = "control-plane"
      instance_type = "bm7.std.8"
      replicas      = 3
      min           = 3
      max           = 3
    }
    game = {
      role          = "worker"
      instance_type = "bm9.hmm.32"
      min           = 2
      max           = 10
      labels = {
        "workload" = "game-servers"
      }
    }
  }

  # FlexKube upgrades the cluster inside this window, within the patch track.
  # The pins (talos_version, kubernetes_version) follow; the plan stays empty.
  upgrade_policy = "automatic"
  track          = "patch"
  maintenance_window = {
    days             = ["tue", "wed"]
    start            = "03:00"
    duration_minutes = 240
    timezone         = "Europe/Amsterdam"
  }

  public_ports = [
    { port = 7000, end_port = 7999, protocol = "UDP" },
  ]
}

# To choose versions yourself, switch to manual and raise one floor per apply:
#
#   upgrade_policy    = "manual"
#   min_talos_version = "v1.11.2"
