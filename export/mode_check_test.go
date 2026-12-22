package export

import (
	"context"
	"fmt"
	"testing"

	"github.com/cloudogu/ces-exporter/discovery"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

const modeNamespace = "ecosystem"

// modeFixture is a cluster with the webhook ConfigMap, Pods and a fixed
// Discovery result.
type modeFixture struct {
	exportMode   string
	inventory    discovery.Inventory
	discoveryErr error
	objects      []runtime.Object
}

func (f modeFixture) status(t *testing.T) ModeStatus {
	t.Helper()
	objects := f.objects
	if f.exportMode != "" {
		objects = append(objects, &corev1.ConfigMap{
			Namespace: modeNamespace, Name: "ces-exporter-webhook-config",
			Data: map[string]string{"exportMode": f.exportMode},
		})
	}
	cluster := fake.NewClientBuilder().WithRuntimeObjects(objects...).Build()
	var discover discovery.Discovery = fixedPodInventory{inventory: f.inventory}
	if f.discoveryErr != nil {
		discover = failingDiscovery{err: f.discoveryErr}
	}
	check := NewModeCheck(modeNamespace, discover, cluster)

	status, err := check.Status(t.Context(), nil)
	require.NoError(t, err)
	return status
}

// failingDiscovery fails every inventory query with err.
type failingDiscovery struct {
	discovery.Discovery
	err error
}

func (d failingDiscovery) Inventory(context.Context, string, ...discovery.QueryOption) (discovery.Inventory, error) {
	return discovery.Inventory{}, d.err
}

// exportPod is a Pod with an injected exporter sidecar that Kubernetes marked Ready.
func exportPod(name string) *corev1.Pod {
	return &corev1.Pod{
		Namespace:   modeNamespace,
		Name:        name,
		Annotations: map[string]string{"k8s.cloudogu.com/exporter-injected": "true"},
		Spec:        corev1.PodSpec{Containers: []corev1.Container{{Name: "app"}, {Name: "ces-exporter-sidecar"}}},
		Status: corev1.PodStatus{Conditions: []corev1.PodCondition{
			{Type: corev1.PodReady, Status: corev1.ConditionTrue},
		}},
	}
}

func claimOf(pvc, kind, workload string, desired int32, pods ...string) discovery.Claim {
	return discovery.Claim{
		OwnerType: discovery.OwnerDogu, OwnerName: "nexus", PVCName: pvc,
		Workloads: []discovery.ClaimWorkload{{
			Workload:        discovery.ResourceRef{Kind: kind, Name: workload},
			DesiredReplicas: desired,
			PodNames:        pods,
		}},
	}
}

func TestModeCheckStatus(t *testing.T) {
	t.Run("active when enabled and every export Pod is Ready with a sidecar", func(t *testing.T) {
		f := modeFixture{
			exportMode: "true",
			inventory: discovery.Inventory{Claims: []discovery.Claim{
				claimOf("data-nexus-0", "StatefulSet", "nexus", 2, "nexus-0"),
				claimOf("data-nexus-1", "StatefulSet", "nexus", 2, "nexus-1"),
				claimOf("nexus-search", "Deployment", "nexus-search", 1, "nexus-search-abc"),
			}},
			objects: []runtime.Object{exportPod("nexus-0"), exportPod("nexus-1"), exportPod("nexus-search-abc")},
		}

		assert.Equal(t, ModeStatus{State: ModeActive}, f.status(t))
	})

	t.Run("inactive while the webhook ConfigMap does not enable the export mode", func(t *testing.T) {
		for _, mode := range []string{"false", ""} {
			f := modeFixture{
				exportMode: mode,
				inventory:  discovery.Inventory{Claims: []discovery.Claim{claimOf("data-nexus-0", "StatefulSet", "nexus", 1, "nexus-0")}},
				objects:    []runtime.Object{exportPod("nexus-0")},
			}

			status := f.status(t)

			assert.Equal(t, ModeInactive, status.State, "exportMode %q", mode)
			assert.Contains(t, status.Reason, "not enabled", "exportMode %q", mode)
		}
	})

	t.Run("inactive with the cause when discovery fails", func(t *testing.T) {
		f := modeFixture{exportMode: "true", discoveryErr: fmt.Errorf("pvc data-db-3: %w", discovery.ErrMissingClaim)}

		status := f.status(t)

		assert.Equal(t, ModeInactive, status.State)
		assert.Contains(t, status.Reason, "pvc data-db-3: expected PVC is missing")
	})

	t.Run("inactive while an export Pod is not Ready", func(t *testing.T) {
		starting := exportPod("nexus-1")
		starting.Status.Conditions[0].Status = corev1.ConditionFalse
		f := modeFixture{
			exportMode: "true",
			inventory: discovery.Inventory{Claims: []discovery.Claim{
				claimOf("data-nexus-0", "StatefulSet", "nexus", 2, "nexus-0"),
				claimOf("data-nexus-1", "StatefulSet", "nexus", 2, "nexus-1"),
			}},
			objects: []runtime.Object{exportPod("nexus-0"), starting},
		}

		assert.Equal(t, ModeStatus{State: ModeInactive, Reason: `export Pod "nexus-1" is not Ready`}, f.status(t))
	})

	t.Run("inactive while an export Pod has no injected sidecar", func(t *testing.T) {
		original := exportPod("nexus-0")
		original.Annotations = nil
		original.Spec.Containers = original.Spec.Containers[:1]
		f := modeFixture{
			exportMode: "true",
			inventory:  discovery.Inventory{Claims: []discovery.Claim{claimOf("data-nexus-0", "StatefulSet", "nexus", 1, "nexus-0")}},
			objects:    []runtime.Object{original},
		}

		assert.Equal(t, ModeStatus{State: ModeInactive, Reason: `export Pod "nexus-0" has no exporter sidecar`}, f.status(t))
	})

	t.Run("inactive while a workload with a selected claim is scaled to zero", func(t *testing.T) {
		f := modeFixture{
			exportMode: "true",
			inventory: discovery.Inventory{Claims: []discovery.Claim{
				claimOf("data-nexus-0", "StatefulSet", "nexus", 1, "nexus-0"),
				claimOf("nexus-search", "Deployment", "nexus-search", 0),
			}},
			objects: []runtime.Object{exportPod("nexus-0")},
		}

		assert.Equal(t, ModeStatus{State: ModeInactive, Reason: `Deployment "nexus-search" is scaled to zero replicas but uses migration PVC "nexus-search". Scale up "nexus-search" to resolve this error`}, f.status(t))
	})

	t.Run("inactive while a workload runs fewer Pods than desired", func(t *testing.T) {
		f := modeFixture{
			exportMode: "true",
			inventory: discovery.Inventory{Claims: []discovery.Claim{
				claimOf("nexus-search", "Deployment", "nexus-search", 2, "nexus-search-abc"),
			}},
			objects: []runtime.Object{exportPod("nexus-search-abc")},
		}

		assert.Equal(t, ModeStatus{State: ModeInactive, Reason: `Deployment "nexus-search" runs 1 of 2 desired Pods`}, f.status(t))
	})

	t.Run("inactive while an export Pod seen by discovery is gone", func(t *testing.T) {
		f := modeFixture{
			exportMode: "true",
			inventory:  discovery.Inventory{Claims: []discovery.Claim{claimOf("data-nexus-0", "StatefulSet", "nexus", 1, "nexus-0")}},
		}

		assert.Equal(t, ModeStatus{State: ModeInactive, Reason: `export Pod "nexus-0" does not exist`}, f.status(t))
	})

	t.Run("claim of a StatefulSet replica beyond the desired replicas does not block", func(t *testing.T) {
		f := modeFixture{
			exportMode: "true",
			inventory: discovery.Inventory{Claims: []discovery.Claim{
				claimOf("data-nexus-0", "StatefulSet", "nexus", 1, "nexus-0"),
				claimOf("data-nexus-1", "StatefulSet", "nexus", 1),
			}},
			objects: []runtime.Object{exportPod("nexus-0")},
		}

		assert.Equal(t, ModeStatus{State: ModeActive}, f.status(t))
	})

	t.Run("finished Pod of a workload does not block", func(t *testing.T) {
		evicted := exportPod("nexus-search-old")
		evicted.Status = corev1.PodStatus{Phase: corev1.PodFailed, Reason: "Evicted"}
		f := modeFixture{
			exportMode: "true",
			inventory: discovery.Inventory{Claims: []discovery.Claim{
				claimOf("nexus-search", "Deployment", "nexus-search", 1, "nexus-search-abc", "nexus-search-old"),
			}},
			objects: []runtime.Object{exportPod("nexus-search-abc"), evicted},
		}

		assert.Equal(t, ModeStatus{State: ModeActive}, f.status(t))
	})
}
