package discovery

import (
	"testing"

	doguv3 "github.com/cloudogu/k8s-dogu-lib/v3/api/v3beta1"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

func TestMigrationClaimCapacity(t *testing.T) {
	data := fixturePVC("redmine", nil)
	data.Status.Capacity = corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("20Gi")}
	data.Spec.Resources.Requests = corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("40Gi")}
	excluded := fixtureDogu("skip", "ignored", doguv3.DoguApiVersionV3)
	excluded.Status.VolumeStatus = []doguv3.VolumeStatus{{ClaimName: "missing"}}
	legacy := fixtureDogu("redmine", "redmine", "")
	withoutIgnored := WithoutDogus("official/ignored")
	reader := newDiscoveryFixture(t, legacy, data, excluded).discovery()
	_, err := reader.Inventory(t.Context(), fixtureNamespace, WithoutDogus())
	require.ErrorIs(t, err, ErrMissingClaim)
	inv, err := reader.Inventory(t.Context(), fixtureNamespace, withoutIgnored)
	require.NoError(t, err)
	require.Len(t, inv.Claims, 1)
	require.Equal(t, int64(20<<30), inv.Claims[0].CapacityBytes)

	withoutLegacy := WithoutDogus("redmine", "skip")
	inv, err = reader.Inventory(t.Context(), fixtureNamespace, withoutLegacy)
	require.NoError(t, err)
	require.Empty(t, inv.Claims)

	data.Status.Capacity = nil
	reader = newDiscoveryFixture(t, legacy, data).discovery()
	inv, err = reader.Inventory(t.Context(), fixtureNamespace, withoutIgnored)
	require.NoError(t, err)
	require.Zero(t, inv.Claims[0].CapacityBytes)
	excluded.Status.VolumeStatus[0].ClaimName = "redmine"
	reader = newDiscoveryFixture(t, legacy, data, excluded).discovery()
	_, err = reader.Inventory(t.Context(), fixtureNamespace, withoutIgnored)
	require.ErrorIs(t, err, ErrConflictingOwnership)
}
