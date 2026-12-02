package provider

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"terraform-provider-i3dnet/internal/flexkube_api"
)

// fakeFlexkube is an in-memory FlexKube API: just enough of the contract to
// drive the provider through real plan/apply cycles. Clusters provision and
// delete instantly.
type fakeFlexkube struct {
	t   *testing.T
	srv *httptest.Server

	mu       sync.Mutex
	clusters map[string]*fakeCluster
	nextID   int
	// failNextPatches answers this many PATCHes with 412 first, as when the
	// autoscaler or a scheduled upgrade moved the ETag.
	failNextPatches int
	patches         []map[string]any
	upgrades        []flexkube_api.CreateClusterUpgradeRequest
	apiKeys         []string
	paths           []string

	// dropNextCreateResponse records the next create and then closes the
	// connection without answering, as a lost response would.
	dropNextCreateResponse bool
	// idempotency maps a create's Idempotency-Key to the cluster it made.
	idempotency map[string]string
	creates     int
	// provisioningFails makes /provisioning answer failed.
	provisioningFails bool
	// deletionFails makes /deletion answer failed until the next DELETE.
	deletionFails bool
	deleteCalls   int

	// statusLag is how many /status reads after a PATCH still report the pools'
	// previous sizes, as while servers are delivered or drained.
	statusLag int
	// statusUnavailable answers this many /status reads with 503 first.
	statusUnavailable int
	// poolsStuck keeps /status on the old sizes for good, as when no server comes.
	poolsStuck  bool
	statusReads int

	// upgradeLag is how many /status reads after an upgrade request still
	// report the old version, as while a rollout runs or the cache is stale.
	upgradeLag int
	// upgradeFails makes a requested rollout end in phase failed.
	upgradeFails bool
}

type fakeCluster struct {
	c          flexkube_api.Cluster
	generation int
	deleted    bool
	// observed is each worker pool's size as /status reports it, and lag the
	// reads left before it catches up with the pools' replicas.
	observed map[string]int
	lag      int
	// running is each component's version as /status reports it, and
	// upgradeLag the reads left before it catches up with the pin.
	running    map[flexkube_api.CreateClusterUpgradeRequestComponent]string
	upgradeLag int
}

func newFakeFlexkube(t *testing.T) *fakeFlexkube {
	t.Helper()
	f := &fakeFlexkube{t: t, clusters: map[string]*fakeCluster{}, idempotency: map[string]string{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeFlexkube) providerConfig() string {
	return fmt.Sprintf(`
provider "i3dnet" {
  api_key  = "test-key"
  base_url = %q
}
`, f.srv.URL)
}

// mutate changes a cluster the way the platform would (scheduled upgrade,
// autoscaler) and moves its ETag.
func (f *fakeFlexkube) mutate(id string, fn func(c *flexkube_api.Cluster)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fc := f.clusters[id]
	fn(&fc.c)
	fc.generation++
}

func (f *fakeFlexkube) onlyID() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	for id, c := range f.clusters {
		if !c.deleted {
			return id
		}
	}
	f.t.Fatal("no live cluster in the fake")
	return ""
}

func (f *fakeFlexkube) problem(w http.ResponseWriter, status int, code, title string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"type": "https://docs.i3d.net/api/errors/" + code, "title": title, "status": status,
		"code": code, "traceId": "trace", "retryable": false, "requestId": "req-1",
	})
}

func (f *fakeFlexkube) writeCluster(w http.ResponseWriter, status int, fc *fakeCluster) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("ETag", strconv.Quote(strconv.Itoa(fc.generation)))
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(fc.c)
}

func (f *fakeFlexkube) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.apiKeys = append(f.apiKeys, r.Header.Get("PRIVATE-TOKEN"))
	f.paths = append(f.paths, r.URL.Path)

	rest, ok := strings.CutPrefix(r.URL.Path, "/flexkube/v1/clusters")
	if !ok {
		f.problem(w, 404, "E000002", "Route not found")
		return
	}
	parts := strings.Split(strings.Trim(rest, "/"), "/")

	if rest == "" && r.Method == http.MethodPost {
		f.creates++
		key := r.Header.Get("Idempotency-Key")
		if id, ok := f.idempotency[key]; ok && key != "" {
			w.Header().Set("Idempotent-Replayed", "true")
			f.writeCluster(w, http.StatusAccepted, f.clusters[id])
			return
		}
		var body flexkube_api.CreateClusterRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			f.problem(w, 400, "E000011", "Invalid JSON")
			return
		}
		f.nextID++
		id := fmt.Sprintf("00000000-0000-4000-8000-%012d", f.nextID)
		c := flexkube_api.Cluster{
			Id: id, Name: body.Name, Location: body.Location, State: flexkube_api.ClusterStateActive,
			ScalingPolicy: flexkube_api.ScalingPolicyManual, UpgradePolicy: flexkube_api.UpgradePolicyAutomatic,
			Track: flexkube_api.Patch, CreatedAt: time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC),
			PublicPorts: []flexkube_api.PublicPort{},
		}
		if body.ScalingPolicy != nil {
			c.ScalingPolicy = *body.ScalingPolicy
		}
		if body.UpgradePolicy != nil {
			c.UpgradePolicy = *body.UpgradePolicy
		}
		if body.Track != nil {
			c.Track = *body.Track
		}
		talos, kube, cilium := "v1.10.3", "1.33.2", "1.17.0"
		if body.TalosVersion != nil {
			talos = *body.TalosVersion
		}
		if body.KubernetesVersion != nil {
			kube = *body.KubernetesVersion
		}
		c.TalosVersion, c.KubernetesVersion, c.CiliumVersion = &talos, &kube, &cilium
		if body.MaintenanceWindow != nil {
			c.MaintenanceWindow.Set(*body.MaintenanceWindow)
		}
		if body.PublicPorts.IsSpecified() && !body.PublicPorts.IsNull() {
			c.PublicPorts = body.PublicPorts.MustGet()
		}
		for _, p := range body.NodePools {
			c.NodePools = append(c.NodePools, flexkube_api.NodePool{
				Name: p.Name, Role: flexkube_api.NodePoolRole(p.Role), InstanceType: p.InstanceType,
				Replicas: p.Replicas, Min: p.Min, Max: p.Max, Labels: p.Labels, AllowScheduling: p.AllowScheduling,
				ContractId: p.ContractId,
			})
		}
		fc := &fakeCluster{c: c, generation: 1, observed: map[string]int{},
			running: map[flexkube_api.CreateClusterUpgradeRequestComponent]string{flexkube_api.Talos: talos, flexkube_api.Kubernetes: kube}}
		for _, p := range c.NodePools {
			fc.observed[p.Name] = p.Replicas
		}
		f.clusters[id] = fc
		f.idempotency[key] = id
		if f.dropNextCreateResponse {
			f.dropNextCreateResponse = false
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				f.t.Fatalf("hijack: %v", err)
			}
			_ = conn.Close()
			return
		}
		w.Header().Set("Location", "/v1/clusters/"+id)
		f.writeCluster(w, http.StatusAccepted, fc)
		return
	}

	fc, ok := f.clusters[parts[0]]
	if !ok || (fc.deleted && (len(parts) != 2 || parts[1] != "deletion")) {
		f.problem(w, 404, "E000015", "Cluster not found")
		return
	}

	switch {
	case len(parts) == 1 && r.Method == http.MethodGet:
		f.writeCluster(w, 200, fc)

	case len(parts) == 1 && r.Method == http.MethodPatch:
		if ct := r.Header.Get("Content-Type"); ct != "application/merge-patch+json" {
			f.problem(w, 415, "E000013", "Unsupported media type: "+ct)
			return
		}
		if r.Header.Get("If-Match") != strconv.Quote(strconv.Itoa(fc.generation)) {
			f.problem(w, 412, "E040080", "Precondition Failed")
			return
		}
		if f.failNextPatches > 0 {
			f.failNextPatches--
			fc.generation++ // someone else wrote
			f.problem(w, 412, "E040080", "Precondition Failed")
			return
		}
		raw, _ := io.ReadAll(r.Body)
		var generic map[string]any
		_ = json.Unmarshal(raw, &generic)
		f.patches = append(f.patches, generic)
		var body flexkube_api.PatchClusterRequest
		if err := json.Unmarshal(raw, &body); err != nil {
			f.problem(w, 400, "E000011", "Invalid JSON")
			return
		}
		if body.ScalingPolicy != nil {
			fc.c.ScalingPolicy = *body.ScalingPolicy
		}
		if body.UpgradePolicy != nil {
			fc.c.UpgradePolicy = *body.UpgradePolicy
		}
		if body.Track != nil {
			fc.c.Track = *body.Track
		}
		if body.MaintenanceWindow.IsSpecified() {
			fc.c.MaintenanceWindow = body.MaintenanceWindow
		}
		if body.PublicPorts != nil {
			fc.c.PublicPorts = *body.PublicPorts
		}
		if body.NodePools != nil {
			fc.lag = f.statusLag
			for _, pp := range *body.NodePools {
				for i := range fc.c.NodePools {
					np := &fc.c.NodePools[i]
					if np.Name != pp.Name {
						continue
					}
					if pp.Replicas != nil && fc.c.ScalingPolicy == flexkube_api.ScalingPolicyAutoscaled {
						f.problem(w, 422, "E040140", "Validation failed: replicas under autoscaled")
						return
					}
					if pp.Max != nil {
						np.Max = *pp.Max
					}
					if pp.Min != nil {
						np.Min = *pp.Min
						if np.Replicas < np.Min {
							np.Replicas = np.Min
						}
					}
					if pp.Replicas != nil {
						np.Replicas = *pp.Replicas
					}
				}
			}
		}
		fc.generation++
		f.writeCluster(w, 200, fc)

	case len(parts) == 1 && r.Method == http.MethodDelete:
		if r.Header.Get("If-Match") != strconv.Quote(strconv.Itoa(fc.generation)) {
			f.problem(w, 412, "E040080", "Precondition Failed")
			return
		}
		f.deleteCalls++
		if f.deletionFails {
			// The teardown fails: the cluster stays, failed, with its deletion recorded.
			fc.c.State = flexkube_api.ClusterStateFailed
			fc.c.DeletionRequestedAt.Set(time.Date(2026, 12, 2, 11, 0, 0, 0, time.UTC))
			fc.generation++
			f.writeCluster(w, http.StatusAccepted, fc)
			return
		}
		fc.deleted = true
		f.writeCluster(w, http.StatusAccepted, fc)

	case len(parts) == 2 && parts[1] == "provisioning":
		w.Header().Set("Content-Type", "application/json")
		if f.provisioningFails {
			_, _ = fmt.Fprint(w, `{"status":"failed","createdAt":"2026-12-02T10:00:00Z","updatedAt":"2026-12-02T10:00:00Z","links":{"self":"x"},
"problem":{"type":"https://docs.i3d.net/api/errors/E040460","title":"Provisioning failed","status":500,"code":"E040460","traceId":"t","retryable":false,"detail":"no servers"}}`)
			return
		}
		_, _ = fmt.Fprint(w, `{"status":"succeeded","createdAt":"2026-12-02T10:00:00Z","updatedAt":"2026-12-02T10:00:00Z","links":{"self":"x"}}`)

	case len(parts) == 2 && parts[1] == "deletion":
		w.Header().Set("Content-Type", "application/json")
		if f.deletionFails {
			_, _ = fmt.Fprint(w, `{"status":"failed","createdAt":"2026-12-02T10:00:00Z","updatedAt":"2026-12-02T10:00:00Z","links":{"self":"x"},
"problem":{"type":"https://docs.i3d.net/api/errors/E040470","title":"Deletion failed","status":500,"code":"E040470","traceId":"t","retryable":true}}`)
			return
		}
		_, _ = fmt.Fprint(w, `{"status":"succeeded","createdAt":"2026-12-02T10:00:00Z","updatedAt":"2026-12-02T10:00:00Z","links":{"self":"x"}}`)

	case len(parts) == 2 && parts[1] == "upgrades" && r.Method == http.MethodPost:
		var body flexkube_api.CreateClusterUpgradeRequest
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.upgrades = append(f.upgrades, body)
		if body.Version.IsSpecified() && !body.Version.IsNull() && fc.c.UpgradePolicy != flexkube_api.UpgradePolicyManual {
			f.problem(w, 409, "E040350", "Version needs manual policy")
			return
		}
		v := body.Version.MustGet()
		fc.upgradeLag = f.upgradeLag
		if body.Component == flexkube_api.Talos {
			fc.c.TalosVersion = &v
		} else {
			fc.c.KubernetesVersion = &v
		}
		fc.generation++
		f.writeCluster(w, http.StatusAccepted, fc)

	case len(parts) == 2 && parts[1] == "status":
		f.statusReads++
		if f.statusUnavailable > 0 {
			f.statusUnavailable--
			f.problem(w, 503, "E000503", "Upstream unavailable")
			return
		}
		if fc.lag > 0 {
			fc.lag--
		} else if !f.poolsStuck {
			for _, p := range fc.c.NodePools {
				fc.observed[p.Name] = p.Replicas
			}
		}
		pools := []map[string]any{}
		for _, p := range fc.c.NodePools {
			if string(p.Role) == roleControlPlane {
				continue
			}
			n := fc.observed[p.Name]
			nodes := []map[string]any{}
			for i := range n {
				nodes = append(nodes, map[string]any{"name": fmt.Sprintf("%s-%d", p.Name, i), "stage": "running", "ready": true})
			}
			pools = append(pools, map[string]any{
				"name": p.Name, "phase": "running", "machines": map[string]int{"total": n, "healthy": n}, "nodes": nodes,
				"configuredMax": p.Max, "effectiveMax": p.Max, "boundBy": "none", "driftedAbove": "none",
			})
		}
		poolsJSON, _ := json.Marshal(pools)
		phase, errField := "done", ""
		if fc.upgradeLag > 0 {
			fc.upgradeLag--
			phase = "upgrading"
		} else {
			for comp, pin := range map[flexkube_api.CreateClusterUpgradeRequestComponent]string{
				flexkube_api.Talos: *fc.c.TalosVersion, flexkube_api.Kubernetes: *fc.c.KubernetesVersion} {
				if fc.running[comp] != pin && f.upgradeFails {
					phase, errField = "failed", `,"error":"rollout broke"`
					continue
				}
				fc.running[comp] = pin
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"phase":"running","machines":{"total":1,"healthy":1},
"controlPlane":{"phase":"running","machines":{"total":1,"healthy":1},"nodes":[{"name":"cp-0","stage":"running","ready":true}]},
"nodePools":%s,"loadBalancer":{"state":"reserved","addresses":[{"address":"192.0.2.10","inUse":true},{"address":"192.0.2.11","inUse":false}],"observedAt":"2026-12-02T12:00:00Z"},"ports":[],
"upgrade":{"talos":{"phase":%q,"currentVersion":%q,"targetVersion":"v1.10.5","heldReason":"outside-window"%s},
"kubernetes":{"phase":%q,"currentVersion":%q}}}`, poolsJSON, phase, fc.running[flexkube_api.Talos], errField, phase, fc.running[flexkube_api.Kubernetes])

	case len(parts) == 3 && parts[1] == "kubeconfig":
		w.Header().Set("Content-Type", "application/yaml")
		_, _ = fmt.Fprint(w, "apiVersion: v1\nkind: Config\n# readonly\n")

	case len(parts) == 2 && parts[1] == "kubeconfig":
		w.Header().Set("Content-Type", "application/yaml")
		_, _ = fmt.Fprint(w, "apiVersion: v1\nkind: Config\n# admin\n")

	default:
		f.problem(w, 404, "E000002", "Route not found")
	}
}
