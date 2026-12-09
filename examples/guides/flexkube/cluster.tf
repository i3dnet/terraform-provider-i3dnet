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
