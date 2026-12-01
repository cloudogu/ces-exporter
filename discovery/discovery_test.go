package discovery

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"testing"

	componentv1 "github.com/cloudogu/k8s-component-lib/api/v1"
	doguv2 "github.com/cloudogu/k8s-dogu-lib/v2/api/v2"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/utils/ptr"
)

// testNamespace is the namespace shared by the fake cluster fixtures.
const testNamespace = "ecosystem"

// TestInventoryByCategory checks individual paths, their combined results,
// deduplication, and retained StatefulSet claims.
func TestInventoryByCategory(t *testing.T) {
	discovery, _ := testDiscovery(t)
	tests := []struct {
		category Category
		keys     []ClaimKey
	}{
		{DoguV2, []ClaimKey{{OwnerDogu, "legacy", "legacy"}}},
		{DoguV3, []ClaimKey{{OwnerDogu, "nexus-cr", "nexus-data"}}},
		{Component, []ClaimKey{{OwnerComponent, "lop-idp-cr", "data-lop-idp-ldap-0"}, {OwnerComponent, "lop-idp-cr", "lop-idp-usermgt"}}},
	}
	var allKeys []ClaimKey
	for _, tt := range tests {
		t.Run(string(tt.category), func(t *testing.T) {
			got, err := discovery.Inventory(t.Context(), testNamespace, tt.category)
			require.NoError(t, err)
			require.Equal(t, tt.keys, claimKeys(got))
			require.Len(t, got.Owners, 1)
			require.Equal(t, tt.category, got.Owners[0].Category)
		})
		allKeys = append(allKeys, tt.keys...)
	}

	all, err := discovery.Inventory(t.Context(), testNamespace)
	require.NoError(t, err)
	require.ElementsMatch(t, allKeys, claimKeys(all))
	require.Equal(t, int32(0), all.Claims[0].Workloads[0].DesiredReplicas)
	require.Equal(t, ptr.To(int32(0)), all.Claims[0].Workloads[0].Ordinal)
	require.Len(t, all.Claims[3].Workloads, 2)
	require.Equal(t, []string{"nexus-old-xyz"}, all.Claims[3].Workloads[0].PodNames)
}

// TestResolveUnstoredPodUsesCurrentWorkloadClaims checks volume selection for
// an admission pod controlled by an older ReplicaSet.
func TestResolveUnstoredPodUsesCurrentWorkloadClaims(t *testing.T) {
	discovery, _ := testDiscovery(t)
	pod := &corev1.Pod{
		ObjectMeta: meta("nexus-old-new"),
		Spec: corev1.PodSpec{Volumes: []corev1.Volume{
			volume("current-mount", "nexus-data"),
			volume("old-mount", "nexus-old-data"),
			volume("foreign-mount", "external"),
		}},
	}
	pod.OwnerReferences = []metav1.OwnerReference{controllerRef(replicaSetKind, "nexus-old")}
	result, err := discovery.ResolvePod(t.Context(), pod, DoguV3)
	require.NoError(t, err)
	require.Equal(t, []PodVolume{{ClaimKey: ClaimKey{OwnerDogu, "nexus-cr", "nexus-data"}, VolumeName: "current-mount"}}, result.Volumes)
}

// TestInventoryRejectsConflictingClaimWithoutPartialResult checks that
// contradictory label and release evidence discard the entire inventory.
func TestInventoryRejectsConflictingClaimWithoutPartialResult(t *testing.T) {
	discovery, kube := testDiscovery(t)
	claims := kube.CoreV1().PersistentVolumeClaims(testNamespace)
	pvc, err := claims.Get(t.Context(), "lop-idp-usermgt", metav1.GetOptions{})
	require.NoError(t, err)
	pvc.Labels[componentv1.ComponentNameLabelKey] = "other-component"
	_, err = claims.Update(t.Context(), pvc, metav1.UpdateOptions{})
	require.NoError(t, err)

	result, err := discovery.Inventory(t.Context(), testNamespace)
	require.ErrorIs(t, err, ErrConflictingOwnership)
	require.ErrorContains(t, err, "lop-idp-usermgt")
	require.ErrorContains(t, err, "other-component")
	require.Equal(t, Inventory{}, result)
}

// TestInventoryRejectsMissingReleaseClaimWithoutPartialResult checks that a
// missing PVC declared by the release discards the entire inventory.
func TestInventoryRejectsMissingReleaseClaimWithoutPartialResult(t *testing.T) {
	discovery, kube := testDiscovery(t)
	require.NoError(t, kube.CoreV1().PersistentVolumeClaims(testNamespace).Delete(t.Context(), "nexus-data", metav1.DeleteOptions{}))
	result, err := discovery.Inventory(t.Context(), testNamespace)
	require.ErrorIs(t, err, ErrMissingClaim)
	require.ErrorContains(t, err, "nexus-data")
	require.Equal(t, Inventory{}, result)
}

// TestLegacyDoguAPIIsUsedOnOlderClusters checks the fallback when the V3
// endpoint is unavailable and verifies that the CR supplies the owner name.
func TestLegacyDoguAPIIsUsedOnOlderClusters(t *testing.T) {
	kube := kubefake.NewSimpleClientset(
		registryConfigMap("legacy"),
		testDeployment("legacy", map[string]string{doguv2.DoguLabelName: "legacy"}, "", "legacy"),
		claim("legacy", map[string]string{doguv2.DoguLabelName: "legacy"}),
	)
	ces := fakeCES(cesObject(doguV2Resource, "Dogu", "legacy-cr", map[string]any{"name": "official/legacy"}))
	ces.PrependReactor("list", "dogus", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if action.GetResource() == doguV3Resource {
			return true, nil, apierrors.NewNotFound(doguV3Resource.GroupResource(), "")
		}
		return false, nil, nil
	})
	result, err := New(kube, ces).Inventory(t.Context(), testNamespace, DoguV2)
	require.NoError(t, err)
	require.Equal(t, []ClaimKey{{OwnerDogu, "legacy-cr", "legacy"}}, claimKeys(result))
}

// testDiscovery builds a mixed fake namespace and returns its discovery
// instance and Kubernetes client for tests that mutate a fixture.
func testDiscovery(t *testing.T) (Discovery, *kubefake.Clientset) {
	t.Helper()
	nexusLabels := map[string]string{doguNameLabel: "nexus", doguv2.DoguLabelName: "nexus"}
	ldap := &appsv1.StatefulSet{
		ObjectMeta: meta("lop-idp-ldap"),
		Spec: appsv1.StatefulSetSpec{
			Replicas: ptr.To(int32(0)),
			VolumeClaimTemplates: []corev1.PersistentVolumeClaim{
				{ObjectMeta: metav1.ObjectMeta{Name: "data", Labels: map[string]string{backupScopeLabel: "ldap"}}},
			},
		},
	}
	setRelease(&ldap.ObjectMeta, "lop-idp")
	rs := &appsv1.ReplicaSet{ObjectMeta: meta("nexus-old")}
	rs.OwnerReferences = []metav1.OwnerReference{controllerRef(deploymentKind, "nexus")}
	pod := &corev1.Pod{ObjectMeta: meta("nexus-old-xyz"), Spec: corev1.PodSpec{Volumes: []corev1.Volume{volume("mount", "nexus-data")}}}
	pod.OwnerReferences = []metav1.OwnerReference{controllerRef(replicaSetKind, rs.Name)}

	// Include mounts to external and unmarked PVCs, plus unreferenced PVCs
	// with ownership evidence, to check both halves of the selection rule.
	kube := kubefake.NewSimpleClientset(
		registryConfigMap("legacy"), registryConfigMap("nexus"),
		testDeployment("legacy", map[string]string{doguv2.DoguLabelName: "legacy"}, "", "legacy"),
		testDeployment("nexus", nexusLabels, "nexus", "nexus-data", "external"),
		testDeployment("nexus-worker", nexusLabels, "nexus", "nexus-data"),
		testDeployment("lop-idp-usermgt", nil, "lop-idp", "lop-idp-usermgt", "unmarked"),
		testDeployment("unselected", map[string]string{componentv1.ComponentNameLabelKey: "unselected"}, "", "unselected"),
		ldap, rs, pod,
		claim("legacy", map[string]string{doguv2.DoguLabelName: "legacy"}),
		claim("orphan-legacy", map[string]string{doguv2.DoguLabelName: "legacy"}),
		claim("nexus-data", nil), claim("external", nil), claim("nexus-orphan", nil),
		claim("lop-idp-usermgt", map[string]string{backupScopeLabel: "usermgt"}),
		claim("data-lop-idp-ldap-0", map[string]string{backupScopeLabel: "ldap"}),
		claim("unmarked", nil), claim("unselected", map[string]string{backupScopeLabel: "unselected"}),
		testRelease(t, "nexus",
			ResourceRef{deploymentKind, "nexus"}, ResourceRef{deploymentKind, "nexus-worker"},
			ResourceRef{"PersistentVolumeClaim", "nexus-data"}, ResourceRef{"PersistentVolumeClaim", "nexus-orphan"}),
		testRelease(t, "lop-idp",
			ResourceRef{deploymentKind, "lop-idp-usermgt"}, ResourceRef{statefulSetKind, "lop-idp-ldap"},
			ResourceRef{"PersistentVolumeClaim", "lop-idp-usermgt"}, ResourceRef{"PersistentVolumeClaim", "unmarked"}),
	)
	nexus := cesObject(doguV3Resource, "Dogu", "nexus-cr", map[string]any{"name": "official/nexus", "doguApiVersion": "v3"})
	lopIDP := cesObject(componentResource, "Component", "lop-idp-cr", map[string]any{"name": "lop-idp"})
	lopIDP.SetLabels(map[string]string{migrationLabel: "true"})
	unselected := cesObject(componentResource, "Component", "unselected", nil)
	return New(kube, fakeCES(nexus, lopIDP, unselected)), kube
}

// meta builds fixture metadata with a UID derived from the object's name.
func meta(name string) metav1.ObjectMeta {
	return metav1.ObjectMeta{Namespace: testNamespace, Name: name, UID: types.UID(name)}
}

// controllerRef addresses the UID assigned by meta to a fixture controller.
func controllerRef(kind, name string) metav1.OwnerReference {
	return metav1.OwnerReference{APIVersion: "apps/v1", Kind: kind, Name: name, UID: types.UID(name), Controller: ptr.To(true)}
}

// claim creates a labeled PVC fixture in testNamespace.
func claim(name string, labels map[string]string) *corev1.PersistentVolumeClaim {
	pvc := &corev1.PersistentVolumeClaim{ObjectMeta: meta(name)}
	pvc.Labels = labels
	return pvc
}

// volume creates a named pod volume referencing a PVC.
func volume(name, claim string) corev1.Volume {
	return corev1.Volume{Name: name, VolumeSource: corev1.VolumeSource{
		PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: claim},
	}}
}

// testDeployment creates a workload fixture with the given claim references
// and optional Helm annotations.
func testDeployment(name string, labels map[string]string, release string, claims ...string) *appsv1.Deployment {
	deploy := &appsv1.Deployment{ObjectMeta: meta(name)}
	deploy.Labels = labels
	if release != "" {
		setRelease(&deploy.ObjectMeta, release)
	}
	for _, claim := range claims {
		deploy.Spec.Template.Spec.Volumes = append(deploy.Spec.Template.Spec.Volumes, volume(claim, claim))
	}
	return deploy
}

// registryConfigMap creates the registry entry for an installed dogu.
func registryConfigMap(name string) *corev1.ConfigMap {
	cm := &corev1.ConfigMap{ObjectMeta: meta("dogu-spec-" + name), Data: map[string]string{"current": "1.0.0-1"}}
	cm.Labels = map[string]string{"app": "ces", doguv2.DoguLabelName: name, "k8s.cloudogu.com/type": "local-dogu-registry"}
	return cm
}

// setRelease assigns Helm ownership annotations for a fixture object.
func setRelease(meta *metav1.ObjectMeta, release string) {
	meta.Annotations = map[string]string{helmReleaseName: release, helmReleaseNamespace: testNamespace}
}

// testRelease serializes the declared resources in Helm's deployed Secret format.
func testRelease(t *testing.T, name string, resources ...ResourceRef) *corev1.Secret {
	t.Helper()
	var manifest string
	for _, resource := range resources {
		apiVersion := "apps/v1"
		if resource.Kind == "PersistentVolumeClaim" {
			apiVersion = "v1"
		}
		manifest += fmt.Sprintf("---\napiVersion: %s\nkind: %s\nmetadata:\n  name: %s\n", apiVersion, resource.Kind, resource.Name)
	}
	var data bytes.Buffer
	compressed := gzip.NewWriter(&data)
	require.NoError(t, json.NewEncoder(compressed).Encode(map[string]any{
		"name": name, "namespace": testNamespace, "info": map[string]string{"status": "deployed"}, "manifest": manifest,
	}))
	require.NoError(t, compressed.Close())
	secret := &corev1.Secret{
		ObjectMeta: meta("sh.helm.release.v1." + name + ".v1"),
		Type:       helmSecretType,
		Data:       map[string][]byte{"release": []byte(base64.StdEncoding.EncodeToString(data.Bytes()))},
	}
	secret.Labels = map[string]string{"owner": "helm", "name": name, "status": "deployed", "version": "1"}
	return secret
}

// cesObject constructs an unstructured CES resource for the fake dynamic client.
func cesObject(resource schema.GroupVersionResource, kind, name string, spec map[string]any) *unstructured.Unstructured {
	object := &unstructured.Unstructured{Object: map[string]any{"spec": spec}}
	object.SetAPIVersion(resource.GroupVersion().String())
	object.SetKind(kind)
	object.SetNamespace(testNamespace)
	object.SetName(name)
	return object
}

// fakeCES configures list kinds for every queried CES resource, including those
// with no objects in the fixture.
func fakeCES(objects ...runtime.Object) *dynamicfake.FakeDynamicClient {
	return dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		doguV2Resource: "DoguList", doguV3Resource: "DoguList", componentResource: "ComponentList",
	}, objects...)
}

// claimKeys extracts the keys in inventory order for assertions.
func claimKeys(inventory Inventory) []ClaimKey {
	keys := make([]ClaimKey, 0, len(inventory.Claims))
	for _, claim := range inventory.Claims {
		keys = append(keys, claim.ClaimKey)
	}
	return keys
}
