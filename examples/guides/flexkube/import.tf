# Bring a cluster created in the console under Terraform. Write its
# configuration to match, then plan: the plan must show no change to the
# cluster before you apply.
import {
  to = i3dnet_flexkube_cluster.game
  id = "3f2a5c1e-8b7d-4e2a-9c1f-0a1b2c3d4e5f"
}
