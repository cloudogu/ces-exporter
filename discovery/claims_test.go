package discovery

import (
	"errors"
	"testing"

	componentv1 "github.com/cloudogu/k8s-component-lib/api/v1"
	doguv3 "github.com/cloudogu/k8s-dogu-lib/v3/api/v3beta1"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
)

func TestComponentMountedClaimsUseBackupScope(t *testing.T) {
	owner := fixtureComponent("database-cr", "database", "", true)
	work := fixtureDeployment(fixtureMeta("database"),
		fixtureVolume("data", "data"), fixtureVolume("cache", "cache"), fixtureVolume("external", "missing"))
	work.Labels = map[string]string{componentv1.ComponentNameLabelKey: "database"}
	other := fixtureDeployment(fixtureMeta("other"), fixtureVolume("data", "other-data"))
	other.Labels = map[string]string{componentv1.ComponentNameLabelKey: "other"}
	marker := map[string]string{BackupScopeLabel: ""}
	otherSet := fixtureStatefulSet(fixtureMeta("other-store"), 0, 1, *fixturePVC("data", marker))
	otherSet.Labels = map[string]string{componentv1.ComponentNameLabelKey: "other"}
	rs := fixtureReplicaSet(fixtureMeta("database-rs"))
	rs.OwnerReferences = []metav1.OwnerReference{fixtureRef("apps/v1", deploymentKind, work)}
	pod := fixturePod("database-pod", []metav1.OwnerReference{fixtureRef("apps/v1", replicaSetKind, rs)},
		work.Spec.Template.Spec.Volumes...)
	f := newDiscoveryFixture(t, owner, work, other, otherSet, rs,
		fixturePVC("data", marker), fixturePVC("cache", nil),
		fixturePVC("other-data", marker), fixturePVC("data-other-store-0", marker))
	discover := f.discovery()

	inventory, err := discover.Inventory(t.Context(), fixtureNamespace, WithCategories(Component))
	require.NoError(t, err)
	key := ClaimKey{OwnerComponent, "database-cr", "data"}
	require.Equal(t, []Claim{{ClaimKey: key, Workloads: []ClaimWorkload{
		{Workload: ResourceRef{deploymentKind, "database"}, DesiredReplicas: 1},
	}}}, inventory.Claims)
	selector := "k8s.cloudogu.com/component.name in (database,database-cr)"
	require.Equal(t, []string{selector, selector}, f.workloadSelectors)
	for _, read := range f.reads {
		require.NotEqual(t, "secrets", read.resource)
	}

	got, err := discover.ResolvePod(t.Context(), pod, Component)
	require.NoError(t, err)
	require.Equal(t, []PodVolume{{ClaimKey: key, VolumeName: "data"}}, got.Volumes)
}

func TestInventoryV3ClaimWithoutWorkload(t *testing.T) {
	dogu := fixtureDogu("db", "db", doguv3.DoguApiVersionV3)
	dogu.Status.VolumeStatus = []doguv3.VolumeStatus{{ClaimName: "retained"}}
	f := newDiscoveryFixture(t, dogu, fixturePVC("retained", nil), fixturePVC("unlisted", map[string]string{doguNameLabel: "db"}))

	got, err := f.discovery().Inventory(t.Context(), fixtureNamespace, WithCategories(DoguV3))
	require.NoError(t, err)
	require.Equal(t, []Claim{{ClaimKey: ClaimKey{OwnerDogu, "db", "retained"}, Workloads: []ClaimWorkload{}}}, got.Claims)
	require.Equal(t, []fixtureRead{{"get", "persistentvolumeclaims"}}, f.reads)
}

// TestInventoryTemplateClaimFailures verifies that expected ordinal claims must
// exist, belong to the current StatefulSet and use a supported storage mode.
func TestInventoryTemplateClaimFailures(t *testing.T) {
	for _, tc := range []struct {
		name      string
		configure func(*corev1.PersistentVolumeClaim, *metav1.OwnerReference)
		want      error
	}{
		{name: "missing desired ordinal", want: ErrMissingClaim},
		{name: "claim belongs to a replaced StatefulSet", want: ErrConflictingOwnership, configure: func(pvc *corev1.PersistentVolumeClaim, owner *metav1.OwnerReference) {
			owner.UID = "previous-statefulset"
			pvc.OwnerReferences = []metav1.OwnerReference{*owner}
		}},
		{name: "claim is block mode", want: ErrUnsupportedBlockPVC, configure: func(pvc *corev1.PersistentVolumeClaim, _ *metav1.OwnerReference) {
			pvc.Spec.VolumeMode = ptr.To(corev1.PersistentVolumeBlock)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Include a retained ordinal and vary the desired claim at the nonzero start.
			marker := map[string]string{BackupScopeLabel: ""}
			set := fixtureStatefulSet(fixtureMeta("store"), 3, 1, *fixturePVC("data", marker))
			set.Labels = map[string]string{componentv1.ComponentNameLabelKey: "db"}
			objects := []runtime.Object{fixtureComponent("db", "db", "", true), set, fixturePVC("data-store-0", marker)}
			if tc.configure != nil {
				pvc := fixturePVC("data-store-3", marker)
				ref := fixtureRef("apps/v1", "StatefulSet", set)
				tc.configure(pvc, &ref)
				objects = append(objects, pvc)
			}
			f := newDiscoveryFixture(t, objects...)

			got, err := f.discovery().Inventory(t.Context(), fixtureNamespace, WithCategories(Component))

			// A retained claim cannot satisfy or hide a failure in the desired replica range.
			require.ErrorIs(t, err, tc.want)
			require.ErrorContains(t, err, "data-store-3")
			require.Zero(t, got)
		})
	}
}

// TestTemplateClaimReadFailures checks scoped list errors for Inventory and
// individual claim read errors for ResolvePod.
func TestTemplateClaimReadFailures(t *testing.T) {
	set := fixtureStatefulSet(fixtureMeta("store"), 0, 1, *fixturePVC("data", nil))
	set.Labels = map[string]string{componentv1.ComponentNameLabelKey: "db"}
	pod := fixturePod("store-0", []metav1.OwnerReference{fixtureRef("apps/v1", "StatefulSet", set)}, fixtureVolume("data", "data-store-0"))
	f := newDiscoveryFixture(t, fixtureComponent("db", "db", "", true), set)
	denied := errors.New("PVC access denied")
	// Fault both read verbs and distinguish their context in the returned errors.
	f.readErrors[fixtureRead{"get", "persistentvolumeclaims"}] = denied
	f.readErrors[fixtureRead{"list", "persistentvolumeclaims"}] = denied
	discover := f.discovery()

	got, err := discover.Inventory(t.Context(), fixtureNamespace, WithCategories(Component))
	require.ErrorIs(t, err, denied)
	require.ErrorContains(t, err, "list PVCs")
	require.ErrorContains(t, err, "claim template \"data\"")
	require.Zero(t, got)

	selection, err := discover.ResolvePod(t.Context(), pod, Component)
	require.ErrorIs(t, err, denied)
	require.ErrorContains(t, err, "get PVC ces/data-store-0")
	require.ErrorContains(t, err, "claim template \"data\"")
	require.Zero(t, selection)
}

// TestInventoryCombinesClaimEvidence checks that the same claim is recorded
// once per workload and that competing canonical owners are rejected.
func TestInventoryCombinesClaimEvidence(t *testing.T) {
	for _, alsoOwnedByLegacy := range []bool{false, true} {
		name := "volume status and template ordinal"
		if alsoOwnedByLegacy {
			name = "V2 and V3 claim the same PVC"
		}
		t.Run(name, func(t *testing.T) {
			// The claim named in volume status is the ordinal-zero template claim.
			pvc := fixturePVC("data-store-0", nil)
			set := fixtureStatefulSet(fixtureMeta("store"), 0, 1, *fixturePVC("data", nil))
			set.Spec.Ordinals = nil
			dogu := fixtureDogu("db", "db", doguv3.DoguApiVersionV3)
			dogu.Status.VolumeStatus = []doguv3.VolumeStatus{fixtureVolumeStatus(pvc.Name, statefulSetKind, set.Name)}
			objects := []runtime.Object{dogu, set, pvc}
			if alsoOwnedByLegacy {
				objects = append(objects, fixtureDogu(pvc.Name, "legacy", ""))
			}
			f := newDiscoveryFixture(t, objects...)

			got, err := f.discovery().Inventory(t.Context(), fixtureNamespace)

			// The live StatefulSet supplies the ordinal. A different owner invalidates the inventory.
			if alsoOwnedByLegacy {
				require.ErrorIs(t, err, ErrConflictingOwnership)
				require.ErrorContains(t, err, "is claimed by")
				require.Zero(t, got)
				return
			}
			require.NoError(t, err)
			require.Equal(t, []Claim{{ClaimKey: ClaimKey{OwnerDogu, "db", "data-store-0"}, Workloads: []ClaimWorkload{
				{Workload: ResourceRef{"StatefulSet", "store"}, DesiredReplicas: 1, Ordinal: ptr.To(int32(0))},
			}}}, got.Claims)
		})
	}
}

// TestComponentReadFailure checks that both Discovery entry points preserve
// Component API errors after validating their respective scope.
func TestComponentReadFailure(t *testing.T) {
	// ResolvePod can identify its controller, but the owner lookup fails for both operations.
	set := fixtureStatefulSet(fixtureMeta("store"), 0, 1)
	pod := fixturePod("store-0", []metav1.OwnerReference{fixtureRef("apps/v1", "StatefulSet", set)}, fixtureVolume("data", "claim"))
	f := newDiscoveryFixture(t, set)
	f.componentErr = errors.New("component read denied")
	discover := f.discovery()

	inventory, err := discover.Inventory(t.Context(), fixtureNamespace, WithCategories(Component))
	require.ErrorIs(t, err, f.componentErr)
	require.ErrorContains(t, err, "list migration Components")
	require.Zero(t, inventory)

	selection, err := discover.ResolvePod(t.Context(), pod, Component)
	require.ErrorIs(t, err, f.componentErr)
	require.Zero(t, selection)
}
