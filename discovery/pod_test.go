package discovery

import (
	"errors"
	"testing"

	componentv1 "github.com/cloudogu/k8s-component-lib/api/v1"
	doguv2 "github.com/cloudogu/k8s-dogu-lib/v3/api/v2"
	doguv3 "github.com/cloudogu/k8s-dogu-lib/v3/api/v3beta1"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// TestResolvePodCurrentDeployment verifies rollout behavior and preserves the
// order and names of mounts from the admission pod.
func TestResolvePodCurrentDeployment(t *testing.T) {
	// The ReplicaSet still declares a stale claim. Only the current Deployment
	// defines the eligible data PVC, even when it is mounted more than once.
	deploy := fixtureDeployment(fixtureMeta("legacy"),
		corev1.Volume{Name: "config"}, fixtureVolume("unused", "other"), fixtureVolume("data", "legacy"))
	deploy.Labels = map[string]string{doguv2.DoguLabelName: "legacy"}
	rs := fixtureReplicaSet(fixtureMeta("legacy-old"), fixtureVolume("stale", "stale"))
	rs.OwnerReferences = []metav1.OwnerReference{fixtureRef("apps/v1", "Deployment", deploy)}
	pod := fixturePod("admission-pod", []metav1.OwnerReference{fixtureRef("apps/v1", "ReplicaSet", rs)},
		fixtureVolume("data-first", "legacy"), fixtureVolume("old-data", "stale"),
		corev1.Volume{Name: "temporary"}, fixtureVolume("data-second", "legacy"))
	f := newDiscoveryFixture(t, fixtureDogu("legacy", "legacy", ""), deploy, rs, fixturePVC("legacy", nil))

	got, err := f.discovery().ResolvePod(t.Context(), pod, DoguV2)

	// A pod without an API record still resolves, and unrelated volumes are omitted.
	require.NoError(t, err)
	require.Equal(t, &ResourceRef{Kind: deploymentKind, Name: "legacy"}, got.Workload)
	require.Nil(t, got.Ordinal)
	require.Equal(t, []PodVolume{
		{ClaimKey: ClaimKey{OwnerDogu, "legacy", "legacy"}, VolumeName: "data-first"},
		{ClaimKey: ClaimKey{OwnerDogu, "legacy", "legacy"}, VolumeName: "data-second"},
	}, got.Volumes)
}

// TestResolvePodStatefulClaim checks individual ordinal resolution, expected
// missing claims, and component templates outside backup scope.
func TestResolvePodStatefulClaim(t *testing.T) {
	for _, tc := range []struct {
		name      string
		podName   string
		claimName string
		component bool
		marker    bool
		pvc       bool
		wantError error
		wantMount bool
	}{
		{name: "V3 status claim", podName: "store-3", claimName: "data-store-3", pvc: true, wantMount: true},
		{name: "V3 claim outside volume status", podName: "store-3", claimName: "data-store-4", pvc: true},
		{name: "expected claim missing", podName: "store-3", claimName: "data-store-3", wantError: ErrMissingClaim},
		{name: "noncanonical ordinal", podName: "store-03", claimName: "data-store-03", component: true, pvc: true},
		{name: "another ordinal mounted", podName: "store-3", claimName: "data-store-4", component: true, pvc: true},
		{name: "unmarked component template absent", podName: "store-3", claimName: "data-store-3", component: true},
		{name: "marked component template absent", podName: "store-3", claimName: "data-store-3", component: true, marker: true, wantError: ErrMissingClaim},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Leave the other desired ordinals absent. ResolvePod only evaluates the supplied pod.
			template := fixturePVC("data", nil)
			if tc.marker {
				template.Labels = map[string]string{backupScopeLabel: "backup"}
			}
			set := fixtureStatefulSet(fixtureMeta("store"), 3, 5, *template)
			dogu := fixtureDogu("owner", "official/store", doguv3.DoguApiVersionV3)
			dogu.Status.VolumeStatus = []doguv3.VolumeStatus{fixtureVolumeStatus("data-store-3", statefulSetKind, set.Name)}
			var owner runtime.Object = dogu
			category := DoguV3
			if tc.component {
				owner = fixtureComponent("owner", "store", "", true)
				category = Component
				set.Labels = map[string]string{componentv1.ComponentNameLabelKey: "store"}
			}
			objects := []runtime.Object{owner, set}
			if tc.pvc {
				objects = append(objects, fixturePVC(tc.claimName, map[string]string{backupScopeLabel: ""}))
			}
			pod := fixturePod(tc.podName, []metav1.OwnerReference{fixtureRef("apps/v1", "StatefulSet", set)}, fixtureVolume("data", tc.claimName))
			f := newDiscoveryFixture(t, objects...)

			got, err := f.discovery().ResolvePod(t.Context(), pod, category)

			// V3 uses volume status and Components use the current template and ordinal.
			switch {
			case tc.wantError != nil:
				require.ErrorIs(t, err, tc.wantError)
				require.Zero(t, got)
			case tc.wantMount:
				require.NoError(t, err)
				require.Equal(t, &ResourceRef{Kind: statefulSetKind, Name: "store"}, got.Workload)
				require.NotNil(t, got.Ordinal)
				require.Equal(t, int32(3), *got.Ordinal)
				require.Equal(t, []PodVolume{{ClaimKey: ClaimKey{OwnerDogu, "owner", tc.claimName}, VolumeName: "data"}}, got.Volumes)
			default:
				require.NoError(t, err)
				require.Empty(t, got.Volumes)
				require.Nil(t, got.Workload)
				require.Nil(t, got.Ordinal)
			}
		})
	}
}

// TestResolvePodValidatesInputAndIgnoresUnmanagedVolumes checks early returns
// for invalid input and pods outside the supported ownership model.
func TestResolvePodValidatesInputAndIgnoresUnmanagedVolumes(t *testing.T) {
	t.Run("bad input and no claims", func(t *testing.T) {
		// These requests cannot need a Kubernetes client.
		discover := New(nil)
		got, err := discover.ResolvePod(t.Context(), nil)
		require.ErrorContains(t, err, "pod with a namespace")
		require.Zero(t, got)

		pod := fixturePod("no-claims", nil, corev1.Volume{Name: "config"})
		got, err = discover.ResolvePod(t.Context(), pod, "invalid")
		require.ErrorContains(t, err, "unknown discovery category")
		require.Zero(t, got)

		got, err = discover.ResolvePod(t.Context(), pod)
		require.NoError(t, err)
		require.Equal(t, PodSelection{Volumes: []PodVolume{}}, got)

		pod.Namespace = ""
		got, err = discover.ResolvePod(t.Context(), pod)
		require.ErrorContains(t, err, "pod with a namespace")
		require.Zero(t, got)
	})

	for _, tc := range []struct {
		name string
		refs []metav1.OwnerReference
	}{
		{name: "no controller"},
		{name: "unknown API and kind", refs: []metav1.OwnerReference{
			fixtureRef("example.org/v1", "CustomController", fixturePVC("custom", nil)),
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// A PVC volume alone provides no proof of workload ownership.
			pod := fixturePod("unmanaged", tc.refs, fixtureVolume("data", "external"))
			f := newDiscoveryFixture(t)
			got, err := f.discovery().ResolvePod(t.Context(), pod)
			require.NoError(t, err)
			require.Empty(t, got.Volumes)
			require.Zero(t, f.doguListCalls)
		})
	}
}

// TestResolvePodControllerFailures verifies that pod ownership cannot cross a
// deleted or replaced controller, and that failed typed reads preserve their cause.
func TestResolvePodControllerFailures(t *testing.T) {
	for _, tc := range []struct {
		name, resource, want string
		mismatch             bool
	}{
		{"statefulset read", "statefulsets", "resolve StatefulSet", false},
		{"statefulset replaced", "statefulsets", "StatefulSet \"store\" UID", true},
		{"replicaset read", "replicasets", "resolve ReplicaSet", false},
		{"replicaset replaced", "replicasets", "ReplicaSet \"rs\" UID", true},
		{"deployment read", "deployments", "resolve Deployment", false},
		{"deployment replaced", "deployments", "Deployment \"deploy\" UID", true},
		{"standalone claim read", "persistentvolumeclaims", "volume references PVC", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Build both supported ownership chains and inject one error at the requested hop.
			set := fixtureStatefulSet(fixtureMeta("store"), 0, 1)
			deploy := fixtureDeployment(fixtureMeta("deploy"), fixtureVolume("data", "legacy"))
			deploy.Labels = map[string]string{doguv2.DoguLabelName: "legacy"}
			rs := fixtureReplicaSet(fixtureMeta("rs"))
			rs.OwnerReferences = []metav1.OwnerReference{fixtureRef("apps/v1", "Deployment", deploy)}
			ref := fixtureRef("apps/v1", "ReplicaSet", rs)
			if tc.resource == "statefulsets" {
				ref = fixtureRef("apps/v1", "StatefulSet", set)
			}
			pod := fixturePod("pod", []metav1.OwnerReference{ref}, fixtureVolume("data", "legacy"))
			denied := errors.New("get denied")
			if tc.mismatch {
				switch tc.resource {
				case "statefulsets":
					set.UID = "replacement"
				case "replicasets":
					rs.UID = "replacement"
				case "deployments":
					deploy.UID = "replacement"
				}
			}
			f := newDiscoveryFixture(t, fixtureDogu("legacy", "legacy", ""), set, deploy, rs)
			if !tc.mismatch {
				f.readErrors[fixtureRead{"get", tc.resource}] = denied
			}

			got, err := f.discovery().ResolvePod(t.Context(), pod, DoguV2)

			// Resolution is atomic even when a controller or claim read fails late.
			require.ErrorContains(t, err, tc.want)
			if !tc.mismatch {
				require.ErrorIs(t, err, denied)
			}
			require.Zero(t, got)
		})
	}
}
