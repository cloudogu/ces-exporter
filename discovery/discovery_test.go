package discovery

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"errors"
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
		{DoguV2, []ClaimKey{{OwnerDogu, "legacy", "legacy"}, {OwnerDogu, "legacy", "orphan-legacy"}}},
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
	require.Len(t, all.Claims[1].Workloads, 1)
	require.Empty(t, all.Claims[4].Workloads)
}

// TestResolveV2PodWithoutRegistryOrCR checks that a current workload can
// resolve an existing legacy-labeled PVC without an installed registry entry.
func TestResolveV2PodWithoutRegistryOrCR(t *testing.T) {
	discovery, kube := testDiscovery(t)
	rs := &appsv1.ReplicaSet{ObjectMeta: meta("legacy-rs")}
	rs.OwnerReferences = []metav1.OwnerReference{controllerRef(deploymentKind, "legacy")}
	_, err := kube.AppsV1().ReplicaSets(testNamespace).Create(t.Context(), rs, metav1.CreateOptions{})
	require.NoError(t, err)
	kube.PrependReactor("get", "persistentvolumeclaims", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if action.(k8stesting.GetAction).GetName() == "orphan-legacy" {
			return true, nil, errors.New("obsolete claim must not be read")
		}
		return false, nil, nil
	})
	pod := &corev1.Pod{
		ObjectMeta: meta("legacy-pod"),
		Spec: corev1.PodSpec{Volumes: []corev1.Volume{
			volume("data", "legacy"),
			volume("obsolete", "orphan-legacy"),
		}},
	}
	pod.OwnerReferences = []metav1.OwnerReference{controllerRef(replicaSetKind, rs.Name)}

	result, err := discovery.ResolvePod(t.Context(), pod, DoguV2)
	require.NoError(t, err)
	require.Equal(t, []PodVolume{{ClaimKey: ClaimKey{OwnerDogu, "legacy", "legacy"}, VolumeName: "data"}}, result.Volumes)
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

// TestInventoryChecksScopeBeforeReportingMissingComponentClaim verifies that
// only a component PVC declared with backup-scope is required when absent.
func TestInventoryChecksScopeBeforeReportingMissingComponentClaim(t *testing.T) {
	discovery, kube := testDiscovery(t)
	claims := kube.CoreV1().PersistentVolumeClaims(testNamespace)
	require.NoError(t, claims.Delete(t.Context(), "unmarked", metav1.DeleteOptions{}))
	result, err := discovery.Inventory(t.Context(), testNamespace, Component)
	require.NoError(t, err)
	require.Len(t, result.Claims, 2)

	require.NoError(t, claims.Delete(t.Context(), "lop-idp-usermgt", metav1.DeleteOptions{}))
	result, err = discovery.Inventory(t.Context(), testNamespace, Component)
	require.ErrorIs(t, err, ErrMissingClaim)
	require.ErrorContains(t, err, "lop-idp-usermgt")
	require.Equal(t, Inventory{}, result)
}

// TestLegacyDoguAPIIsUsedOnOlderClusters checks the fallback when the V3
// endpoint is unavailable and verifies that the CR supplies the owner name.
func TestLegacyDoguAPIIsUsedOnOlderClusters(t *testing.T) {
	kube := kubefake.NewSimpleClientset(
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

// TestInventoryReportsUnsupportedWorkload checks that a current DaemonSet
// template produces a finding only for its release-owned and opted-in PVC.
func TestInventoryReportsUnsupportedWorkload(t *testing.T) {
	discovery := unsupportedDiscovery(t)
	result, err := discovery.Inventory(t.Context(), testNamespace, Component)
	require.NoError(t, err)
	require.Empty(t, result.Claims)
	require.Len(t, result.Findings, 1)
	require.Equal(t, []ResourceRef{{Kind: "DaemonSet", Name: "collector"}, {Kind: "PersistentVolumeClaim", Name: "collector-data"}}, result.Findings[0].Resources)
	require.Contains(t, result.Findings[0].Message, "collector-cr")
}

// TestResolvePodRejectsUnsupportedMigrationClaim checks that a DaemonSet pod
// cannot receive export mounts, while its unrelated mount remains ignored.
func TestResolvePodRejectsUnsupportedMigrationClaim(t *testing.T) {
	discovery := unsupportedDiscovery(t)
	pod := &corev1.Pod{
		ObjectMeta: meta("collector-pod"),
		Spec: corev1.PodSpec{Volumes: []corev1.Volume{
			volume("data", "collector-data"),
			volume("foreign", "external"),
		}},
	}
	pod.OwnerReferences = []metav1.OwnerReference{controllerRef("DaemonSet", "collector")}
	result, err := discovery.ResolvePod(t.Context(), pod, Component)
	require.ErrorIs(t, err, ErrUnsupportedWorkload)
	require.ErrorContains(t, err, "collector-pod")
	require.ErrorContains(t, err, "collector-data")
	require.Equal(t, PodSelection{}, result)

	pod.Spec.Volumes = pod.Spec.Volumes[1:]
	result, err = discovery.ResolvePod(t.Context(), pod, Component)
	require.NoError(t, err)
	require.Empty(t, result.Volumes)
}

// TestInventoryDiscardsClaimsAfterReadFailure injects a pod list error after
// claim discovery has succeeded.
func TestInventoryDiscardsClaimsAfterReadFailure(t *testing.T) {
	discovery, kube := testDiscovery(t)
	readErr := errors.New("pod list failed")
	kube.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, readErr
	})
	result, err := discovery.Inventory(t.Context(), testNamespace, DoguV3)
	require.ErrorIs(t, err, readErr)
	require.ErrorContains(t, err, testNamespace)
	require.Equal(t, Inventory{}, result)
}

// TestInventoryChecksStatefulSetStartOrdinal verifies the desired range for
// a StatefulSet whose replica numbering starts above zero.
func TestInventoryChecksStatefulSetStartOrdinal(t *testing.T) {
	discovery, kube := testDiscovery(t)
	sets := kube.AppsV1().StatefulSets(testNamespace)
	ldap, err := sets.Get(t.Context(), "lop-idp-ldap", metav1.GetOptions{})
	require.NoError(t, err)
	ldap.Spec.Ordinals = &appsv1.StatefulSetOrdinals{Start: 2}
	ldap.Spec.Replicas = ptr.To(int32(1))
	_, err = sets.Update(t.Context(), ldap, metav1.UpdateOptions{})
	require.NoError(t, err)

	result, err := discovery.Inventory(t.Context(), testNamespace, Component)
	require.ErrorIs(t, err, ErrMissingClaim)
	require.ErrorContains(t, err, "data-lop-idp-ldap-2")
	require.Equal(t, Inventory{}, result)

	claims := kube.CoreV1().PersistentVolumeClaims(testNamespace)
	_, err = claims.Create(t.Context(), claim("data-lop-idp-ldap-2", map[string]string{backupScopeLabel: "ldap"}), metav1.CreateOptions{})
	require.NoError(t, err)
	result, err = discovery.Inventory(t.Context(), testNamespace, Component)
	require.NoError(t, err)
	require.Len(t, result.Claims, 3)
	require.Equal(t, ptr.To(int32(0)), result.Claims[0].Workloads[0].Ordinal)
	require.Equal(t, ptr.To(int32(2)), result.Claims[1].Workloads[0].Ordinal)
}

// TestInventoryRejectsBlockPVC checks the error identity and verifies that a
// selected Block claim prevents a partial result.
func TestInventoryRejectsBlockPVC(t *testing.T) {
	discovery, kube := testDiscovery(t)
	claims := kube.CoreV1().PersistentVolumeClaims(testNamespace)
	pvc, err := claims.Get(t.Context(), "nexus-data", metav1.GetOptions{})
	require.NoError(t, err)
	pvc.Spec.VolumeMode = ptr.To(corev1.PersistentVolumeBlock)
	_, err = claims.Update(t.Context(), pvc, metav1.UpdateOptions{})
	require.NoError(t, err)
	result, err := discovery.Inventory(t.Context(), testNamespace)
	require.ErrorIs(t, err, ErrUnsupportedBlockPVC)
	require.ErrorContains(t, err, "nexus-data")
	require.Equal(t, Inventory{}, result)
}

// unsupportedDiscovery builds a DaemonSet with one qualifying PVC, one
// release-owned PVC without backup-scope, and one external claim.
func unsupportedDiscovery(t *testing.T) Discovery {
	t.Helper()
	daemon := &appsv1.DaemonSet{
		ObjectMeta: meta("collector"),
		Spec: appsv1.DaemonSetSpec{
			Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Volumes: []corev1.Volume{
				volume("data", "collector-data"), volume("scratch", "scratch"), volume("external", "external"),
			}}},
		},
	}
	setRelease(&daemon.ObjectMeta, "collector")
	workload, err := runtime.DefaultUnstructuredConverter.ToUnstructured(daemon)
	require.NoError(t, err)
	kind, known := findUnsupportedKind("apps/v1", "DaemonSet")
	require.True(t, known)
	obj := &unstructured.Unstructured{Object: workload}
	obj.SetGroupVersionKind(kind.resource.GroupVersion().WithKind(kind.kind))

	component := cesObject(componentResource, "Component", "collector-cr", map[string]any{"name": "collector"})
	component.SetLabels(map[string]string{statefulComponentLabel: "true"})
	kube := kubefake.NewSimpleClientset(
		claim("collector-data", map[string]string{backupScopeLabel: "collector"}),
		claim("scratch", nil),
		claim("external", map[string]string{backupScopeLabel: "external"}),
		testRelease(t, "collector", ResourceRef{Kind: "DaemonSet", Name: "collector"},
			ResourceRef{Kind: "PersistentVolumeClaim", Name: "collector-data"},
			ResourceRef{Kind: "PersistentVolumeClaim", Name: "scratch"}),
	)
	return New(kube, fakeCES(component, obj))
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
		testDeployment("legacy", map[string]string{doguv2.DoguLabelName: "legacy"}, "", "legacy", "missing-external"),
		testDeployment("nexus", nexusLabels, "nexus", "nexus-data", "external"),
		testDeployment("nexus-worker", nexusLabels, "nexus", "nexus-data"),
		testDeployment("lop-idp-usermgt", nil, "lop-idp", "lop-idp-usermgt", "unmarked"),
		testDeployment("unselected", map[string]string{componentv1.ComponentNameLabelKey: "unselected"}, "", "unselected"),
		ldap, rs, pod,
		claim("legacy", map[string]string{doguv2.DoguLabelName: "legacy"}),
		claim("orphan-legacy", map[string]string{doguv2.DoguLabelName: "legacy"}),
		claim("nexus-data", nexusLabels), claim("external", nil), claim("nexus-orphan", nil),
		claim("lop-idp-usermgt", map[string]string{backupScopeLabel: "usermgt"}),
		claim("data-lop-idp-ldap-0", map[string]string{backupScopeLabel: "ldap"}),
		claim("unmarked", nil), claim("unselected", map[string]string{backupScopeLabel: "unselected"}),
		testRelease(t, "nexus",
			ResourceRef{deploymentKind, "nexus"}, ResourceRef{deploymentKind, "nexus-worker"},
			ResourceRef{"PersistentVolumeClaim", "nexus-data"}, ResourceRef{"PersistentVolumeClaim", "nexus-orphan"}),
		testReleaseManifest(t, "lop-idp", `apiVersion: apps/v1
kind: Deployment
metadata:
  name: lop-idp-usermgt
---
apiVersion: apps/v1
kind: StatefulSet
metadata:
  name: lop-idp-ldap
---
apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: lop-idp-usermgt
  labels:
    k8s.cloudogu.com/backup-scope: usermgt
---
apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: unmarked
`),
	)
	nexus := cesObject(doguV3Resource, "Dogu", "nexus-cr", map[string]any{"name": "official/nexus", "doguApiVersion": "v3"})
	lopIDP := cesObject(componentResource, "Component", "lop-idp-cr", map[string]any{"name": "lop-idp"})
	lopIDP.SetLabels(map[string]string{statefulComponentLabel: "true"})
	unselected := cesObject(componentResource, "Component", "unselected", map[string]any{"name": "unselected"})
	unselected.SetLabels(map[string]string{"k8s.cloudogu.com/part-of-automatic-migration": "true"})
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

// setRelease assigns Helm ownership annotations for a fixture object.
func setRelease(meta *metav1.ObjectMeta, release string) {
	meta.Annotations = map[string]string{helmReleaseName: release, helmReleaseNamespace: testNamespace}
}

// testRelease creates a deployed Helm Secret from unlabelled resource references.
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
	return testReleaseManifest(t, name, manifest)
}

// testReleaseManifest serializes a rendered manifest in Helm's deployed Secret format.
func testReleaseManifest(t *testing.T, name, manifest string) *corev1.Secret {
	t.Helper()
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
	listKinds := map[schema.GroupVersionResource]string{
		doguV2Resource: "DoguList", doguV3Resource: "DoguList", componentResource: "ComponentList",
	}
	for _, kind := range unsupportedKinds {
		listKinds[kind.resource] = kind.kind + "List"
	}
	return dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds, objects...)
}

// claimKeys extracts the keys in inventory order for assertions.
func claimKeys(inventory Inventory) []ClaimKey {
	keys := make([]ClaimKey, 0, len(inventory.Claims))
	for _, claim := range inventory.Claims {
		keys = append(keys, claim.ClaimKey)
	}
	return keys
}
