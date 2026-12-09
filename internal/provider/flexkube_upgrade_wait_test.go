package provider

import (
	"context"
	"strings"
	"testing"
	"time"

	"terraform-provider-i3dnet/internal/flexkube_api"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
)

// Raising a floor waits until the status reports the new version. The fake
// keeps the old version for 3 reads after the request; only an update that
// waits uses them up before the data source reads, in the same apply, the new
// version.
func TestFlexkubeClusterUpgradeWaits(t *testing.T) {
	f := newFakeFlexkube(t)
	saved := flexkubeDefaultPoll
	flexkubeDefaultPoll = func() *pollSchedule { return newFixedPoll(time.Millisecond) }
	t.Cleanup(func() { flexkubeDefaultPoll = saved })
	status := `
data "i3dnet_flexkube_cluster_status" "s" {
  cluster_id = i3dnet_flexkube_cluster.test.id
}
`
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: flexkubeConfig(f, `upgrade_policy = "manual"
  min_talos_version = "v1.10.3"`, "") + status},
			{
				PreConfig: func() { f.upgradeLag = 3 },
				Config: flexkubeConfig(f, `upgrade_policy = "manual"
  min_talos_version = "v1.10.5"`, "") + status,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(flexkubeAddr, "talos_version", "v1.10.5"),
					resource.TestCheckResourceAttr("data.i3dnet_flexkube_cluster_status.s", "talos.current_version", "v1.10.5"),
					resource.TestCheckResourceAttr("data.i3dnet_flexkube_cluster_status.s", "talos.phase", "done"),
				),
			},
		},
	})
}

func TestFlexkubeWaitForUpgrade(t *testing.T) {
	f := newFakeFlexkube(t)
	api, err := flexkube_api.NewAPI("test-key", f.srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	r := &flexkubeClusterResource{client: api, poll: func() *pollSchedule { return newFixedPoll(time.Millisecond) }}
	ctx := context.Background()
	created, err := flexkube_api.Do[flexkube_api.Cluster](api.CreateCluster(ctx, nil, flexkube_api.CreateClusterRequest{Name: "x", Location: "EU: Rotterdam"}))
	if err != nil {
		t.Fatal(err)
	}
	id := created.Body.Id
	f.mutate(id, func(c *flexkube_api.Cluster) { c.UpgradePolicy = flexkube_api.UpgradePolicyManual })

	t.Run("stale status and 503s keep it waiting", func(t *testing.T) {
		f.upgradeLag, f.statusUnavailable = 3, 2
		if _, err := r.upgrade(ctx, id, flexkube_api.Talos, "v1.10.4"); err != nil {
			t.Fatal(err)
		}
		start := f.statusReads
		if err := r.waitForUpgrade(ctx, id, flexkube_api.Talos, "1.10.4"); err != nil {
			t.Fatalf("waitForUpgrade: %v", err)
		}
		if got := f.statusReads - start; got < 6 {
			t.Errorf("status reads = %d, want >= 6 (2 unavailable, 3 stale, 1 done)", got)
		}
	})

	t.Run("a failed rollout is an error", func(t *testing.T) {
		f.upgradeLag, f.upgradeFails = 0, true
		if _, err := r.upgrade(ctx, id, flexkube_api.Talos, "v1.10.5"); err != nil {
			t.Fatal(err)
		}
		err := r.waitForUpgrade(ctx, id, flexkube_api.Talos, "v1.10.5")
		if err == nil || !strings.Contains(err.Error(), "failed: rollout broke") {
			t.Fatalf("waitForUpgrade = %v, want the failed phase with Omni's error", err)
		}
	})

	t.Run("times out with what it last saw", func(t *testing.T) {
		f.upgradeFails, f.upgradeLag = false, 1_000_000
		if _, err := r.upgrade(ctx, id, flexkube_api.Talos, "v1.10.6"); err != nil {
			t.Fatal(err)
		}
		tctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
		defer cancel()
		err := r.waitForUpgrade(tctx, id, flexkube_api.Talos, "v1.10.6")
		if err == nil || !strings.Contains(err.Error(), "timed out") || !strings.Contains(err.Error(), "phase upgrading") {
			t.Fatalf("waitForUpgrade = %v, want a timeout naming the last phase", err)
		}
	})
}
