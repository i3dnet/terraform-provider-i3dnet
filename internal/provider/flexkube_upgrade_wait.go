package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"terraform-provider-i3dnet/internal/flexkube_api"

	"github.com/hashicorp/terraform-plugin-log/tflog"
)

// waitForUpgrade polls the cluster status until component runs version. The
// API has no operation resource for an upgrade, and the status upgrade block
// is cached for up to 15 minutes, so a just-requested upgrade can still read
// as the old version with phase done. Only the requested version with phase
// done counts as finished, so a stale answer keeps the wait going instead of
// ending it. A failed or reverting rollout is an error; a 503 or lost response
// is polled through; the update timeout bounds the wait.
func (r *flexkubeClusterResource) waitForUpgrade(ctx context.Context, id string, component flexkube_api.CreateClusterUpgradeRequestComponent, version string) error {
	want, err := parseVersion(version)
	if err != nil {
		return err
	}
	schedule := r.poll()
	last := "no status read yet"
	timedOut := func(err error) error {
		return fmt.Errorf("timed out waiting for the %s upgrade to %s; last seen: %s. "+
			"The upgrade was accepted and continues: follow it with i3dnet_flexkube_cluster_status. "+
			"The status can lag up to 15 minutes, so raise the update timeout for large clusters: %w", component, version, last, err)
	}
	for {
		st, err := flexkube_api.Do[flexkube_api.ClusterStatus](r.client.GetClusterStatus(ctx, id))
		switch {
		case ctx.Err() != nil:
			return timedOut(ctx.Err())
		case errors.Is(err, flexkube_api.ErrNoResponse),
			flexkube_api.IsStatus(err, http.StatusServiceUnavailable):
			last = "the status endpoint is unavailable"
		case err != nil:
			return err
		case st.Body.Upgrade == nil:
			last = "no upgrade status reported yet"
		default:
			c := st.Body.Upgrade.Talos
			if component == flexkube_api.Kubernetes {
				c = st.Body.Upgrade.Kubernetes
			}
			last = fmt.Sprintf("phase %s, running %s", c.Phase, c.CurrentVersion)
			switch c.Phase {
			case flexkube_api.ClusterStatusUpgradeComponentPhaseFailed, flexkube_api.ClusterStatusUpgradeComponentPhaseReverting:
				msg := ""
				if c.Error != nil {
					msg = ": " + *c.Error
				}
				return fmt.Errorf("the %s upgrade to %s %s%s", component, version, c.Phase, msg)
			case flexkube_api.ClusterStatusUpgradeComponentPhaseDone:
				if cur, err := parseVersion(c.CurrentVersion); err == nil && cur.Equal(want) {
					return nil
				}
			}
			tflog.Debug(ctx, "waiting for FlexKube upgrade", map[string]any{"id": id, "component": component, "last": last})
		}
		if err := sleepCtx(ctx, schedule.next()); err != nil {
			return timedOut(err)
		}
	}
}
