package export

import (
	"context"
	"testing"
	"time"

	"github.com/cloudogu/ces-exporter/discovery"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	kubetesting "k8s.io/client-go/testing"
	"k8s.io/utils/ptr"
)

// fixedPodInventory supplies the same set of affected Pods throughout a run.
type fixedPodInventory struct {
	discovery.Discovery
	inventory discovery.Inventory
}

// Inventory returns the fixture inventory without querying Kubernetes.
func (d fixedPodInventory) Inventory(context.Context, string, ...discovery.Category) (discovery.Inventory, error) {
	return d.inventory, nil
}

// TestCronJobReplacesPodsSequentially verifies that only original affected Pods
// are deleted, and each new Pod must be injected and Ready before the next deletion.
func TestCronJobReplacesPodsSequentially(t *testing.T) {
	const namespace = "ecosystem"
	first := restartFixturePod(namespace, "app-a", "a")
	second := restartFixturePod(namespace, "app-b", "b")
	other := restartFixturePod(namespace, "app-other", "other")
	kube := fake.NewSimpleClientset(first, second, other)
	core := kube.CoreV1()
	resource := corev1.SchemeGroupVersion.WithResource("pods")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	var deleted []string
	var pending *corev1.Pod
	// The first list after deletion sees an injected Pod that is still starting.
	// Publish readiness only after that list so an early deletion fails the test.
	kube.PrependReactor("list", "pods", func(kubetesting.Action) (bool, runtime.Object, error) {
		if pending == nil {
			return false, nil, nil
		}
		if podReady(pending) {
			pending = nil
			return false, nil, nil
		}
		objects, err := kube.Tracker().List(resource, corev1.SchemeGroupVersion.WithKind("Pod"), namespace)
		require.NoError(t, err)
		pending.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
		require.NoError(t, kube.Tracker().Update(resource, pending, namespace))
		return true, objects, nil
	})
	kube.PrependReactor("delete", "pods", func(action kubetesting.Action) (bool, runtime.Object, error) {
		require.Nil(t, pending, "previous replacement must be observed Ready before the next deletion")
		deleteAction := action.(kubetesting.DeleteAction)
		name := deleteAction.GetName()
		deleted = append(deleted, name)
		original, err := kube.Tracker().Get(resource, namespace, name)
		require.NoError(t, err)
		originalPod := original.(*corev1.Pod)
		require.Equal(t, &originalPod.UID, deleteAction.GetDeleteOptions().Preconditions.UID)
		configMap, err := kube.Tracker().Get(corev1.SchemeGroupVersion.WithResource("configmaps"), namespace, "ces-exporter-webhook-config")
		require.NoError(t, err)
		require.Equal(t, "true", configMap.(*corev1.ConfigMap).Data["exportMode"])
		require.NoError(t, kube.Tracker().Delete(resource, namespace, name))

		pending = restartFixturePod(namespace, name+"-replacement", originalPod.UID+"-replacement")
		pending.Annotations = map[string]string{"k8s.cloudogu.com/exporter-injected": "true"}
		pending.Spec.Containers = append(pending.Spec.Containers, corev1.Container{Name: "ces-exporter-sidecar"})
		require.NoError(t, kube.Tracker().Create(resource, pending, namespace))
		return true, nil, nil
	})

	discover := fixedPodInventory{inventory: discovery.Inventory{Claims: []discovery.Claim{{
		Workloads: []discovery.ClaimWorkload{{DesiredReplicas: 2, PodNames: []string{second.Name, first.Name, first.Name}}},
	}}}}
	restarter := NewPodRestarter(namespace, discover, core.Pods(namespace))
	cron := NewCronJob("* * * * *", core.ConfigMaps(namespace), namespace, false, restarter)
	code, err := cron.callCronJob(ctx)
	require.NoError(t, err)
	require.Zero(t, code)
	require.Nil(t, pending)
	require.Equal(t, []string{first.Name, second.Name}, deleted)
}

// TestPodRestarterReportsScaledDownWorkload verifies that the inventory error
// identifies the stopped workload and its PVC before any Pod API call.
func TestPodRestarterReportsScaledDownWorkload(t *testing.T) {
	const namespace = "ecosystem"
	kube := fake.NewSimpleClientset(restartFixturePod(namespace, "running-a", "a"))
	discover := fixedPodInventory{inventory: discovery.Inventory{Claims: []discovery.Claim{
		{
			ClaimKey:  discovery.ClaimKey{PVCName: "running-data"},
			Workloads: []discovery.ClaimWorkload{{DesiredReplicas: 1, PodNames: []string{"running-a"}}},
		},
		{
			ClaimKey: discovery.ClaimKey{PVCName: "stopped-data"},
			Workloads: []discovery.ClaimWorkload{{
				Workload: discovery.ResourceRef{Kind: "StatefulSet", Name: "stopped-app"},
			}},
		},
	}}}
	restarter := NewPodRestarter(namespace, discover, kube.CoreV1().Pods(namespace))

	require.EqualError(t, restarter.restart(t.Context()), `StatefulSet "stopped-app" is scaled to zero replicas but uses migration PVC "stopped-data". Scale up "stopped-app" to resolve this error`)
	require.Empty(t, kube.Actions())
}

// restartFixturePod constructs a Pod owned by the shared fixture ReplicaSet.
func restartFixturePod(namespace, name string, uid types.UID) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: namespace, Name: name, UID: uid,
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "test-rs", UID: "test-rs", Controller: ptr.To(true),
			}},
		},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app"}}},
	}
}
