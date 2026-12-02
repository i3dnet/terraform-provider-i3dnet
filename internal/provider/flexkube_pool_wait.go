package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"terraform-provider-i3dnet/internal/flexkube_api"

	"github.com/hashicorp/terraform-plugin-log/tflog"
)

// resizedPools returns each pool whose planned replicas differ from state, with
// the count it is moving to. Under autoscaled the autoscaler owns the count and
// nothing waits on it.
func resizedPools(plan, state map[string]flexkubeNodePoolModel, autoscaled bool) map[string]int {
	if autoscaled {
		return nil
	}
	out := map[string]int{}
	for name, p := range plan {
		s, ok := state[name]
		if !ok || p.Replicas.IsUnknown() || p.Replicas.IsNull() || p.Replicas.Equal(s.Replicas) {
			continue
		}
		out[name] = int(p.Replicas.ValueInt64())
	}
	return out
}

// waitForPools polls the cluster status until every pool in want holds exactly
// that many machines, all of them Ready: on a scale-up the new nodes have
// joined, on a scale-down the removed ones are gone. Status reads Omni live, so
// a 503 (Omni unreachable) or a lost response is polled through; the update
// timeout bounds the wait.
func (r *flexkubeClusterResource) waitForPools(ctx context.Context, id string, want map[string]int) error {
	if len(want) == 0 {
		return nil
	}
	schedule := r.poll()
	last := "no status read yet"
	timedOut := func(err error) error {
		return fmt.Errorf("timed out waiting for the node pools to reach their replicas; last seen: %s. "+
			"The change was accepted and continues: check i3dnet_flexkube_cluster_status, then run terraform apply again: %w", last, err)
	}
	for {
		st, err := flexkube_api.Do[flexkube_api.ClusterStatus](r.client.GetClusterStatus(ctx, id))
		switch {
		case ctx.Err() != nil:
			return timedOut(ctx.Err())
		case errors.Is(err, flexkube_api.ErrNoResponse),
			flexkube_api.IsStatus(err, http.StatusServiceUnavailable):
			last = "the status endpoint is unavailable (Omni unreachable)"
		case err != nil:
			return err
		default:
			var pending []string
			pending, last = poolsPending(st.Body.NodePools, want)
			if len(pending) == 0 {
				return nil
			}
			tflog.Debug(ctx, "waiting for FlexKube node pools", map[string]any{"id": id, "pending": last})
		}
		if err := sleepCtx(ctx, schedule.next()); err != nil {
			return timedOut(err)
		}
	}
}

// poolsPending lists the pools in want that are not yet at their count, and a
// summary of what each looks like now.
func poolsPending(pools []flexkube_api.ClusterStatusNodePool, want map[string]int) ([]string, string) {
	var pending, summary []string
	for _, name := range sortedKeys(want) {
		n := want[name]
		i := slices.IndexFunc(pools, func(p flexkube_api.ClusterStatusNodePool) bool { return p.Name == name })
		if i < 0 {
			pending = append(pending, name)
			summary = append(summary, fmt.Sprintf("pool %s not reported yet", name))
			continue
		}
		p := pools[i]
		if p.Machines.Total == n && p.Machines.Healthy == n {
			continue
		}
		pending = append(pending, name)
		var stages []string
		for _, node := range p.Nodes {
			stages = append(stages, fmt.Sprintf("%s=%s", node.Name, node.Stage))
		}
		summary = append(summary, fmt.Sprintf("pool %s %d/%d ready of %d wanted [%s]",
			name, p.Machines.Healthy, p.Machines.Total, n, strings.Join(stages, " ")))
	}
	return pending, strings.Join(summary, "; ")
}
