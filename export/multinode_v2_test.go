package export

import (
	"context"
	"testing"

	"github.com/cloudogu/ces-exporter/discovery"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

// TestGetExportModeV2RequiresEveryInventoryPodSidecar verifies that the mode
// depends on all referenced Pods and ignores Pods outside the inventory.
func TestGetExportModeV2RequiresEveryInventoryPodSidecar(t *testing.T) {
	ctx := context.Background()
	const namespace = "ecosystem"
	kube := fake.NewSimpleClientset(
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "first", Namespace: namespace},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "ces-exporter-sidecar"}}},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "second", Namespace: namespace},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "ces-exporter-sidecar"}}},
		},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "unrelated", Namespace: namespace}},
	)
	pods := kube.CoreV1().Pods(namespace)
	inventory := fixedPodInventory{inventory: discovery.Inventory{Claims: []discovery.Claim{
		{Workloads: []discovery.ClaimWorkload{{PodNames: []string{"first"}}}},
		{Workloads: []discovery.ClaimWorkload{{PodNames: []string{"first", "second"}}}},
	}}}
	provider := NewMultinodeExportModeProviderV2(namespace, inventory, pods, kube.CoreV1().Services(namespace))

	status, err := provider.GetExportModeV2(ctx)
	require.NoError(t, err)
	require.True(t, status.IsActive)

	second, err := pods.Get(ctx, "second", metav1.GetOptions{})
	require.NoError(t, err)
	second.Spec.Containers = []corev1.Container{{Name: "app"}}
	_, err = pods.Update(ctx, second, metav1.UpdateOptions{})
	require.NoError(t, err)

	status, err = provider.GetExportModeV2(ctx)
	require.NoError(t, err)
	require.False(t, status.IsActive)

	require.NoError(t, pods.Delete(ctx, "second", metav1.DeleteOptions{}))
	status, err = provider.GetExportModeV2(ctx)
	require.NoError(t, err)
	require.False(t, status.IsActive)
}
