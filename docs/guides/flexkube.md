---
page_title: "Managing FlexKube clusters with Terraform"
subcategory: ""
description: |-
  Create a FlexKube cluster, deploy into it, scale it, upgrade it and import an existing one.
---

# Managing FlexKube clusters with Terraform

FlexKube runs Kubernetes clusters on i3D.net bare metal. This guide shows how to manage one with Terraform for its whole life: create it, deploy workloads into it, scale it, upgrade it, and bring an existing cluster under Terraform.

## Before you start

- An i3D.net API key for an account that has FlexKube enabled. Without it, every call is refused with `403` and code `E040090`.
- A network (VLAN) on the paying account. A cluster without one cannot give a `LoadBalancer` Service an address.
- FlexMetal quota for every pool's `max`, at the cluster's location and instance type. Quota is charged against `max`, not against the servers that run.
- Terraform 1.10 or later to use the kubeconfig: it is an [ephemeral resource](https://developer.hashicorp.com/terraform/language/resources/ephemeral).

## Create a cluster

```terraform
terraform {
  required_version = ">= 1.10"
  required_providers {
    i3dnet = {
      source = "i3dnet/i3dnet"
    }
    kubernetes = {
      source  = "hashicorp/kubernetes"
      version = ">= 2.36"
    }
  }
}

variable "i3dnet_api_key" {
  type      = string
  sensitive = true
}

provider "i3dnet" {
  api_key = var.i3dnet_api_key
}

resource "i3dnet_flexkube_cluster" "game" {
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

  maintenance_window = {
    days             = ["tue", "wed"]
    start            = "03:00"
    duration_minutes = 240
    timezone         = "Europe/Amsterdam"
  }
}

data "i3dnet_flexkube_cluster_status" "game" {
  cluster_id = i3dnet_flexkube_cluster.game.id
}

output "game_pool" {
  value = {
    ready = data.i3dnet_flexkube_cluster_status.game.node_pools["game"].machines_healthy
    nodes = data.i3dnet_flexkube_cluster_status.game.node_pools["game"].nodes[*].name
  }
}

output "cluster_id" {
  value = i3dnet_flexkube_cluster.game.id
}
```

A cluster needs:

- exactly one `control-plane` pool, of a fixed, odd size (`min = max`, for example 1 or 3);
- at least one `worker` pool that starts with one node or more.

The provider checks these rules when it plans, so a refused configuration costs a `plan`, not an `apply`.

`terraform apply` returns when the cluster is ready to use, usually after 10 to 15 minutes. If provisioning fails, the cluster stays in state marked as tainted, and the next `apply` replaces it.

## Deploy into the cluster

Fetch the kubeconfig with the `i3dnet_flexkube_kubeconfig` ephemeral resource and pass its server and token to the `kubernetes` provider (the `helm` provider takes the same values):

```terraform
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
```

The kubeconfig is fetched on every plan and apply and is never written to the state file. Its token expires after a few hours, so do not copy it out of Terraform for long-running use. Set `readonly = true` for a kubeconfig bound to the built-in `view` role.

## See node and LoadBalancer IPs

The status data source lists the public IPs FlexKube reserved for the cluster's `LoadBalancer` Services, and whether a Service holds each one. Node IPs are not part of the FlexKube API; read them from the cluster with the `kubernetes` provider configured above:

```terraform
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
```

`load_balancer.state` is `exhausted` when no free IP is left for a new Service, in the pool or in your network's prefix.

## Get a kubeconfig for kubectl

Terraform does not write the kubeconfig anywhere, on purpose: the state file is readable by everyone who runs Terraform, and the admin kubeconfig gives full control of the cluster. To use `kubectl`, fetch the kubeconfig from the FlexKube API into a file that only you can read:

```shell
CLUSTER_ID=$(terraform output -raw cluster_id)

(umask 077 && curl --fail --silent --show-error \
  --header "PRIVATE-TOKEN: $I3DNET_API_KEY" \
  --output ~/.kube/flexkube-game-eu.yaml \
  "https://api.i3d.net/flexkube/v1/clusters/$CLUSTER_ID/kubeconfig")

export KUBECONFIG=~/.kube/flexkube-game-eu.yaml
kubectl get nodes
```

Use the path `kubeconfig/readonly` instead of `kubeconfig` for a kubeconfig bound to the built-in `view` role. With it, you can read most workloads, but not nodes or Secrets.

The token in the kubeconfig expires after a few hours. When `kubectl` answers `Unauthorized`, run the `curl` command again. Do not commit the file, and do not keep it in Terraform state or outputs. To give a CI job or another tool cluster access, have it fetch its own kubeconfig the same way when it starts.

The `cluster_id` output comes from your configuration:

```terraform
output "cluster_id" {
  value = i3dnet_flexkube_cluster.game.id
}
```

## Scale a pool

Change `replicas` on a worker pool, or raise its `min` above the current `replicas`. `terraform apply` waits until the pool holds that many Ready nodes; when you scale down, it waits until the removed nodes have left the cluster. A new bare-metal server usually takes 5 to 10 minutes. The wait is bounded by the `update` timeout (60 minutes by default):

```terraform
resource "i3dnet_flexkube_cluster" "game" {
  # ...
  timeouts = {
    update = "45m"
  }
}
```

If the wait times out, the change has still been accepted and continues. The error names each pool's last size and the stage of each node. Check `i3dnet_flexkube_cluster_status`, then run `terraform apply` again.

You can raise `max` but not lower it. Under `scaling_policy = "autoscaled"`, cluster-autoscaler owns worker `replicas`: leave it out of the configuration, and Terraform never changes it.

## Upgrades

FlexKube upgrades clusters by itself, inside the maintenance window. If you set the cluster's version yourself, the next plan after such an upgrade would try to move the cluster back to your older version, and FlexKube refuses downgrades. That is why the version you set is a minimum (`min_talos_version`, `min_kubernetes_version`), and the version the cluster actually runs (`talos_version`, `kubernetes_version`) is reported by FlexKube and never causes a difference in the plan.

With `upgrade_policy = "automatic"` (the default), FlexKube upgrades the cluster inside its `maintenance_window`, as far as `track` allows. The cluster's versions in `talos_version` and `kubernetes_version` follow, and the plan stays empty. Without a `maintenance_window`, the cluster still upgrades automatically, inside i3D.net's default window; set one to choose when.

To choose versions yourself, set `upgrade_policy = "manual"` and raise `min_talos_version` or `min_kubernetes_version`. Raise one per `apply`: FlexKube upgrades one component at a time. The `apply` waits until the cluster runs the new version, and fails if the rollout fails. The status it reads can lag up to 15 minutes behind the cluster, and a rollout reboots every node one at a time, so for a large cluster raise `timeouts.update`. If the wait times out, the upgrade still continues; follow it with the status data source.

Follow an upgrade with the status data source. `held_reason` says why an upgrade is not running, for example `outside-window`:

```terraform
output "talos_upgrade" {
  value = data.i3dnet_flexkube_cluster_status.game.talos
}
```

## Import an existing cluster

```terraform
# Bring a cluster created in the console under Terraform. Write its
# configuration to match, then plan: the plan must show no change to the
# cluster before you apply.
import {
  to = i3dnet_flexkube_cluster.game
  id = "3f2a5c1e-8b7d-4e2a-9c1f-0a1b2c3d4e5f"
}
```

The `min_*_version` floors import as null, so an imported cluster plans no upgrade. If your configuration has a `timeouts` block, the first plan after the import shows it as an in-place change. Applying it only updates the state; nothing is sent to FlexKube.

## Keep Terraform in charge

Once Terraform manages a cluster, make your changes in Terraform:

- A change made in the console (window, track, ports, pool sizes) shows as a difference in the next plan, and `apply` puts the configured value back.
- A cluster deleted outside Terraform leaves the state when Terraform next reads it, and the next `apply` creates a new, empty cluster.
- Some changes are expected and never show as a difference: FlexKube's own upgrades, and the autoscaler's worker counts under `autoscaled`.

Some settings cannot change on an existing cluster: name, location, the set of node pools, and a pool's role, instance type, labels, contract and `allow_scheduling`. Changing one is a plan error, not a replacement, because a replacement loses every workload on the cluster. To recreate a cluster on purpose, run `terraform apply -replace=i3dnet_flexkube_cluster.game`.
