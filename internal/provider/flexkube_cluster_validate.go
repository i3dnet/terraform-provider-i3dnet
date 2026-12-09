package provider

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
)

// maxPublicPortSpan is the widest range the API accepts in one public_ports entry.
const maxPublicPortSpan = 1024

// publicPortModels returns the configured public ports, or nil while the set is
// null or unknown.
func (m *flexkubeClusterModel) publicPortModels(ctx context.Context, diags *diag.Diagnostics) []flexkubePublicPortModel {
	if m.PublicPorts.IsNull() || m.PublicPorts.IsUnknown() {
		return nil
	}
	var ports []flexkubePublicPortModel
	diags.Append(m.PublicPorts.ElementsAs(ctx, &ports, false)...)
	return ports
}

// validatePublicPorts applies the API's range rules: end_port at or above port,
// at most maxPublicPortSpan ports per entry, and no port declared twice on one
// protocol. Entries with unknown values are skipped.
func validatePublicPorts(ports []flexkubePublicPortModel, diags *diag.Diagnostics) {
	type span struct {
		lo, hi   int64
		protocol string
	}
	var spans []span
	for _, p := range ports {
		if p.Port.IsUnknown() || p.EndPort.IsUnknown() || p.Protocol.IsUnknown() {
			continue
		}
		lo, hi := p.Port.ValueInt64(), p.Port.ValueInt64()
		if !p.EndPort.IsNull() {
			hi = p.EndPort.ValueInt64()
			if hi < lo {
				diags.AddAttributeError(path.Root("public_ports"), "Invalid port range",
					fmt.Sprintf("end_port (%d) is below port (%d).", hi, lo))
				continue
			}
			if hi-lo+1 > maxPublicPortSpan {
				diags.AddAttributeError(path.Root("public_ports"), "Port range too wide",
					fmt.Sprintf("%d-%d spans %d ports; one entry may span at most %d. Split the range.", lo, hi, hi-lo+1, maxPublicPortSpan))
				continue
			}
		}
		s := span{lo, hi, p.Protocol.ValueString()}
		for _, o := range spans {
			if o.protocol == s.protocol && s.lo <= o.hi && o.lo <= s.hi {
				diags.AddAttributeError(path.Root("public_ports"), "Overlapping public ports",
					fmt.Sprintf("%s %d-%d overlaps %s %d-%d: declare each port once per protocol.", s.protocol, s.lo, s.hi, o.protocol, o.lo, o.hi))
				break
			}
		}
		spans = append(spans, s)
	}
}

// validateControlPlaneCounts applies the API's control-plane shape: a fixed,
// odd size of at least 1 (etcd quorum), with replicas, when set, equal to it.
func validateControlPlaneCounts(name string, p flexkubeNodePoolModel, diags *diag.Diagnostics) {
	if p.Min.IsUnknown() || p.Max.IsUnknown() {
		return
	}
	lo, hi := p.Min.ValueInt64(), p.Max.ValueInt64()
	if lo != hi {
		diags.AddAttributeError(poolPath(name, "max"), "Control-plane pool has a fixed size",
			fmt.Sprintf("min (%d) and max (%d) of the control-plane pool must be equal.", lo, hi))
	}
	if lo < 1 || lo%2 == 0 {
		diags.AddAttributeError(poolPath(name, "min"), "Control-plane size must be odd",
			fmt.Sprintf("min is %d; the control-plane pool needs an odd size of at least 1 (1, 3, 5, ...) for etcd quorum.", lo))
	}
	if !p.Replicas.IsNull() && !p.Replicas.IsUnknown() && p.Replicas.ValueInt64() != lo {
		diags.AddAttributeError(poolPath(name, "replicas"), "Control-plane replicas must equal min",
			fmt.Sprintf("replicas (%d) must equal min (%d) on the control-plane pool. Omit replicas to take min.", p.Replicas.ValueInt64(), lo))
	}
}
