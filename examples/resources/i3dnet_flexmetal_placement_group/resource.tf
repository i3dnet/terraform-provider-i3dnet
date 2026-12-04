# Spread three workers over at least three racks, so one rack failing takes down one worker at most.
resource "i3dnet_flexmetal_placement_group" "workers" {
  name      = "workers"
  strategy  = "spread"
  min_racks = 3
}

resource "i3dnet_flexmetal_server" "worker" {
  count              = 3
  name               = "worker-${count.index}"
  location           = "EU: Rotterdam"
  instance_type      = "bm7.std.8"
  placement_group_id = i3dnet_flexmetal_placement_group.workers.id
  os = {
    slug = "ubuntu-2404-lts"
  }
  ssh_key = ["<YOUR-PUBLIC-SSH-KEY>"]
}

# Keep database servers together in one rack. With strict = false, a server goes to another rack when the group's
# rack has no free server, instead of failing.
resource "i3dnet_flexmetal_placement_group" "db" {
  name     = "db"
  strategy = "cluster"
  strict   = false
}

resource "i3dnet_flexmetal_server" "db" {
  count              = 2
  name               = "db-${count.index}"
  location           = "EU: Rotterdam"
  instance_type      = "bm7.std.8"
  placement_group_id = i3dnet_flexmetal_placement_group.db.id
  os = {
    slug = "ubuntu-2404-lts"
  }
  ssh_key = ["<YOUR-PUBLIC-SSH-KEY>"]
}

# The rack of each server, e.g. as a Kubernetes topology label.
output "worker_racks" {
  value = i3dnet_flexmetal_server.worker[*].rack
}
