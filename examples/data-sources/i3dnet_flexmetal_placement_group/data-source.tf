# Look up a placement group that is not managed by this configuration, and create a server into it.
data "i3dnet_flexmetal_placement_group" "workers" {
  id = "01a1d491-9673-706d-97f2-245d96a5e729"
}

resource "i3dnet_flexmetal_server" "worker" {
  name               = "worker-extra"
  location           = "EU: Rotterdam"
  instance_type      = "bm7.std.8"
  placement_group_id = data.i3dnet_flexmetal_placement_group.workers.id
  os = {
    slug = "ubuntu-2404-lts"
  }
  ssh_key = ["<YOUR-PUBLIC-SSH-KEY>"]
}
