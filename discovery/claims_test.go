package discovery

import (
	"errors"
	"testing"

	doguv3 "github.com/cloudogu/k8s-dogu-lib/v3/api/v3beta1"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/utils/ptr"
)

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
			set := fixtureStatefulSet(fixtureMeta("store"), 3, 1, *fixturePVC("data", nil))
			set.Labels = map[string]string{doguNameLabel: "db"}
			objects := []runtime.Object{fixtureDogu("db", "db", doguv3.DoguApiVersionV3), set, fixturePVC("data-store-0", nil)}
			if tc.configure != nil {
				pvc := fixturePVC("data-store-3", nil)
				ref := fixtureRef("apps/v1", "StatefulSet", set)
				tc.configure(pvc, &ref)
				objects = append(objects, pvc)
			}
			f := newDiscoveryFixture(t, objects...)

			got, err := f.discovery().Inventory(t.Context(), fixtureNamespace, DoguV3)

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
	set.Labels = map[string]string{doguNameLabel: "db"}
	pod := fixturePod("store-0", []metav1.OwnerReference{fixtureRef("apps/v1", "StatefulSet", set)}, fixtureVolume("data", "data-store-0"))
	f := newDiscoveryFixture(t, fixtureDogu("db", "db", doguv3.DoguApiVersionV3), set)
	denied := errors.New("PVC access denied")
	// Fault both read verbs and distinguish their context in the returned errors.
	f.builtIn.PrependReactor("*", "persistentvolumeclaims", func(k8stesting.Action) (bool, runtime.Object, error) { return true, nil, denied })
	discover := f.discovery()

	got, err := discover.Inventory(t.Context(), fixtureNamespace, DoguV3)
	require.ErrorIs(t, err, denied)
	require.ErrorContains(t, err, "list PVCs")
	require.ErrorContains(t, err, "claim template \"data\"")
	require.Zero(t, got)

	selection, err := discover.ResolvePod(t.Context(), pod, DoguV3)
	require.ErrorIs(t, err, denied)
	require.ErrorContains(t, err, "get PVC ces/data-store-0")
	require.ErrorContains(t, err, "claim template \"data\"")
	require.Zero(t, selection)
}

// TestInventoryCombinesClaimEvidence checks that the same claim is recorded
// once per workload and that competing canonical owners are rejected.
func TestInventoryCombinesClaimEvidence(t *testing.T) {
	for _, alsoOwnedByLegacy := range []bool{false, true} {
		name := "explicit reference and template agree"
		if alsoOwnedByLegacy {
			name = "V2 and V3 claim the same PVC"
		}
		t.Run(name, func(t *testing.T) {
			// The rendered V3 claim is both an explicit mount and the ordinal-zero template claim.
			pvc := fixturePVC("data-store-0", nil)
			set := fixtureStatefulSet(fixtureMeta("store"), 0, 1, *fixturePVC("data", nil))
			set.Spec.Ordinals = nil
			set.Labels = map[string]string{doguNameLabel: "db"}
			set.Annotations = fixtureReleaseAnnotations("db")
			set.Spec.Template = fixtureTemplate(fixtureVolume("data", pvc.Name))
			manifest := "apiVersion: apps/v1\nkind: StatefulSet\nmetadata: {name: store}\n" +
				"---\napiVersion: v1\nkind: PersistentVolumeClaim\nmetadata: {name: data-store-0}\n"
			objects := []runtime.Object{fixtureDogu("db", "db", doguv3.DoguApiVersionV3), set, pvc,
				fixtureHelmSecret(t, "db", fixtureNamespace, 1, "deployed", manifest)}
			if alsoOwnedByLegacy {
				objects = append(objects, fixtureDogu(pvc.Name, "legacy", ""))
			}
			f := newDiscoveryFixture(t, objects...)

			got, err := f.discovery().Inventory(t.Context(), fixtureNamespace)

			// Duplicate evidence enriches the ordinal. A different owner invalidates the inventory.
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

	inventory, err := discover.Inventory(t.Context(), fixtureNamespace, Component)
	require.ErrorIs(t, err, f.componentErr)
	require.ErrorContains(t, err, "list migration Components")
	require.Zero(t, inventory)

	selection, err := discover.ResolvePod(t.Context(), pod, Component)
	require.ErrorIs(t, err, f.componentErr)
	require.Zero(t, selection)
}
