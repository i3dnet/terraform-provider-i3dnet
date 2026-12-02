package provider

import (
	"context"
	"strings"
	"testing"
	"time"

	"terraform-provider-i3dnet/internal/flexkube_api"

	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
)

// A manual scale-up waits for /status to show the new size, and the status
// data source then reports it per pool.
func TestFlexkubeClusterScaleWaits(t *testing.T) {
	f := newFakeFlexkube(t)
	status := `
data "i3dnet_flexkube_cluster_status" "s" {
  cluster_id = i3dnet_flexkube_cluster.test.id
}
`
	workers := func(replicas string) string {
		return `role = "worker"
      instance_type = "bm7.std.8"
      min = 1
      max = 3
      replicas = ` + replicas
	}
	saved := flexkubeDefaultPoll
	flexkubeDefaultPoll = func() *pollSchedule { return newFixedPoll(time.Millisecond) }
	t.Cleanup(func() { flexkubeDefaultPoll = saved })

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: flexkubeConfig(f, "", workers("1")) + status,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("data.i3dnet_flexkube_cluster_status.s", "node_pools.workers.machines_total", "1"),
					resource.TestCheckResourceAttr("data.i3dnet_flexkube_cluster_status.s", "node_pools.workers.nodes.0.stage", "running"),
					resource.TestCheckResourceAttr("data.i3dnet_flexkube_cluster_status.s", "node_pools.workers.bound_by", "none"),
					resource.TestCheckResourceAttr("data.i3dnet_flexkube_cluster_status.s", "control_plane.machines_healthy", "1"),
				),
			},
			{
				// /status keeps the old size for 3 reads after the PATCH. Only an
				// update that waits uses them up before the data source reads, in
				// the same apply, the new size.
				PreConfig: func() { f.statusLag = 3 },
				Config:    flexkubeConfig(f, "", workers("2")) + status,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(flexkubeAddr, "node_pools.workers.replicas", "2"),
					resource.TestCheckResourceAttr("data.i3dnet_flexkube_cluster_status.s", "node_pools.workers.machines_total", "2"),
					resource.TestCheckResourceAttr("data.i3dnet_flexkube_cluster_status.s", "node_pools.workers.machines_healthy", "2"),
				),
			},
		},
	})
}

func TestFlexkubeWaitForPools(t *testing.T) {
	f := newFakeFlexkube(t)
	api, err := flexkube_api.NewAPI("test-key", f.srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	r := &flexkubeClusterResource{client: api, poll: func() *pollSchedule { return newFixedPoll(time.Millisecond) }}
	ctx := context.Background()

	created, err := flexkube_api.Do[flexkube_api.Cluster](api.CreateCluster(ctx, nil, flexkube_api.CreateClusterRequest{
		Name: "x", Location: "EU: Rotterdam",
		NodePools: []flexkube_api.CreateNodePool{{Name: "workers", Role: flexkube_api.CreateNodePoolRoleWorker, InstanceType: "bm7.std.8", Replicas: 1, Min: 1, Max: 3}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	id := created.Body.Id
	resize := func(n int) {
		f.mutate(id, func(c *flexkube_api.Cluster) { c.NodePools[0].Replicas = n })
		f.mu.Lock()
		f.clusters[id].lag = f.statusLag
		f.mu.Unlock()
	}

	t.Run("converges through lag and 503s", func(t *testing.T) {
		f.statusLag, f.statusUnavailable = 3, 2
		resize(2)
		start := f.statusReads
		if err := r.waitForPools(ctx, id, map[string]int{"workers": 2}); err != nil {
			t.Fatalf("waitForPools: %v", err)
		}
		if got := f.statusReads - start; got < 6 {
			t.Errorf("status reads = %d, want >= 6 (2 unavailable, 3 lagging, 1 settled)", got)
		}
	})

	t.Run("scale-down waits for removal", func(t *testing.T) {
		f.statusLag, f.statusUnavailable = 2, 0
		resize(1)
		if err := r.waitForPools(ctx, id, map[string]int{"workers": 1}); err != nil {
			t.Fatalf("waitForPools: %v", err)
		}
	})

	t.Run("times out with what it last saw", func(t *testing.T) {
		f.poolsStuck = true
		resize(3)
		tctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
		defer cancel()
		err := r.waitForPools(tctx, id, map[string]int{"workers": 3})
		if err == nil || !strings.Contains(err.Error(), "timed out") || !strings.Contains(err.Error(), "pool workers 1/1 ready of 3 wanted") {
			t.Fatalf("waitForPools = %v, want a timeout naming the pool's last size", err)
		}
	})
}

func TestResizedPools(t *testing.T) {
	pool := func(n int64) flexkubeNodePoolModel { return flexkubeNodePoolModel{Replicas: types.Int64Value(n)} }
	state := map[string]flexkubeNodePoolModel{"cp": pool(1), "a": pool(1), "b": pool(2)}
	plan := map[string]flexkubeNodePoolModel{"cp": pool(1), "a": pool(3), "b": pool(2)}

	got := resizedPools(plan, state, false)
	if len(got) != 1 || got["a"] != 3 {
		t.Errorf("resizedPools = %v, want only a -> 3", got)
	}
	if got := resizedPools(plan, state, true); len(got) != 0 {
		t.Errorf("resizedPools under autoscaled = %v, want none", got)
	}
}
