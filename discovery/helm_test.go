package discovery

import (
	"errors"
	"testing"

	componentv1 "github.com/cloudogu/k8s-component-lib/api/v1"
	doguv3 "github.com/cloudogu/k8s-dogu-lib/v3/api/v3beta1"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"
)

// fixtureStandaloneManifest describes a Deployment and differently scoped claims.
// A List and a foreign namespace exercise the forms used in Helm manifests.
const fixtureStandaloneManifest = `apiVersion: v1
kind: List
items:
  - apiVersion: apps/v1
    kind: Deployment
    metadata: {name: deploy}
  - apiVersion: apps/v1
    kind: Deployment
    metadata: {name: auxiliary}
  - apiVersion: v1
    kind: PersistentVolumeClaim
    metadata:
      name: data
      labels: {k8s.cloudogu.com/backup-scope: migration}
  - apiVersion: v1
    kind: PersistentVolumeClaim
    metadata: {name: unmarked}
  - apiVersion: v1
    kind: PersistentVolumeClaim
    metadata: {name: foreign, namespace: other}
  - apiVersion: v1
    kind: ConfigMap
    metadata: {name: irrelevant}
`

// TestInventoryStandaloneHelmClaims checks that the current deployed revision proves
// Component ownership and that only claims in scope in both the workload and cluster qualify.
func TestInventoryStandaloneHelmClaims(t *testing.T) {
	// Two live workloads use the same release. The current manifest declares
	// their shared data claim, while the other mounted claims lack qualifying evidence.
	deploy := fixtureDeployment(fixtureMeta("deploy"),
		fixtureVolume("data", "data"), fixtureVolume("existing-claim", "external"),
		fixtureVolume("foreign", "foreign"), fixtureVolume("cache", "unmarked"))
	deploy.Annotations = fixtureReleaseAnnotations("db")
	aux := fixtureDeployment(fixtureMeta("auxiliary"), fixtureVolume("shared-data", "data"))
	aux.Annotations = fixtureReleaseAnnotations("db")
	aux.Labels = map[string]string{componentv1.ComponentNameLabelKey: "db"}
	current := fixtureHelmSecret(t, "db", fixtureNamespace, 2, "deployed", fixtureStandaloneManifest)
	old := fixtureHelmSecret(t, "db", fixtureNamespace, 1, "deployed", "")
	pending := fixtureHelmSecret(t, "db", fixtureNamespace, 3, "pending-upgrade", "")
	pending.Labels["status"] = "pending-upgrade"
	wrongType := fixtureHelmSecret(t, "db", fixtureNamespace, 4, "deployed", "")
	wrongType.Type = corev1.SecretTypeOpaque
	pvc := fixturePVC("data", map[string]string{backupScopeLabel: "", componentv1.ComponentNameLabelKey: "db"})
	pvc.Annotations = fixtureReleaseAnnotations("db")
	f := newDiscoveryFixture(t, fixtureComponent("component-cr", "db", "", true), deploy, aux,
		current, old, pending, wrongType, pvc, fixturePVC("unmarked", nil),
		fixturePVC("external", map[string]string{backupScopeLabel: "migration"}),
		fixturePVC("foreign", map[string]string{backupScopeLabel: "migration"}))

	got, err := f.discovery().Inventory(t.Context(), fixtureNamespace, Component)

	// A shared claim retains both workloads in order and uses the Component CR's name.
	require.NoError(t, err)
	require.Equal(t, []Claim{{ClaimKey: ClaimKey{OwnerComponent, "component-cr", "data"}, Workloads: []ClaimWorkload{
		{Workload: ResourceRef{"Deployment", "auxiliary"}, DesiredReplicas: 1},
		{Workload: ResourceRef{"Deployment", "deploy"}, DesiredReplicas: 1},
	}}}, got.Claims)
	require.Empty(t, got.Findings)
}

// TestInventoryStandaloneClaimValidation checks live and rendered ownership,
// expected missing claims, and category-specific backup markers.
func TestInventoryStandaloneClaimValidation(t *testing.T) {
	for _, tc := range []struct {
		name      string
		component bool
		claim     string
		change    func(*corev1.PersistentVolumeClaim, *map[string]string)
		want      error
		wantClaim bool
	}{
		{name: "V3 claim needs no backup marker", claim: "unmarked", wantClaim: true},
		{name: "component ignores missing unmarked claim", component: true, claim: "unmarked"},
		{name: "component requires missing marked claim", component: true, claim: "data", want: ErrMissingClaim},
		{name: "V3 requires missing declared claim", claim: "data", want: ErrMissingClaim},
		{name: "conflicting claim release", claim: "unmarked", want: ErrConflictingOwnership, change: func(pvc *corev1.PersistentVolumeClaim, _ *map[string]string) {
			pvc.Annotations = fixtureReleaseAnnotations("other")
		}},
		{name: "conflicting component workload label", component: true, claim: "unmarked", want: ErrConflictingOwnership, change: func(_ *corev1.PersistentVolumeClaim, labels *map[string]string) {
			*labels = map[string]string{componentv1.ComponentNameLabelKey: "other"}
		}},
		{name: "conflicting live component PVC label", component: true, claim: "unmarked", want: ErrConflictingOwnership, change: func(pvc *corev1.PersistentVolumeClaim, _ *map[string]string) {
			pvc.Labels = map[string]string{backupScopeLabel: "migration", componentv1.ComponentNameLabelKey: "other"}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Give the current Deployment Helm provenance before varying the live evidence.
			deploy := fixtureDeployment(fixtureMeta("deploy"), fixtureVolume("mount", tc.claim))
			deploy.Annotations = fixtureReleaseAnnotations("db")
			category := DoguV3
			var owner runtime.Object = fixtureDogu("owner", "official/db", doguv3.DoguApiVersionV3)
			if tc.component {
				owner = fixtureComponent("owner", "db", "", true)
				category = Component
			} else {
				deploy.Labels = map[string]string{doguNameLabel: "db"}
			}
			pvc := fixturePVC(tc.claim, nil)
			if tc.change != nil {
				tc.change(pvc, &deploy.Labels)
			}
			objects := []runtime.Object{owner, deploy, fixtureHelmSecret(t, "db", fixtureNamespace, 1, "deployed", fixtureStandaloneManifest)}
			if tc.wantClaim || tc.change != nil {
				objects = append(objects, pvc)
			}
			f := newDiscoveryFixture(t, objects...)

			got, err := f.discovery().Inventory(t.Context(), fixtureNamespace, category)

			// Check the public claim key for success and the public error contract for failure.
			if tc.want != nil {
				require.ErrorIs(t, err, tc.want)
				require.Zero(t, got)
			} else if tc.wantClaim {
				require.NoError(t, err)
				require.Len(t, got.Claims, 1)
				require.Equal(t, ClaimKey{OwnerDogu, "owner", tc.claim}, got.Claims[0].ClaimKey)
			} else {
				require.NoError(t, err)
				require.Empty(t, got.Claims)
			}
		})
	}
}

// TestInventoryRequiresWorkloadProvenance checks that Helm metadata or a mount
// alone cannot qualify an externally provisioned claim.
func TestInventoryRequiresWorkloadProvenance(t *testing.T) {
	for _, tc := range []struct {
		name, ownerCategory, releaseNamespace string
	}{
		{"V3 workload not rendered by release", "dogu", fixtureNamespace},
		{"component workload not rendered by release", "component", fixtureNamespace},
		{"release annotation points elsewhere", "dogu", "different"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The named PVC is rendered by Helm, but this Deployment is not.
			work := fixtureDeployment(fixtureMeta("outside-release"), fixtureVolume("data", "data"))
			work.Annotations = fixtureReleaseAnnotations("db")
			work.Annotations[helmReleaseNamespace] = tc.releaseNamespace
			var owner runtime.Object = fixtureDogu("owner", "official/db", doguv3.DoguApiVersionV3)
			category := DoguV3
			work.Labels = map[string]string{doguNameLabel: "db"}
			if tc.ownerCategory == "component" {
				owner = fixtureComponent("owner", "db", "", true)
				category = Component
			}
			f := newDiscoveryFixture(t, owner, work, fixturePVC("data", map[string]string{backupScopeLabel: ""}),
				fixtureHelmSecret(t, "db", fixtureNamespace, 1, "deployed", fixtureStandaloneManifest))

			got, err := f.discovery().Inventory(t.Context(), fixtureNamespace, category)

			// Proof for the claim cannot substitute for proof for its current workload.
			require.NoError(t, err)
			require.Empty(t, got.Claims)
		})
	}
}

// TestInventoryHelmReadFailures verifies that corrupt or unavailable release
// metadata blocks ownership decisions and returns the underlying read error.
func TestInventoryHelmReadFailures(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		secrets    func(*testing.T) []runtime.Object
	}{
		{"no release", "no deployed Helm release", func(*testing.T) []runtime.Object { return nil }},
		{"invalid revision", "invalid revision label", func(t *testing.T) []runtime.Object {
			secret := fixtureHelmSecret(t, "db", fixtureNamespace, 0, "deployed", "")
			return []runtime.Object{secret}
		}},
		{"broken encoding", "open compressed release", func(t *testing.T) []runtime.Object {
			secret := fixtureHelmSecret(t, "db", fixtureNamespace, 1, "deployed", "")
			secret.Data["release"] = []byte("not compressed")
			return []runtime.Object{secret}
		}},
		{"broken JSON", "decode release metadata", func(t *testing.T) []runtime.Object {
			secret := fixtureHelmSecret(t, "db", fixtureNamespace, 1, "deployed", "")
			secret.Data["release"] = fixtureHelmPayload(t, []byte("{"))
			return []runtime.Object{secret}
		}},
		{"inconsistent identity", "stored release identity or status", func(t *testing.T) []runtime.Object {
			return []runtime.Object{fixtureHelmSecret(t, "db", "other", 1, "deployed", "")}
		}},
		{"invalid YAML", "decode release manifest", func(t *testing.T) []runtime.Object {
			return []runtime.Object{fixtureHelmSecret(t, "db", fixtureNamespace, 1, "deployed", "metadata: [")}
		}},
		{"list denied", "list deployed revisions", func(*testing.T) []runtime.Object { return nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Component ownership depends on reading and decoding the deployed release.
			work := fixtureDeployment(fixtureMeta("deploy"), fixtureVolume("data", "data"))
			work.Annotations = fixtureReleaseAnnotations("db")
			objects := append([]runtime.Object{fixtureComponent("db", "db", "", true), work}, tc.secrets(t)...)
			f := newDiscoveryFixture(t, objects...)
			denied := errors.New("list secrets denied")
			if tc.name == "list denied" {
				f.builtIn.PrependReactor("list", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) { return true, nil, denied })
			}

			got, err := f.discovery().Inventory(t.Context(), fixtureNamespace, Component)

			// Unreadable provenance is a query error even when no claim has been collected yet.
			require.ErrorContains(t, err, tc.want)
			if tc.name == "list denied" {
				require.ErrorIs(t, err, denied)
			}
			require.Zero(t, got)
		})
	}

	t.Run("broken V3 release", func(t *testing.T) {
		// In the V3 path the workload label matches, so release verification happens at the explicit mount.
		work := fixtureDeployment(fixtureMeta("deploy"), fixtureVolume("data", "data"))
		work.Labels = map[string]string{doguNameLabel: "db"}
		work.Annotations = fixtureReleaseAnnotations("db")
		f := newDiscoveryFixture(t, fixtureDogu("db", "db", doguv3.DoguApiVersionV3), work)

		got, err := f.discovery().Inventory(t.Context(), fixtureNamespace, DoguV3)

		require.ErrorContains(t, err, "verify Helm ownership of Deployment")
		require.Zero(t, got)
	})
}
